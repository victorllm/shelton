// Package docker implements env.Environment with one long-lived, hardened
// container. Commands run through docker exec; file operations use the host
// side of the workspace bind mount so PathGuard, atomic writes and Go regular
// expressions behave exactly like the local backend. The container mounts the
// workspace at its host absolute path, which keeps absolute paths reported by
// pwd usable by the file tools.
package docker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"shelton/internal/env"
	"shelton/internal/env/local"
	"shelton/internal/model"
)

const (
	// DefaultPidsLimit bounds processes inside the container.
	DefaultPidsLimit = 256
	// defaultStartupTimeout bounds image/container startup.
	defaultStartupTimeout = 60 * time.Second
	// defaultCleanupTimeout bounds container removal during Close.
	defaultCleanupTimeout = 30 * time.Second
	// commandWaitDelay bounds how long Wait blocks on inherited pipes after a
	// process exits or is killed.
	commandWaitDelay = 2 * time.Second
)

const keepAliveCommand = "trap 'exit 0' TERM INT; while :; do sleep 3600; done"

var (
	imagePattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,511}$`)
	networkPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	namePattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	userPattern    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:-]{0,127}$`)
)

// Workspace roots that would break out of the container boundary or expose
// host system state. Subdirectories of most of these (for example
// /var/www/app) remain allowed; system prefixes and the Docker data
// directories are rejected at any depth.
var (
	deniedWorkspacePrefixes = []string{
		"/proc", "/sys", "/dev", "/boot", "/run", "/etc",
		"/usr", "/bin", "/sbin", "/lib", "/lib64",
		"/var/lib/docker", "/var/lib/containerd",
		// macOS firmlinks and symlink targets. /etc, /var and /tmp resolve
		// under /private on macOS, so checking only the resolved path would
		// otherwise let a workspace such as /etc through.
		"/private/etc", "/private/var/run", "/private/var/db",
		"/private/var/root", "/private/var/lib/docker",
		"/private/var/lib/containerd",
	}
	deniedWorkspaceRoots = map[string]bool{
		"/":             true,
		"/var":          true,
		"/home":         true,
		"/root":         true,
		"/tmp":          true,
		"/srv":          true,
		"/opt":          true,
		"/mnt":          true,
		"/media":        true,
		"/System":       true,
		"/Library":      true,
		"/Applications": true,
		"/Users":        true,
		"/private":      true,
		"/private/tmp":  true,
		"/private/var":  true,
		"/Volumes":      true,
	}
)

// workspaceDenial reports why path must not be bind-mounted as a workspace.
func workspaceDenial(path string) string {
	if deniedWorkspaceRoots[path] {
		return "system directory"
	}
	for _, prefix := range deniedWorkspacePrefixes {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return "system path " + prefix
		}
	}
	return ""
}

// Options configures a Docker environment. Zero values select safe defaults.
type Options struct {
	// WorkspaceRoot is the host directory bind-mounted into the container at
	// the same absolute path. It must exist and must not be a filesystem root.
	// Defaults to the current working directory.
	WorkspaceRoot string
	// Image is the container image. It must contain a POSIX shell.
	Image string
	// ReadOnlyRoot mounts the container root filesystem read-only. Nil selects
	// true; a pointer to false is an explicit opt-out.
	ReadOnlyRoot *bool
	// Network is passed to docker run as --network. Empty selects "none".
	Network string
	// EnvWhitelist names host variables copied into docker exec. Nil passes no
	// host variables. HOME, TMPDIR and PWD are always container-local.
	EnvWhitelist []string
	// MaxOutputBytes bounds stdout and stderr independently per command.
	MaxOutputBytes int
	// ProtectedPaths is forwarded to the file-operation PathGuard. Nil uses
	// security.DefaultProtectedPaths; an empty slice disables the list.
	ProtectedPaths []string
	// MaxFileBytes bounds one ReadFile call.
	MaxFileBytes int64
	// DockerPath is the docker CLI. Empty uses "docker" from PATH.
	DockerPath string
	// ContainerName overrides the generated container name. Tests use this to
	// inspect the lifecycle; production callers normally leave it empty.
	ContainerName string
	// PidsLimit sets --pids-limit. Zero selects DefaultPidsLimit.
	PidsLimit int
	// StartupTimeout bounds docker run plus the readiness probe.
	StartupTimeout time.Duration
	// CleanupTimeout bounds docker rm -f in Close.
	CleanupTimeout time.Duration
	// RunAsUser sets --user. Nil selects the current host UID:GID on Unix (and
	// the image default on Windows). A pointer to an empty string disables the
	// flag.
	RunAsUser *string
}

// Docker is an env.Environment backed by one persistent container. It is safe
// for concurrent use. Close removes the container and is idempotent.
type Docker struct {
	workspace    string
	image        string
	dockerPath   string
	name         string
	envWhitelist []string
	maxOutput    int
	runAsUser    string
	readOnlyRoot bool
	network      string
	pidsLimit    int
	startup      time.Duration
	cleanup      time.Duration
	files        *local.Local
	closed       atomic.Bool
	closeOnce    sync.Once
	closeErr     error
}

// New starts a container and returns an environment rooted at WorkspaceRoot.
// The caller must call Close even if a later setup step fails.
func New(ctx context.Context, options Options) (*Docker, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "env.docker", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "env.docker", err)
	}
	if runtime.GOOS == "windows" {
		return nil, model.NewError(model.CodeInvalidInput, "env.docker",
			"docker backend is not supported on Windows hosts; use terminal.backend=local")
	}
	image := strings.TrimSpace(options.Image)
	if image == "" {
		return nil, model.NewError(model.CodeInvalidInput, "env.docker", "image is empty")
	}
	if !imagePattern.MatchString(image) {
		return nil, model.NewError(model.CodeInvalidInput, "env.docker", "image contains unsupported characters")
	}
	network := strings.TrimSpace(options.Network)
	if network == "" {
		network = "none"
	}
	if !networkPattern.MatchString(network) {
		return nil, model.NewError(model.CodeInvalidInput, "env.docker", "network name contains unsupported characters")
	}
	pidsLimit := options.PidsLimit
	if pidsLimit <= 0 {
		pidsLimit = DefaultPidsLimit
	}
	if pidsLimit > 1_000_000 {
		return nil, model.NewError(model.CodeInvalidInput, "env.docker", "pids limit is too large")
	}
	workspace, err := resolveWorkspace(options.WorkspaceRoot)
	if err != nil {
		return nil, err
	}
	readOnlyRoot := true
	if options.ReadOnlyRoot != nil {
		readOnlyRoot = *options.ReadOnlyRoot
	}
	runAsUser := defaultUser()
	if options.RunAsUser != nil {
		runAsUser = strings.TrimSpace(*options.RunAsUser)
	}
	if runAsUser != "" && !userPattern.MatchString(runAsUser) {
		return nil, model.NewError(model.CodeInvalidInput, "env.docker", "container user contains unsupported characters")
	}
	name := strings.TrimSpace(options.ContainerName)
	if name == "" {
		generated, err := newContainerName()
		if err != nil {
			return nil, model.WrapError(model.CodeInternal, "env.docker", err)
		}
		name = generated
	}
	if !namePattern.MatchString(name) {
		return nil, model.NewError(model.CodeInvalidInput, "env.docker", "container name contains unsupported characters")
	}
	dockerCommand := strings.TrimSpace(options.DockerPath)
	if dockerCommand == "" {
		dockerCommand = "docker"
	}
	dockerPath, err := exec.LookPath(dockerCommand)
	if err != nil {
		if strings.TrimSpace(options.DockerPath) == "" {
			return nil, model.WrapErrorf(model.CodeUnavailable, "env.docker", err,
				"docker CLI not found; install Docker or use terminal.backend=local")
		}
		return nil, model.WrapErrorf(model.CodeUnavailable, "env.docker", err,
			"docker CLI %q not found", options.DockerPath)
	}
	whitelist, err := cleanWhitelist(options.EnvWhitelist)
	if err != nil {
		return nil, err
	}
	files, err := local.New(local.Options{
		WorkspaceRoot:  workspace,
		EnvWhitelist:   options.EnvWhitelist,
		MaxOutputBytes: options.MaxOutputBytes,
		ProtectedPaths: options.ProtectedPaths,
		MaxFileBytes:   options.MaxFileBytes,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "env.docker", err)
	}
	startup := options.StartupTimeout
	if startup <= 0 {
		startup = defaultStartupTimeout
	}
	cleanup := options.CleanupTimeout
	if cleanup <= 0 {
		cleanup = defaultCleanupTimeout
	}
	maxOutput := options.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = local.DefaultMaxOutputBytes
	}
	d := &Docker{
		workspace:    workspace,
		image:        image,
		dockerPath:   dockerPath,
		name:         name,
		envWhitelist: whitelist,
		maxOutput:    maxOutput,
		runAsUser:    runAsUser,
		readOnlyRoot: readOnlyRoot,
		network:      network,
		pidsLimit:    pidsLimit,
		startup:      startup,
		cleanup:      cleanup,
		files:        files,
	}
	if err := d.start(ctx); err != nil {
		_ = d.removeContainer()
		return nil, err
	}
	return d, nil
}

// Exec implements env.Environment.
func (d *Docker) Exec(ctx context.Context, spec env.ExecSpec) (env.ExecResult, error) {
	if err := d.validate(ctx, spec); err != nil {
		return env.ExecResult{}, err
	}
	cwd, err := d.resolveCwd(spec.Cwd)
	if err != nil {
		return env.ExecResult{}, err
	}
	cmd := exec.CommandContext(ctx, d.dockerPath, d.execArgs(cwd, spec.Command)...)
	stdout := newCapture(d.maxOutput)
	stderr := newCapture(d.maxOutput)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = commandWaitDelay
	cmd.Cancel = func() error {
		terminate(cmd)
		return nil
	}
	configureProcessGroup(cmd)

	started := time.Now()
	if err := cmd.Start(); err != nil {
		return env.ExecResult{}, fmt.Errorf("start docker exec: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timedOut := false
	var waitErr error
	if spec.Timeout > 0 {
		timer := time.NewTimer(spec.Timeout)
		defer timer.Stop()
		select {
		case waitErr = <-done:
		case <-ctx.Done():
			waitErr = stopAndWait(cmd, done)
			return buildResult(cmd, stdout, stderr, started, false), ctx.Err()
		case <-timer.C:
			select {
			case waitErr = <-done:
			default:
				timedOut = true
				waitErr = stopAndWait(cmd, done)
			}
		}
	} else {
		select {
		case waitErr = <-done:
		case <-ctx.Done():
			waitErr = stopAndWait(cmd, done)
			return buildResult(cmd, stdout, stderr, started, false), ctx.Err()
		}
	}

	result := buildResult(cmd, stdout, stderr, started, timedOut)
	if waitErr != nil && !timedOut && !errors.Is(waitErr, exec.ErrWaitDelay) {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return result, fmt.Errorf("wait for docker exec: %w", waitErr)
		}
	}
	if !timedOut && (result.ExitCode == 125 || isDockerInfrastructureFailure(result.Stderr)) {
		return result, model.NewError(model.CodeUnavailable, "env.docker.exec",
			"docker exec failed: "+boundedMessage(result.Stderr))
	}
	return result, nil
}

// Start implements env.Environment.
func (d *Docker) Start(ctx context.Context, spec env.ExecSpec) (env.ProcessHandle, error) {
	if err := d.validate(ctx, spec); err != nil {
		return nil, err
	}
	cwd, err := d.resolveCwd(spec.Cwd)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(d.dockerPath, d.execArgs(cwd, spec.Command)...)
	stdout := newCapture(d.maxOutput)
	stderr := newCapture(d.maxOutput)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = commandWaitDelay
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start docker exec: %w", err)
	}
	handle := &processHandle{
		cmd:    cmd,
		stdout: stdout,
		stderr: stderr,
		done:   make(chan struct{}),
	}
	go handle.wait()
	return handle, nil
}

// ReadFile implements env.Environment. File operations use the host side of
// the bind mount, so they share PathGuard and atomic-write semantics with the
// local backend while the container sees the same bytes.
func (d *Docker) ReadFile(ctx context.Context, path string, offset, limit int64) ([]byte, error) {
	if err := d.checkOpen(); err != nil {
		return nil, err
	}
	return d.files.ReadFile(ctx, path, offset, limit)
}

// WriteFile implements env.Environment.
func (d *Docker) WriteFile(ctx context.Context, path string, data []byte, mode fs.FileMode) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	return d.files.WriteFile(ctx, path, data, mode)
}

// Stat implements env.Environment.
func (d *Docker) Stat(ctx context.Context, path string) (env.FileInfo, error) {
	if err := d.checkOpen(); err != nil {
		return env.FileInfo{}, err
	}
	return d.files.Stat(ctx, path)
}

// Glob implements env.Environment.
func (d *Docker) Glob(ctx context.Context, pattern string) ([]string, error) {
	if err := d.checkOpen(); err != nil {
		return nil, err
	}
	return d.files.Glob(ctx, pattern)
}

// Grep implements env.Environment.
func (d *Docker) Grep(ctx context.Context, pattern, path string, options env.GrepOptions) ([]env.Match, error) {
	if err := d.checkOpen(); err != nil {
		return nil, err
	}
	return d.files.Grep(ctx, pattern, path, options)
}

// Close removes the container. It does not kill processes started with Start;
// the process registry owns their lifecycle and should close before the
// environment so the container removal also terminates anything it missed.
func (d *Docker) Close() error {
	if d == nil {
		return nil
	}
	d.closeOnce.Do(func() {
		d.closed.Store(true)
		if err := d.removeContainer(); err != nil {
			d.closeErr = err
		}
		if d.files != nil {
			if err := d.files.Close(); err != nil && d.closeErr == nil {
				d.closeErr = err
			}
		}
	})
	return d.closeErr
}

// ContainerName returns the Docker container name. It is primarily useful for
// diagnostics and integration tests.
func (d *Docker) ContainerName() string {
	if d == nil {
		return ""
	}
	return d.name
}

func (d *Docker) start(ctx context.Context) error {
	startCtx, cancel := context.WithTimeout(ctx, d.startup)
	defer cancel()
	result, err := d.runCLI(startCtx, d.runArgs())
	if err != nil {
		if ctx.Err() != nil {
			return model.WrapError(model.CodeCanceled, "env.docker.start", ctx.Err())
		}
		return model.WrapErrorf(model.CodeUnavailable, "env.docker.start", err,
			"docker run failed: %s", boundedMessage(result.stderr))
	}
	if result.exitCode != 0 {
		return model.NewError(model.CodeUnavailable, "env.docker.start",
			"docker run failed: "+boundedMessage(result.stderr))
	}
	inspect, err := d.runCLI(startCtx, []string{"inspect", "--format", "{{.State.Running}}", d.name})
	if err != nil {
		return model.WrapErrorf(model.CodeUnavailable, "env.docker.start", err,
			"inspect container: %s", boundedMessage(inspect.stderr))
	}
	if inspect.exitCode != 0 {
		return model.NewError(model.CodeUnavailable, "env.docker.start",
			"inspect container: "+boundedMessage(inspect.stderr))
	}
	if strings.TrimSpace(inspect.stdout) != "true" {
		return model.NewError(model.CodeUnavailable, "env.docker.start",
			"container exited immediately; the image must contain /bin/sh")
	}
	if ctx.Err() != nil {
		return model.WrapError(model.CodeCanceled, "env.docker.start", ctx.Err())
	}
	return nil
}

func (d *Docker) runArgs() []string {
	args := []string{
		"run", "-d",
		"--name", d.name,
		"--init",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		fmt.Sprintf("--pids-limit=%d", d.pidsLimit),
		"--workdir", d.workspace,
		"--mount", "type=bind,source=" + d.workspace + ",target=" + d.workspace,
		"--tmpfs", "/tmp:rw,noexec,nosuid,size=64m,mode=1777",
		"--env", "HOME=/tmp",
		"--env", "TMPDIR=/tmp",
	}
	if d.readOnlyRoot {
		args = append(args, "--read-only")
	}
	if d.runAsUser != "" {
		args = append(args, "--user", d.runAsUser)
	}
	if d.network != "" {
		args = append(args, "--network", d.network)
	}
	args = append(args, "--entrypoint", "/bin/sh", d.image, "-c", keepAliveCommand)
	return args
}

func (d *Docker) execArgs(cwd, command string) []string {
	args := make([]string, 0, 8+2*len(d.envWhitelist))
	args = append(args, "exec", "--workdir", cwd)
	for _, raw := range d.envWhitelist {
		name := strings.TrimSpace(raw)
		if name == "" || name == "PWD" || name == "HOME" || name == "TMPDIR" {
			continue
		}
		// Pass the name without its value: docker exec reads the value from
		// this process's environment, keeping secrets out of the CLI argv
		// (visible through ps/proc) while still requiring an explicit
		// allowlist entry.
		if _, ok := os.LookupEnv(name); ok {
			args = append(args, "--env", name)
		}
	}
	args = append(args, "--env", "PWD="+cwd)
	args = append(args, d.name, "/bin/sh", "-c", command)
	return args
}

func (d *Docker) resolveCwd(cwd string) (string, error) {
	if cwd == "" {
		return d.workspace, nil
	}
	if strings.ContainsRune(cwd, 0) {
		return "", model.NewError(model.CodeInvalidInput, "env.docker.cwd", "working directory contains a NUL byte")
	}
	if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(d.workspace, cwd)
	}
	cwd = filepath.Clean(cwd)
	if cwd == "" {
		return "", model.NewError(model.CodeInvalidInput, "env.docker.cwd", "working directory is empty")
	}
	return cwd, nil
}

func (d *Docker) validate(ctx context.Context, spec env.ExecSpec) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "env.docker", "context is nil")
	}
	if strings.TrimSpace(spec.Command) == "" {
		return model.NewError(model.CodeInvalidInput, "env.docker", "command is empty")
	}
	if spec.Timeout < 0 {
		return model.NewError(model.CodeInvalidInput, "env.docker", "timeout must not be negative")
	}
	return ctx.Err()
}

func (d *Docker) checkOpen() error {
	if d == nil {
		return model.NewError(model.CodeInvalidInput, "env.docker", "environment is nil")
	}
	if d.closed.Load() {
		return model.NewError(model.CodeUnavailable, "env.docker", "environment is closed")
	}
	return nil
}

type cliResult struct {
	stdout   string
	stderr   string
	exitCode int
}

func (d *Docker) runCLI(ctx context.Context, args []string) (cliResult, error) {
	cmd := exec.CommandContext(ctx, d.dockerPath, args...)
	stdout := newCapture(d.maxOutput)
	stderr := newCapture(d.maxOutput)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = commandWaitDelay
	cmd.Cancel = func() error {
		terminate(cmd)
		return nil
	}
	configureProcessGroup(cmd)
	err := cmd.Run()
	out, _ := stdout.Snapshot()
	errOut, _ := stderr.Snapshot()
	result := cliResult{stdout: out, stderr: errOut, exitCode: exitCode(cmd)}
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			return result, err
		}
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
	}
	return result, nil
}

func (d *Docker) removeContainer() error {
	ctx, cancel := context.WithTimeout(context.Background(), d.cleanup)
	defer cancel()
	result, err := d.runCLI(ctx, []string{"rm", "-f", d.name})
	if err != nil {
		return model.WrapError(model.CodeUnavailable, "env.docker.close", err)
	}
	if result.exitCode != 0 && !isNoSuchContainer(result.stderr) {
		return model.NewError(model.CodeUnavailable, "env.docker.close",
			"docker rm failed: "+boundedMessage(result.stderr))
	}
	return nil
}

func cleanWhitelist(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		name := strings.TrimSpace(item)
		if name == "" {
			continue
		}
		if !envNamePattern.MatchString(name) {
			return nil, model.NewError(model.CodeInvalidInput, "env.docker",
				fmt.Sprintf("environment variable name %q is invalid", name))
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out, nil
}

func resolveWorkspace(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		workingDirectory, err := os.Getwd()
		if err != nil {
			return "", model.WrapError(model.CodeInvalidInput, "env.docker", err)
		}
		root = workingDirectory
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "env.docker", err,
			"resolve workspace %q", root)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "env.docker", err,
			"resolve workspace %q", root)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "env.docker", err,
			"stat workspace %q", root)
	}
	if !info.IsDir() {
		return "", model.NewError(model.CodeInvalidInput, "env.docker",
			fmt.Sprintf("workspace %q is not a directory", root))
	}
	resolved = filepath.Clean(resolved)
	// Check both the path as configured and the symlink-resolved path: macOS
	// aliases such as /etc -> /private/etc only trip one of the two lists.
	for _, candidate := range []string{filepath.Clean(absolute), resolved} {
		if reason := workspaceDenial(candidate); reason != "" {
			return "", model.NewError(model.CodeInvalidInput, "env.docker",
				fmt.Sprintf("refusing to mount %q as the container workspace (%s); use a project directory", root, reason))
		}
	}
	if strings.ContainsAny(resolved, "\x00\r\n,") {
		return "", model.NewError(model.CodeInvalidInput, "env.docker",
			"workspace path contains a character unsupported by --mount")
	}
	return resolved, nil
}

func newContainerName() (string, error) {
	var random [8]byte
	if _, err := io.ReadFull(rand.Reader, random[:]); err != nil {
		return "", fmt.Errorf("generate container name: %w", err)
	}
	return "shelton-" + hex.EncodeToString(random[:]), nil
}

func buildResult(cmd *exec.Cmd, stdout, stderr *capture, started time.Time, timedOut bool) env.ExecResult {
	stdoutText, stdoutTruncated := stdout.Snapshot()
	stderrText, stderrTruncated := stderr.Snapshot()
	return env.ExecResult{
		ExitCode:  exitCode(cmd),
		Stdout:    stdoutText,
		Stderr:    stderrText,
		TimedOut:  timedOut,
		Truncated: stdoutTruncated || stderrTruncated,
		Duration:  time.Since(started),
	}
}

func exitCode(cmd *exec.Cmd) int {
	if cmd == nil || cmd.ProcessState == nil {
		return -1
	}
	return cmd.ProcessState.ExitCode()
}

func stopAndWait(cmd *exec.Cmd, done <-chan error) error {
	terminate(cmd)
	return <-done
}

func terminate(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = killProcessGroup(cmd.Process.Pid)
	_ = cmd.Process.Kill()
}

func isDockerInfrastructureFailure(stderr string) bool {
	lower := strings.ToLower(stderr)
	for _, marker := range []string{
		"error response from daemon:",
		"cannot connect to the docker daemon",
		"error during connect:",
		"container is not running",
		"no such container",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func isNoSuchContainer(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "no such container") || strings.Contains(lower, "no such object")
}

func boundedMessage(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 2048 {
		return value[:2048] + "...[truncated]"
	}
	return value
}
