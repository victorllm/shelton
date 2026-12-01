package ssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"shelton/internal/env"
	"shelton/internal/model"
)

const maxGrepFiles = 5_000

// ReadFile implements env.Environment.
func (d *SSH) ReadFile(ctx context.Context, filePath string, offset, limit int64) ([]byte, error) {
	if err := d.validateFileContext(ctx); err != nil {
		return nil, err
	}
	if offset < 0 {
		return nil, model.NewError(model.CodeInvalidInput, "env.ssh.read_file", "offset must not be negative")
	}
	if limit < 0 {
		return nil, model.NewError(model.CodeInvalidInput, "env.ssh.read_file", "limit must not be negative")
	}
	target, err := d.resolveRemotePath(filePath)
	if err != nil {
		return nil, err
	}
	script := d.guardPrologue() +
		d.resolveTargetScript(target) +
		fmt.Sprintf(`
[ -f "$target" ] || { echo 'shelton: path is not a regular file' >&2; exit 66; }
shelton_size=$(wc -c < "$target")
[ "$shelton_size" -le %d ] || { echo 'shelton: file too large' >&2; exit 64; }
if [ %d -ge "$shelton_size" ]; then exit 0; fi
shelton_count=%d
if [ "$shelton_count" -le 0 ] || [ $((%d + shelton_count)) -gt "$shelton_size" ]; then
  shelton_count=$((shelton_size - %d))
fi
tail -c +$((%d + 1)) -- "$target" | head -c "$shelton_count"
`, d.maxFile, offset, limit, offset, offset, offset)
	result, err := d.run(ctx, script, d.fileCaptureLimit(), nil)
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		return nil, d.remoteFileError("env.ssh.read_file", result, fmt.Sprintf("read %q", filePath))
	}
	return []byte(result.Stdout), nil
}

// WriteFile implements env.Environment.
func (d *SSH) WriteFile(ctx context.Context, filePath string, data []byte, mode fs.FileMode) error {
	if err := d.validateFileContext(ctx); err != nil {
		return err
	}
	target, err := d.resolveRemotePath(filePath)
	if err != nil {
		return err
	}
	permission := mode.Perm()
	if permission == 0 {
		permission = 0o644
	}
	script := d.guardPrologue() +
		"command -v mktemp >/dev/null 2>&1 && command -v dirname >/dev/null 2>&1 && command -v basename >/dev/null 2>&1 || exit 127\n" +
		fmt.Sprintf("target=%s\n", shellQuote(target)) +
		`shelton_parent=$(dirname -- "$target") || exit 127
shelton_base=$(basename -- "$target") || exit 127
shelton_parent=$(realpath -e -- "$shelton_parent") || { echo 'shelton: parent directory does not exist' >&2; exit 2; }
shelton_check "$shelton_parent"
if [ -e "$target" ] || [ -L "$target" ]; then
  shelton_target=$(realpath -e -- "$target") || { echo 'shelton: target is a dangling link' >&2; exit 2; }
else
  shelton_target="$shelton_parent/$shelton_base"
fi
shelton_check "$shelton_target"
if [ -d "$shelton_target" ]; then echo 'shelton: target is a directory' >&2; exit 66; fi
if [ -e "$shelton_target" ] && [ ! -f "$shelton_target" ]; then echo 'shelton: target is not a regular file' >&2; exit 66; fi
shelton_tmp=$(mktemp "$shelton_parent/.shelton-write-XXXXXX") || { echo 'shelton: cannot create temporary file' >&2; exit 5; }
trap 'rm -f "$shelton_tmp"' EXIT HUP INT TERM
cat > "$shelton_tmp"
chmod ` + fmt.Sprintf("%04o", permission) + ` "$shelton_tmp"
mv -f -- "$shelton_tmp" "$shelton_target"
trap - EXIT HUP INT TERM
`
	result, err := d.run(ctx, script, d.maxOutput, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return d.remoteFileError("env.ssh.write_file", result, fmt.Sprintf("write %q", filePath))
	}
	return nil
}

// Stat implements env.Environment.
func (d *SSH) Stat(ctx context.Context, filePath string) (env.FileInfo, error) {
	if err := d.validateFileContext(ctx); err != nil {
		return env.FileInfo{}, err
	}
	target, err := d.resolveRemotePath(filePath)
	if err != nil {
		return env.FileInfo{}, err
	}
	script := d.guardPrologue() +
		"command -v stat >/dev/null 2>&1 || { echo 'shelton: remote host requires stat' >&2; exit 127; }\n" +
		d.resolveTargetScript(target) +
		`if [ -d "$target" ]; then
  shelton_isdir=1
  shelton_size=0
elif [ -f "$target" ]; then
  shelton_isdir=0
  shelton_size=$(wc -c < "$target")
else
  echo 'shelton: path is not a regular file' >&2
  exit 66
fi
shelton_mode=$(stat -c %a -- "$target" 2>/dev/null || stat -f %Lp "$target" 2>/dev/null) || { echo 'shelton: stat failed' >&2; exit 127; }
shelton_mtime=$(stat -c %Y -- "$target" 2>/dev/null || stat -f %m "$target" 2>/dev/null) || { echo 'shelton: stat failed' >&2; exit 127; }
printf 'STAT %s %s %s %s\n' "$shelton_isdir" "$shelton_size" "$shelton_mode" "$shelton_mtime"
`
	result, err := d.run(ctx, script, d.maxOutput, nil)
	if err != nil {
		return env.FileInfo{}, err
	}
	if result.ExitCode != 0 {
		return env.FileInfo{}, d.remoteFileError("env.ssh.stat", result, fmt.Sprintf("stat %q", filePath))
	}
	line := strings.TrimSpace(result.Stdout)
	if !strings.HasPrefix(line, "STAT ") {
		return env.FileInfo{}, model.NewError(model.CodeTool, "env.ssh.stat", "unexpected remote stat output")
	}
	fields := strings.Fields(strings.TrimPrefix(line, "STAT "))
	if len(fields) != 4 {
		return env.FileInfo{}, model.NewError(model.CodeTool, "env.ssh.stat", "unexpected remote stat output")
	}
	size, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return env.FileInfo{}, model.NewError(model.CodeTool, "env.ssh.stat", "remote stat returned an invalid size")
	}
	modeBits, err := strconv.ParseUint(fields[2], 8, 32)
	if err != nil {
		return env.FileInfo{}, model.NewError(model.CodeTool, "env.ssh.stat", "remote stat returned an invalid mode")
	}
	seconds, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil {
		return env.FileInfo{}, model.NewError(model.CodeTool, "env.ssh.stat", "remote stat returned an invalid mtime")
	}
	permission := fs.FileMode(modeBits).Perm()
	if fields[0] == "1" {
		permission |= fs.ModeDir
	}
	return env.FileInfo{
		Path:    target,
		Size:    size,
		Mode:    permission,
		ModTime: time.Unix(seconds, 0),
		IsDir:   fields[0] == "1",
	}, nil
}

// Glob implements env.Environment. It lists remote regular files and applies
// the same path.Match semantics as the local backend. Results are sorted and
// bounded to 1000 entries.
func (d *SSH) Glob(ctx context.Context, pattern string) ([]string, error) {
	if err := d.validateFileContext(ctx); err != nil {
		return nil, err
	}
	cleaned, err := cleanGlobPattern(pattern)
	if err != nil {
		return nil, err
	}
	files, err := d.listFiles(ctx, d.workspace)
	if err != nil {
		return nil, err
	}
	results := make([]string, 0, 16)
	for _, file := range files {
		if d.isProtected(file) {
			continue
		}
		relative, ok := d.relativePath(file)
		if !ok {
			continue
		}
		if !matchGlob(cleaned, relative) {
			continue
		}
		results = append(results, relative)
		if len(results) >= maxGlobResults {
			break
		}
	}
	sort.Strings(results)
	return results, nil
}

// Grep implements env.Environment. Go regular expressions are evaluated
// locally on files fetched over SSH, so the semantics match the local
// backend. Candidate files are bounded to keep an SSH search from running
// unboundedly; the first 5000 regular files are considered.
func (d *SSH) Grep(ctx context.Context, pattern, searchPath string, options env.GrepOptions) ([]env.Match, error) {
	if err := d.validateFileContext(ctx); err != nil {
		return nil, err
	}
	if pattern == "" {
		return nil, model.NewError(model.CodeInvalidInput, "env.ssh.grep", "pattern is empty")
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "env.ssh.grep", err, "compile pattern")
	}
	if strings.TrimSpace(searchPath) == "" {
		searchPath = "."
	}
	root, err := d.resolveRemotePath(searchPath)
	if err != nil {
		return nil, err
	}
	info, err := d.Stat(ctx, root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir {
		return nil, model.NewError(model.CodeInvalidInput, "env.ssh.grep", "search path is not a directory")
	}
	var globPattern string
	if options.Glob != "" {
		globPattern, err = cleanGlobPattern(options.Glob)
		if err != nil {
			return nil, err
		}
	}
	maxResults := options.MaxResults
	if maxResults <= 0 {
		maxResults = defaultGrepResults
	}
	if maxResults > maxGrepResults {
		maxResults = maxGrepResults
	}
	maxFileBytes := options.MaxFileBytes
	if maxFileBytes <= 0 {
		maxFileBytes = env.DefaultSearchFileBytes
	}
	if maxFileBytes > d.maxFile {
		maxFileBytes = d.maxFile
	}
	excluded := make(map[string]bool, len(options.ExcludeDirs))
	for _, name := range options.ExcludeDirs {
		if name != "" {
			excluded[name] = true
		}
	}

	files, err := d.listFiles(ctx, root)
	if err != nil {
		return nil, err
	}
	matches := make([]env.Match, 0, min(maxResults, 64))
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if d.isProtected(file) {
			continue
		}
		relative, ok := d.relativePath(file)
		if !ok {
			continue
		}
		if len(matches) >= maxResults {
			break
		}
		if excludedFile(relative, excluded) {
			continue
		}
		if globPattern != "" && !matchGlob(globPattern, relative) {
			continue
		}
		data, err := d.readBounded(ctx, file, maxFileBytes)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, env.ErrFileTooLarge) {
				continue
			}
			continue
		}
		if isBinaryData(data) {
			continue
		}
		lines := splitFileLines(data)
		for index, line := range lines {
			if index&1023 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			line = strings.TrimSuffix(line, "\r")
			if !compiled.MatchString(line) {
				continue
			}
			matches = append(matches, env.Match{
				Path: relative,
				Line: index + 1,
				Text: truncateRunes(line, maxMatchTextRunes),
			})
			if len(matches) >= maxResults {
				break
			}
		}
	}
	return matches, nil
}

func (d *SSH) readBounded(ctx context.Context, target string, maxBytes int64) ([]byte, error) {
	script := d.guardPrologue() +
		d.resolveTargetScript(target) +
		fmt.Sprintf(`
[ -f "$target" ] || { echo 'shelton: path is not a regular file' >&2; exit 66; }
shelton_size=$(wc -c < "$target")
[ "$shelton_size" -le %d ] || { echo 'shelton: file too large' >&2; exit 64; }
cat -- "$target"
`, maxBytes)
	result, err := d.run(ctx, script, int(maxBytes)+1, nil)
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		return nil, d.remoteFileError("env.ssh.read_file", result, fmt.Sprintf("read %q", target))
	}
	return []byte(result.Stdout), nil
}

// listFiles returns absolute regular-file paths under root. Protected paths
// are filtered later by callers.
func (d *SSH) listFiles(ctx context.Context, root string) ([]string, error) {
	script := "set -eu\n" +
		"command -v find >/dev/null 2>&1 && command -v head >/dev/null 2>&1 || { echo 'shelton: remote host requires find and head' >&2; exit 127; }\n" +
		"find " + shellQuote(root) + " -type f -print0 2>/dev/null | head -c " + strconv.Itoa(maxGlobBytes) + "\n"
	result, err := d.run(ctx, script, maxGlobBytes+1024, nil)
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		return nil, d.remoteFileError("env.ssh.list", result, "list remote files")
	}
	records := bytes.Split([]byte(result.Stdout), []byte{0})
	files := make([]string, 0, len(records))
	for index, record := range records {
		if len(record) == 0 {
			continue
		}
		// find -print0 always terminates a path with NUL. A non-empty final
		// record means head cut the stream mid-path; discard that fragment.
		if index == len(records)-1 {
			continue
		}
		files = append(files, string(record))
		if len(files) >= maxGrepFiles {
			break
		}
	}
	// find does not promise an order; sort so Glob/Grep results match the
	// lexical walk order of the local backend.
	sort.Strings(files)
	return files, nil
}

func (d *SSH) resolveRemotePath(candidate string) (string, error) {
	if err := d.checkOpen(); err != nil {
		return "", err
	}
	if candidate == "" {
		return "", model.NewError(model.CodeInvalidInput, "env.ssh.path", "path is empty")
	}
	if strings.ContainsAny(candidate, "\x00\r\n") {
		return "", model.NewError(model.CodeInvalidInput, "env.ssh.path", "path contains unsupported characters")
	}
	if !path.IsAbs(candidate) {
		candidate = path.Join(d.workspace, candidate)
	}
	cleaned := path.Clean(candidate)
	if cleaned != d.workspace && !strings.HasPrefix(cleaned, d.workspace+"/") {
		return "", model.NewError(model.CodeSecurity, "env.ssh.path",
			fmt.Sprintf("path %q escapes the remote workspace", candidate))
	}
	return cleaned, nil
}

func (d *SSH) validateFileContext(ctx context.Context) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "env.ssh.file", "context is nil")
	}
	return ctx.Err()
}

func (d *SSH) guardPrologue() string {
	return "set -eu\n" +
		"command -v realpath >/dev/null 2>&1 || { echo 'shelton: remote host requires realpath' >&2; exit 127; }\n" +
		"shelton_root=" + shellQuote(d.workspace) + "\n" +
		d.guardFunction()
}

// guardFunction defines shelton_check, which rejects paths outside the
// workspace and paths under the remote protected roots.
func (d *SSH) guardFunction() string {
	var builder strings.Builder
	builder.WriteString("shelton_check() {\n")
	builder.WriteString("  case \"$1\" in \"$shelton_root\"|\"$shelton_root\"/*) ;; *) echo 'shelton: path escapes the workspace' >&2; exit 126 ;; esac\n")
	for _, protected := range d.protected {
		fmt.Fprintf(&builder, "  case \"$1\" in %s|%s/*) echo 'shelton: path is protected' >&2; exit 125 ;; esac\n",
			shellQuote(protected), shellQuote(protected))
	}
	builder.WriteString("}\n")
	return builder.String()
}

// resolveTargetScript resolves path into target and runs the guard.
func (d *SSH) resolveTargetScript(target string) string {
	return "target=$(realpath -e -- " + shellQuote(target) + ") || { echo 'shelton: path does not exist' >&2; exit 2; }\n" +
		"shelton_check \"$target\"\n"
}

func (d *SSH) isProtected(target string) bool {
	for _, protected := range d.protected {
		if target == protected || strings.HasPrefix(target, protected+"/") {
			return true
		}
	}
	return false
}

func (d *SSH) relativePath(target string) (string, bool) {
	if target == d.workspace {
		return "", false
	}
	prefix := d.workspace + "/"
	if !strings.HasPrefix(target, prefix) {
		return "", false
	}
	return strings.TrimPrefix(target, prefix), true
}

func (d *SSH) fileCaptureLimit() int {
	return int(d.maxFile) + 1
}

func cleanGlobPattern(pattern string) (string, error) {
	if strings.TrimSpace(pattern) == "" {
		return "", model.NewError(model.CodeInvalidInput, "env.ssh.glob", "pattern is empty")
	}
	if strings.ContainsRune(pattern, 0) {
		return "", model.NewError(model.CodeInvalidInput, "env.ssh.glob", "pattern contains a NUL byte")
	}
	if path.IsAbs(pattern) {
		return "", model.NewError(model.CodeInvalidInput, "env.ssh.glob", "pattern must be relative to the workspace")
	}
	cleaned := path.Clean(pattern)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", model.NewError(model.CodeInvalidInput, "env.ssh.glob", "pattern escapes the workspace")
	}
	if _, err := path.Match(cleaned, ""); err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "env.ssh.glob", err, "invalid glob pattern")
	}
	return cleaned, nil
}

func matchGlob(pattern, relative string) bool {
	if strings.Contains(pattern, "/") {
		matched, _ := path.Match(pattern, relative)
		return matched
	}
	matched, _ := path.Match(pattern, path.Base(relative))
	return matched
}

func excludedFile(relative string, excluded map[string]bool) bool {
	if len(excluded) == 0 {
		return false
	}
	parts := strings.Split(relative, "/")
	for _, part := range parts[:len(parts)-1] {
		if excluded[part] {
			return true
		}
	}
	return false
}

func isBinaryData(data []byte) bool {
	return bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data)
}

func splitFileLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(value) <= limit {
		return value
	}
	return string([]rune(value)[:limit])
}
