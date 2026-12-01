// Package ssh implements env.Environment over the system OpenSSH client. A
// single multiplexed master connection is kept for the lifetime of the
// environment; commands run through it, while file operations use small
// remote shell helpers that enforce workspace containment and atomic writes.
package ssh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"shelton/internal/env"
	"shelton/internal/model"
)

const (
	defaultStartupTimeout = 30 * time.Second
	defaultCleanupTimeout = 10 * time.Second
	defaultConnectTimeout = 15 * time.Second
	commandWaitDelay      = 2 * time.Second
	maxStderrMessage      = 2048

	defaultGrepResults = 200
	maxGrepResults     = 10_000
	maxGlobResults     = 1_000
	maxGlobBytes       = 16 << 20
	maxMatchTextRunes  = 500
)

var (
	sshUserPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
	sshHostPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._:%-]{0,252}$`)
	sshIPv6Pattern = regexp.MustCompile(`^\[[0-9A-Fa-f:.]+\]$`)
)

// Options configures an SSH environment. Host, User and WorkspaceRoot are
// required. KeyFile and KnownHostsFile are local paths; their contents are
// never read or logged by Shelton.
type Options struct {
	Host           string
	Port           int
	User           string
	KeyFile        string
	KnownHostsFile string
	// WorkspaceRoot is the absolute remote directory that bounds file tools.
	// It must already exist on the remote host.
	WorkspaceRoot string
	// SSHPath overrides the ssh client binary. Empty selects "ssh" on PATH.
	SSHPath string
	// EnvWhitelist is accepted for symmetry with the local backend but is not
	// supported over SSH, because OpenSSH does not reliably forward arbitrary
	// environment variables.
	EnvWhitelist   []string
	ProtectedPaths []string
	MaxOutputBytes int
	MaxFileBytes   int64
	StartupTimeout time.Duration
	CleanupTimeout time.Duration
}

// SSH is an env.Environment backed by one multiplexed OpenSSH master
// connection.
type SSH struct {
	port        int
	user        string
	destination string
	sshPath     string
	keyFile     string
	knownHosts  string

	workspace string
	protected []string

	maxOutput int
	maxFile   int64
	startup   time.Duration
	cleanup   time.Duration

	controlDir    string
	controlSocket string

	master     *exec.Cmd
	masterDone chan struct{}
	masterLog  *capture

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// New validates options, opens the SSH master connection and verifies the
// remote workspace. It returns UNAVAILABLE for connection failures and
// INVALID_INPUT for unusable options or a missing workspace.
func New(ctx context.Context, options Options) (*SSH, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "env.ssh", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "env.ssh", err)
	}
	host := strings.TrimSpace(options.Host)
	if host == "" {
		return nil, model.NewError(model.CodeInvalidInput, "env.ssh", "host is empty")
	}
	if !sshHostPattern.MatchString(host) && !sshIPv6Pattern.MatchString(host) {
		return nil, model.NewError(model.CodeInvalidInput, "env.ssh", "host contains unsupported characters")
	}
	user := strings.TrimSpace(options.User)
	if user == "" {
		return nil, model.NewError(model.CodeInvalidInput, "env.ssh", "user is empty")
	}
	if !sshUserPattern.MatchString(user) {
		return nil, model.NewError(model.CodeInvalidInput, "env.ssh", "user contains unsupported characters")
	}
	port := options.Port
	if port == 0 {
		port = 22
	}
	if port < 1 || port > 65535 {
		return nil, model.NewError(model.CodeInvalidInput, "env.ssh", "port must be between 1 and 65535")
	}
	workspace, err := normalizeRemoteWorkspace(options.WorkspaceRoot)
	if err != nil {
		return nil, err
	}
	keyFile, err := expandHome(strings.TrimSpace(options.KeyFile))
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "env.ssh", err, "resolve key path")
	}
	knownHosts, err := expandHome(strings.TrimSpace(options.KnownHostsFile))
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "env.ssh", err, "resolve known_hosts path")
	}
	sshCommand := strings.TrimSpace(options.SSHPath)
	if sshCommand == "" {
		sshCommand = "ssh"
	}
	sshPath, err := exec.LookPath(sshCommand)
	if err != nil {
		if strings.TrimSpace(options.SSHPath) == "" {
			return nil, model.WrapErrorf(model.CodeUnavailable, "env.ssh", err,
				"ssh CLI not found; install OpenSSH or use terminal.backend=local")
		}
		return nil, model.WrapErrorf(model.CodeUnavailable, "env.ssh", err,
			"ssh CLI %q not found", options.SSHPath)
	}
	maxOutput := options.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = 64 << 10
	}
	maxFile := options.MaxFileBytes
	if maxFile <= 0 {
		maxFile = env.DefaultMaxFileBytes
	}
	startup := options.StartupTimeout
	if startup <= 0 {
		startup = defaultStartupTimeout
	}
	cleanup := options.CleanupTimeout
	if cleanup <= 0 {
		cleanup = defaultCleanupTimeout
	}

	controlDir, err := os.MkdirTemp("", "shelton-ssh-*")
	if err != nil {
		return nil, model.WrapError(model.CodeUnavailable, "env.ssh", err)
	}
	if err := os.Chmod(controlDir, 0o700); err != nil {
		_ = os.RemoveAll(controlDir)
		return nil, model.WrapError(model.CodeUnavailable, "env.ssh", err)
	}
	controlSocket := filepath.Join(controlDir, "control")
	if len(controlSocket) >= 100 {
		_ = os.RemoveAll(controlDir)
		return nil, model.NewError(model.CodeInvalidInput, "env.ssh",
			"control socket path is too long; set TMPDIR to a shorter directory")
	}

	d := &SSH{
		port:          port,
		user:          user,
		destination:   destinationFor(host, user),
		sshPath:       sshPath,
		keyFile:       keyFile,
		knownHosts:    knownHosts,
		workspace:     workspace,
		maxOutput:     maxOutput,
		maxFile:       maxFile,
		startup:       startup,
		cleanup:       cleanup,
		controlDir:    controlDir,
		controlSocket: controlSocket,
		masterDone:    make(chan struct{}),
		masterLog:     newCapture(maxOutput),
	}
	if err := d.startMaster(ctx); err != nil {
		_ = d.Close()
		return nil, err
	}
	if err := d.handshake(ctx, options.ProtectedPaths); err != nil {
		_ = d.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, model.WrapError(model.CodeCanceled, "env.ssh", ctxErr)
		}
		return nil, err
	}
	return d, nil
}

// Exec implements env.Environment.
func (d *SSH) Exec(ctx context.Context, spec env.ExecSpec) (env.ExecResult, error) {
	if err := d.validate(ctx, spec); err != nil {
		return env.ExecResult{}, err
	}
	cwd, err := d.resolveCwd(spec.Cwd)
	if err != nil {
		return env.ExecResult{}, err
	}
	cmd := exec.CommandContext(ctx, d.sshPath, d.commandArgs(remoteCommand(cwd, spec.Command))...)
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
		return env.ExecResult{}, fmt.Errorf("start ssh: %w", err)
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
			return result, fmt.Errorf("wait for ssh: %w", waitErr)
		}
	}
	if !timedOut && isSSHInfrastructureFailure(result.ExitCode, result.Stderr) {
		return result, model.NewError(model.CodeUnavailable, "env.ssh.exec",
			"ssh command failed: "+boundedMessage(result.Stderr))
	}
	return result, nil
}

// Start implements env.Environment.
func (d *SSH) Start(ctx context.Context, spec env.ExecSpec) (env.ProcessHandle, error) {
	if err := d.validate(ctx, spec); err != nil {
		return nil, err
	}
	cwd, err := d.resolveCwd(spec.Cwd)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(d.sshPath, d.commandArgs(remoteCommand(cwd, spec.Command))...)
	stdout := newCapture(d.maxOutput)
	stderr := newCapture(d.maxOutput)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = commandWaitDelay
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start ssh: %w", err)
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

// Close asks the master to exit, terminates it if it does not, and removes
// the private control directory. It is idempotent and does not kill
// processes started with Start; the process registry owns those.
func (d *SSH) Close() error {
	if d == nil {
		return nil
	}
	d.closeOnce.Do(func() {
		d.closed.Store(true)
		if d.master != nil {
			checkCtx, cancel := context.WithTimeout(context.Background(), d.cleanup)
			_ = d.exitMaster(checkCtx)
			cancel()
			d.killMaster()
			select {
			case <-d.masterDone:
			case <-time.After(d.cleanup):
				d.closeErr = model.NewError(model.CodeUnavailable, "env.ssh",
					"ssh master did not exit during cleanup")
			}
		}
		if d.controlDir != "" {
			if err := os.RemoveAll(d.controlDir); err != nil && d.closeErr == nil {
				d.closeErr = model.WrapError(model.CodeInternal, "env.ssh", err)
			}
		}
	})
	return d.closeErr
}

func (d *SSH) validate(ctx context.Context, spec env.ExecSpec) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "env.ssh", "context is nil")
	}
	if strings.TrimSpace(spec.Command) == "" {
		return model.NewError(model.CodeInvalidInput, "env.ssh", "command is empty")
	}
	if spec.Timeout < 0 {
		return model.NewError(model.CodeInvalidInput, "env.ssh", "timeout must not be negative")
	}
	return ctx.Err()
}

func (d *SSH) checkOpen() error {
	if d == nil {
		return model.NewError(model.CodeInvalidInput, "env.ssh", "environment is nil")
	}
	if d.closed.Load() {
		return model.NewError(model.CodeUnavailable, "env.ssh", "environment is closed")
	}
	return nil
}

func (d *SSH) resolveCwd(cwd string) (string, error) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return d.workspace, nil
	}
	if strings.ContainsAny(cwd, "\x00\r\n") {
		return "", model.NewError(model.CodeInvalidInput, "env.ssh.cwd", "working directory contains unsupported characters")
	}
	if !path.IsAbs(cwd) {
		cwd = path.Join(d.workspace, cwd)
	}
	return path.Clean(cwd), nil
}

func (d *SSH) startMaster(ctx context.Context) error {
	startCtx, cancel := context.WithTimeout(ctx, d.startup)
	defer cancel()
	args := append(d.commonArgs(), "-M", "-N", "-S", d.controlSocket, d.destination)
	// Do not use CommandContext here: the master must outlive the startup
	// context. Cancellation is handled explicitly below.
	cmd := exec.Command(d.sshPath, args...)
	cmd.Stdout = d.masterLog
	cmd.Stderr = d.masterLog
	cmd.WaitDelay = commandWaitDelay
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return model.WrapErrorf(model.CodeUnavailable, "env.ssh.start", err, "start ssh master")
	}
	d.master = cmd
	go func() {
		_ = cmd.Wait()
		close(d.masterDone)
	}()

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-d.masterDone:
			return model.NewError(model.CodeUnavailable, "env.ssh.start",
				"ssh master exited during startup: "+boundedMessage(d.masterLog.SnapshotText()))
		case <-startCtx.Done():
			if ctx.Err() != nil {
				return model.WrapError(model.CodeCanceled, "env.ssh.start", ctx.Err())
			}
			return model.NewError(model.CodeUnavailable, "env.ssh.start",
				"ssh master did not become ready in time: "+boundedMessage(d.masterLog.SnapshotText()))
		case <-ticker.C:
			if d.checkMaster(startCtx) == nil {
				return nil
			}
		}
	}
}

func (d *SSH) checkMaster(ctx context.Context) error {
	args := append(d.commonArgs(), "-S", d.controlSocket, "-O", "check", d.destination)
	cmd := exec.CommandContext(ctx, d.sshPath, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.WaitDelay = commandWaitDelay
	return cmd.Run()
}

func (d *SSH) exitMaster(ctx context.Context) error {
	args := append(d.commonArgs(), "-S", d.controlSocket, "-O", "exit", d.destination)
	cmd := exec.CommandContext(ctx, d.sshPath, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.WaitDelay = commandWaitDelay
	return cmd.Run()
}

func (d *SSH) killMaster() {
	if d.master != nil {
		terminate(d.master)
	}
}

func (d *SSH) commonArgs() []string {
	args := []string{
		"-T",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "ConnectTimeout=" + strconv.Itoa(int(defaultConnectTimeout/time.Second)),
		"-o", "ServerAliveInterval=30",
		"-o", "ServerAliveCountMax=3",
		"-p", strconv.Itoa(d.port),
		"-l", d.user,
	}
	if d.keyFile != "" {
		args = append(args, "-i", d.keyFile, "-o", "IdentitiesOnly=yes")
	}
	if d.knownHosts != "" {
		args = append(args, "-o", "UserKnownHostsFile="+d.knownHosts)
	}
	return args
}

func (d *SSH) commandArgs(command string) []string {
	args := append(d.commonArgs(), "-S", d.controlSocket, d.destination, command)
	return args
}

func (d *SSH) handshake(ctx context.Context, extraProtected []string) error {
	script := "set -eu\n" +
		"command -v realpath >/dev/null 2>&1 || { echo 'shelton: remote host requires realpath' >&2; exit 127; }\n" +
		"[ -d " + shellQuote(d.workspace) + " ] || { echo 'shelton: remote workspace is not a directory' >&2; exit 2; }\n" +
		"printf 'HOME=%s\\n' \"$(realpath -e -- \"${HOME:-/nonexistent}\" 2>/dev/null || printf '%s' \"${HOME:-}\")\"\n" +
		"printf 'WORKSPACE=%s\\n' \"$(realpath -e -- " + shellQuote(d.workspace) + ")\"\n"
	result, err := d.run(ctx, script, d.maxOutput, nil)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		if result.ExitCode == 2 {
			return model.NewError(model.CodeInvalidInput, "env.ssh.handshake",
				"remote workspace is missing or is not a directory")
		}
		return d.remoteFileError("env.ssh.handshake", result, "verify remote workspace")
	}
	fields := strings.Split(strings.TrimRight(result.Stdout, "\n"), "\n")
	values := make(map[string]string, 2)
	for _, line := range fields {
		name, value, ok := strings.Cut(line, "=")
		if ok {
			values[name] = value
		}
	}
	home := values["HOME"]
	resolved := values["WORKSPACE"]
	if strings.ContainsAny(home, "\x00\r\n") || strings.ContainsAny(resolved, "\x00\r\n") {
		return model.NewError(model.CodeInvalidInput, "env.ssh.handshake",
			"remote home or workspace contains unsupported characters")
	}
	if resolved == "" || !path.IsAbs(resolved) {
		return model.NewError(model.CodeInvalidInput, "env.ssh.handshake",
			"remote workspace did not resolve to an absolute path")
	}
	if reason := remoteSystemPath(resolved); reason != "" {
		return model.NewError(model.CodeInvalidInput, "env.ssh.handshake",
			fmt.Sprintf("refusing remote workspace %q (%s); use a project directory", resolved, reason))
	}
	d.workspace = path.Clean(resolved)
	protected := make([]string, 0, len(extraProtected)+3)
	if home != "" {
		protected = append(protected, path.Join(home, ".ssh"), path.Join(home, ".shelton"))
	}
	protected = append(protected, "/etc")
	for _, raw := range extraProtected {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if !path.IsAbs(entry) || strings.ContainsAny(entry, "\x00\r\n") {
			return model.NewError(model.CodeInvalidInput, "env.ssh.handshake",
				"protected paths must be absolute without control characters")
		}
		protected = append(protected, path.Clean(entry))
	}
	d.protected = uniqueStrings(protected)
	for _, entry := range d.protected {
		if d.workspace == entry || strings.HasPrefix(d.workspace, entry+"/") {
			return model.NewError(model.CodeInvalidInput, "env.ssh.handshake",
				fmt.Sprintf("remote workspace %q is inside protected path %q", d.workspace, entry))
		}
	}
	return nil
}

// run executes one remote command through the existing master and captures
// bounded output. It is used for connection setup and every file operation.
func (d *SSH) run(ctx context.Context, command string, maxOutput int, stdin io.Reader) (env.ExecResult, error) {
	cmd := exec.CommandContext(ctx, d.sshPath, d.commandArgs(command)...)
	stdout := newCapture(maxOutput)
	stderr := newCapture(maxOutput)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if stdin != nil {
		cmd.Stdin = stdin
	}
	cmd.WaitDelay = commandWaitDelay
	cmd.Cancel = func() error {
		terminate(cmd)
		return nil
	}
	configureProcessGroup(cmd)
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return env.ExecResult{}, fmt.Errorf("start ssh: %w", err)
	}
	err := cmd.Wait()
	result := buildResult(cmd, stdout, stderr, started, false)
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) && !errors.Is(err, exec.ErrWaitDelay) {
			return result, fmt.Errorf("wait for ssh: %w", err)
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return result, ctxErr
	}
	return result, nil
}

func (d *SSH) remoteFileError(component string, result env.ExecResult, action string) error {
	stderr := strings.TrimSpace(result.Stderr)
	switch result.ExitCode {
	case 2:
		return model.NewError(model.CodeNotFound, component, action+": remote path does not exist")
	case 64:
		return model.WrapErrorf(model.CodeInvalidInput, component, env.ErrFileTooLarge,
			"%s: remote file exceeds the read limit", action)
	case 125:
		return model.NewError(model.CodeSecurity, component, action+": remote path is protected")
	case 126:
		return model.NewError(model.CodeSecurity, component, action+": remote path escapes the workspace")
	case 127:
		return model.NewError(model.CodeTool, component,
			action+": remote host is missing a required utility (realpath/find/tail/head/stat)")
	}
	if isSSHInfrastructureFailure(result.ExitCode, stderr) {
		return model.NewError(model.CodeUnavailable, component, "ssh command failed: "+boundedMessage(stderr))
	}
	if stderr == "" {
		stderr = fmt.Sprintf("remote command exited with status %d", result.ExitCode)
	}
	return model.NewError(model.CodeTool, component, action+": "+boundedMessage(stderr))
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

func isSSHInfrastructureFailure(exitCode int, stderr string) bool {
	if exitCode != 255 {
		return false
	}
	lower := strings.ToLower(stderr)
	for _, marker := range []string{
		"ssh: connect",
		"ssh: could not resolve",
		"control socket connect",
		"control socket",
		"host key verification failed",
		"permission denied (",
		"connection refused",
		"connection timed out",
		"no route to host",
		"broken pipe",
		"connection reset by peer",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func boundedMessage(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > maxStderrMessage {
		return value[:maxStderrMessage] + "...[truncated]"
	}
	return value
}

func destinationFor(host, user string) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return user + "@" + host
}

func expandHome(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if value == "~" || strings.HasPrefix(value, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if value == "~" {
			return home, nil
		}
		return filepath.Join(home, value[2:]), nil
	}
	return value, nil
}

func normalizeRemoteWorkspace(root string) (string, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return "", model.NewError(model.CodeInvalidInput, "env.ssh", "remote workspace is empty")
	}
	if strings.ContainsAny(root, "\x00\r\n") {
		return "", model.NewError(model.CodeInvalidInput, "env.ssh", "remote workspace contains unsupported characters")
	}
	if !path.IsAbs(root) {
		return "", model.NewError(model.CodeInvalidInput, "env.ssh", "remote workspace must be an absolute path")
	}
	cleaned := path.Clean(root)
	if reason := remoteSystemPath(cleaned); reason != "" {
		return "", model.NewError(model.CodeInvalidInput, "env.ssh",
			fmt.Sprintf("refusing remote workspace %q (%s); use a project directory", cleaned, reason))
	}
	return cleaned, nil
}

// remoteSystemPath rejects remote roots that would expose host system state.
func remoteSystemPath(cleaned string) string {
	if cleaned == "/" {
		return "filesystem root"
	}
	prefixes := []string{
		"/proc", "/sys", "/dev", "/etc", "/boot", "/run",
		"/usr", "/bin", "/sbin", "/lib", "/lib64",
		"/var/lib/docker", "/var/lib/containerd",
	}
	for _, prefix := range prefixes {
		if cleaned == prefix || strings.HasPrefix(cleaned, prefix+"/") {
			return "system path " + prefix
		}
	}
	roots := map[string]bool{
		"/var": true, "/home": true, "/root": true, "/tmp": true,
		"/srv": true, "/opt": true, "/mnt": true, "/media": true,
		"/Users": true, "/private": true, "/Volumes": true,
		"/System": true, "/Library": true, "/Applications": true,
		"/private/tmp": true, "/private/var": true,
	}
	if roots[cleaned] {
		return "system directory"
	}
	return ""
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func remoteCommand(cwd, command string) string {
	if cwd == "" {
		return command
	}
	return "cd " + shellQuote(cwd) + " && " + command
}

var _ env.Environment = (*SSH)(nil)
