package checkpoint

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"shelton/internal/model"
)

const (
	gitOutputLimit = 4 << 20
	// maxRestoreBlobBytes bounds a single restored file. It is larger than the
	// metadata/output limit because `git cat-file blob` streams file contents.
	maxRestoreBlobBytes = 64 << 20
)

type gitRunner struct {
	gitPath   string
	repoDir   string
	workspace string
	stateDir  string

	mu      sync.Mutex
	ready   bool
	initErr error
}

func newGitRunner(gitPath, repoDir, workspace, stateDir string) *gitRunner {
	if strings.TrimSpace(gitPath) == "" {
		gitPath = "git"
	}
	return &gitRunner{
		gitPath:   gitPath,
		repoDir:   repoDir,
		workspace: workspace,
		stateDir:  stateDir,
	}
}

func (g *gitRunner) ensureRepo(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ready {
		return nil
	}
	// A previous context cancellation must not poison the manager permanently.
	if _, err := os.Stat(filepath.Join(g.repoDir, "HEAD")); err == nil {
		g.ready = true
		g.initErr = nil
		return nil
	}
	path, err := exec.LookPath(g.gitPath)
	if err != nil {
		g.initErr = model.WrapError(model.CodeUnavailable, "checkpoint.git",
			fmt.Errorf("git executable %q not found; checkpoint.enabled requires git", g.gitPath))
		return g.initErr
	}
	g.gitPath = path
	if err := os.MkdirAll(g.repoDir, 0o700); err != nil {
		g.initErr = model.WrapError(model.CodeStore, "checkpoint.git.init", err)
		return g.initErr
	}
	if err := g.initRepo(ctx); err != nil {
		g.initErr = err
		return err
	}
	g.ready = true
	g.initErr = nil
	return nil
}

// snapshot writes the candidate files to a root commit and returns its tree
// and commit hashes. Root commits let pruning drop old snapshots independently.
func (g *gitRunner) snapshot(ctx context.Context, files []fileEntry) (tree, commit string, err error) {
	tree, err = g.writeTree(ctx, files)
	if err != nil {
		return "", "", err
	}
	commit, err = g.commitTree(ctx, tree)
	if err != nil {
		return "", "", err
	}
	return tree, commit, nil
}

func (g *gitRunner) commitTree(ctx context.Context, tree string) (string, error) {
	output, err := g.run(ctx, "", "commit-tree", tree, "-m", "shelton checkpoint")
	if err != nil {
		return "", err
	}
	return firstLine(output), nil
}

func (g *gitRunner) addRef(ctx context.Context, commit string) error {
	_, err := g.run(ctx, "", "update-ref", "refs/checkpoints/"+commit, commit)
	return err
}

func (g *gitRunner) deleteRef(ctx context.Context, commit string) error {
	_, err := g.run(ctx, "", "update-ref", "-d", "refs/checkpoints/"+commit)
	return err
}

func (g *gitRunner) writeTree(ctx context.Context, files []fileEntry) (string, error) {
	indexFile, err := tempIndexPath(g.stateDir)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = os.Remove(indexFile)
		_ = os.Remove(indexFile + ".lock")
	}()
	if len(files) == 0 {
		if _, err := g.runIndex(ctx, indexFile, nil, "read-tree", "--empty"); err != nil {
			return "", err
		}
		output, err := g.runIndex(ctx, indexFile, nil, "write-tree")
		if err != nil {
			return "", err
		}
		return firstLine(output), nil
	}
	hashes := make([]string, len(files))
	batchPaths := make([]string, 0, len(files))
	batchIndexes := make([]int, 0, len(files))
	for index, file := range files {
		if file.Symlink || strings.ContainsAny(file.Path, "\r\n") {
			continue
		}
		batchPaths = append(batchPaths, file.Path)
		batchIndexes = append(batchIndexes, index)
	}
	if len(batchPaths) > 0 {
		stdin := strings.Join(batchPaths, "\n") + "\n"
		output, err := g.runIndex(ctx, indexFile, []byte(stdin),
			"hash-object", "-w", "--no-filters", "--stdin-paths")
		if err != nil {
			return "", err
		}
		lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
		if len(lines) != len(batchPaths) {
			return "", model.NewError(model.CodeTool, "checkpoint.git",
				"git hash-object returned an unexpected number of objects")
		}
		for offset, line := range lines {
			hashes[batchIndexes[offset]] = strings.TrimSpace(line)
		}
	}
	for index, file := range files {
		if file.Symlink {
			output, err := g.runIndex(ctx, indexFile, []byte(file.SymlinkTarget),
				"hash-object", "-w", "--stdin", "--no-filters")
			if err != nil {
				return "", err
			}
			hashes[index] = firstLine(output)
			continue
		}
		if !strings.ContainsAny(file.Path, "\r\n") {
			continue
		}
		output, err := g.runIndex(ctx, indexFile, nil,
			"hash-object", "-w", "--no-filters", "--", file.Path)
		if err != nil {
			return "", err
		}
		hashes[index] = firstLine(output)
	}
	var indexInfo bytes.Buffer
	for index, file := range files {
		if hashes[index] == "" {
			return "", model.NewError(model.CodeTool, "checkpoint.git",
				fmt.Sprintf("missing blob for %s", file.Path))
		}
		mode := "100644"
		if file.Symlink {
			mode = "120000"
		} else if file.Executable {
			mode = "100755"
		}
		indexInfo.WriteString(mode)
		indexInfo.WriteByte(' ')
		indexInfo.WriteString(hashes[index])
		indexInfo.WriteByte('\t')
		indexInfo.WriteString(file.Path)
		indexInfo.WriteByte(0)
	}
	if _, err := g.runIndex(ctx, indexFile, indexInfo.Bytes(),
		"update-index", "-z", "--add", "--index-info"); err != nil {
		return "", err
	}
	output, err := g.runIndex(ctx, indexFile, nil, "write-tree")
	if err != nil {
		return "", err
	}
	return firstLine(output), nil
}

func (g *gitRunner) diffTrees(ctx context.Context, before, after string) ([]string, error) {
	output, err := g.run(ctx, "", "diff-tree", "-r", "--no-commit-id", "--name-only",
		"-z", "--no-renames", before, after)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(output, "\x00")
	paths := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		paths = append(paths, part)
	}
	return paths, nil
}

type treeEntry struct {
	Mode string
	Hash string
	Type string
}

// lookup returns nil when path is absent from the commit's tree.
func (g *gitRunner) lookup(ctx context.Context, commit, relative string) (*treeEntry, error) {
	output, err := g.run(ctx, "", "ls-tree", "-z", commit, "--", relative)
	if err != nil {
		return nil, err
	}
	output = strings.TrimSuffix(output, "\x00")
	if output == "" {
		return nil, nil
	}
	header, listedPath, ok := strings.Cut(output, "\t")
	if !ok {
		return nil, model.NewError(model.CodeTool, "checkpoint.git", "unexpected git ls-tree output")
	}
	fields := strings.Fields(header)
	if len(fields) < 3 {
		return nil, model.NewError(model.CodeTool, "checkpoint.git", "unexpected git ls-tree header")
	}
	if listedPath != relative {
		return nil, model.NewError(model.CodeTool, "checkpoint.git", "git ls-tree returned a different path")
	}
	return &treeEntry{Mode: fields[0], Type: fields[1], Hash: fields[2]}, nil
}

func (g *gitRunner) readBlob(ctx context.Context, entry treeEntry) ([]byte, error) {
	if entry.Type != "blob" {
		return nil, model.NewError(model.CodeTool, "checkpoint.git", "snapshot entry is not a blob")
	}
	sizeOutput, err := g.run(ctx, "", "cat-file", "-s", entry.Hash)
	if err != nil {
		return nil, err
	}
	size, err := strconv.ParseInt(strings.TrimSpace(sizeOutput), 10, 64)
	if err != nil {
		return nil, model.WrapError(model.CodeTool, "checkpoint.git", err)
	}
	if size < 0 || size > maxRestoreBlobBytes {
		return nil, model.NewError(model.CodeTool, "checkpoint.git", "snapshot blob exceeds the restore limit")
	}
	output, err := g.runBytes(ctx, "", "cat-file", "blob", entry.Hash)
	if err != nil {
		return nil, err
	}
	return output, nil
}

func (g *gitRunner) countObjects(ctx context.Context) (int64, error) {
	output, err := g.run(ctx, "", "count-objects", "-v")
	if err != nil {
		return 0, err
	}
	var total int64
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "size", "size-pack":
			field := strings.TrimSpace(value)
			if space := strings.IndexByte(field, ' '); space >= 0 {
				field = field[:space]
			}
			kib, err := strconv.ParseInt(field, 10, 64)
			if err != nil {
				continue
			}
			total += kib * 1024
		}
	}
	return total, nil
}

func (g *gitRunner) gc(ctx context.Context) error {
	_, err := g.run(ctx, "", "gc", "--prune=now", "--quiet")
	return err
}

func (g *gitRunner) run(ctx context.Context, indexFile string, args ...string) (string, error) {
	output, err := g.runInput(ctx, indexFile, nil, args...)
	return string(output), err
}

func (g *gitRunner) runIndex(ctx context.Context, indexFile string, stdin []byte, args ...string) (string, error) {
	output, err := g.runInput(ctx, indexFile, stdin, args...)
	return string(output), err
}

// runBytes allows up to maxRestoreBlobBytes of stdout so file contents can be
// restored above the metadata output limit.
func (g *gitRunner) runBytes(ctx context.Context, indexFile string, args ...string) ([]byte, error) {
	return g.runInputLimit(ctx, indexFile, nil, maxRestoreBlobBytes, args...)
}

// initRepo runs git init without the --git-dir/--work-tree globals, which git
// rejects for init. The repository path is absolute, so the workspace remains
// the working directory only to keep any relative config stable.
func (g *gitRunner) initRepo(ctx context.Context) error {
	_, err := g.runCommand(ctx, "", nil, false, gitOutputLimit, "init", "--quiet", "--bare", g.repoDir)
	return err
}

func (g *gitRunner) runInput(ctx context.Context, indexFile string, stdin []byte, args ...string) ([]byte, error) {
	return g.runInputLimit(ctx, indexFile, stdin, gitOutputLimit, args...)
}

func (g *gitRunner) runInputLimit(ctx context.Context, indexFile string, stdin []byte, outputLimit int, args ...string) ([]byte, error) {
	return g.runCommand(ctx, indexFile, stdin, true, outputLimit, args...)
}

func (g *gitRunner) runCommand(ctx context.Context, indexFile string, stdin []byte, withRepo bool, outputLimit int, args ...string) ([]byte, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	full := make([]string, 0, len(args)+16)
	if withRepo {
		full = append(full,
			"--git-dir", g.repoDir,
			"--work-tree", g.workspace,
		)
	}
	full = append(full,
		"-c", "core.autocrlf=false",
		"-c", "core.hooksPath="+filepath.Join(g.stateDir, "no-hooks"),
		"-c", "commit.gpgsign=false",
		"-c", "tag.gpgsign=false",
		"-c", "gc.auto=0",
	)
	full = append(full, args...)
	command := exec.CommandContext(ctx, g.gitPath, full...)
	command.Dir = g.workspace
	command.Env = g.environment(indexFile)
	if stdin != nil {
		command.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, model.WrapError(model.CodeCanceled, "checkpoint.git", ctxErr)
		}
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 2000 {
			detail = detail[:2000] + "..."
		}
		if detail == "" {
			detail = err.Error()
		}
		return nil, model.WrapErrorf(model.CodeTool, "checkpoint.git", err, "git %s: %s",
			gitSubcommand(args), detail)
	}
	if stdout.Len() > outputLimit {
		return nil, model.NewError(model.CodeTool, "checkpoint.git", "git output exceeds the checkpoint limit")
	}
	return stdout.Bytes(), nil
}

// gitEnvPassthrough is the only host environment inherited by git. API keys,
// tokens and other Shelton secrets must never reach a subprocess, even one as
// trusted as git.
var gitEnvPassthrough = []string{
	"PATH", "HOME", "TMPDIR", "TMP", "TEMP", "LANG", "LC_ALL", "LC_CTYPE", "TZ",
	"SYSTEMROOT", "WINDIR", "COMSPEC", "USERPROFILE", "PROGRAMDATA", "PROGRAMFILES", "PROGRAMFILES(X86)",
}

func (g *gitRunner) environment(indexFile string) []string {
	env := make([]string, 0, len(gitEnvPassthrough)+12)
	for _, name := range gitEnvPassthrough {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	env = append(env,
		"GIT_CONFIG_GLOBAL="+filepath.Join(g.stateDir, "gitconfig"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_LITERAL_PATHSPECS=1",
		"GIT_AUTHOR_NAME=Shelton",
		"GIT_AUTHOR_EMAIL=shelton@localhost",
		"GIT_COMMITTER_NAME=Shelton",
		"GIT_COMMITTER_EMAIL=shelton@localhost",
	)
	if indexFile != "" {
		env = append(env, "GIT_INDEX_FILE="+indexFile)
	}
	return env
}

func gitSubcommand(args []string) string {
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			return arg
		}
	}
	return "command"
}

func firstLine(value string) string {
	if line, _, ok := strings.Cut(strings.TrimSpace(value), "\n"); ok {
		return strings.TrimSpace(line)
	}
	return strings.TrimSpace(value)
}

func tempIndexPath(dir string) (string, error) {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", model.WrapError(model.CodeInternal, "checkpoint.git", err)
	}
	return filepath.Join(dir, ".index-"+hex.EncodeToString(random[:])), nil
}
