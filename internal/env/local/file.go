package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"shelton/internal/env"
	"shelton/internal/model"
	"shelton/internal/security"
)

const (
	defaultGrepResults = 200
	maxGrepResults     = 10_000
	maxGlobResults     = 1_000
	maxMatchTextRunes  = 500
)

var (
	errFileTooLarge = errors.New("file exceeds the local read limit")
	errStopWalk     = errors.New("walk limit reached")
)

// ReadFile implements env.Environment.
func (l *Local) ReadFile(ctx context.Context, filePath string, offset, limit int64) ([]byte, error) {
	if err := validateFileContext(ctx); err != nil {
		return nil, err
	}
	if offset < 0 {
		return nil, model.NewError(model.CodeInvalidInput, "env.local.read_file", "offset must not be negative")
	}
	if limit < 0 {
		return nil, model.NewError(model.CodeInvalidInput, "env.local.read_file", "limit must not be negative")
	}
	resolved, err := l.guard.Resolve(filePath, security.ReadPath)
	if err != nil {
		return nil, err
	}
	data, err := readFileBounded(resolved, l.maxFileBytes)
	if err != nil {
		if errors.Is(err, errFileTooLarge) {
			return nil, model.WrapErrorf(model.CodeInvalidInput, "env.local.read_file", env.ErrFileTooLarge,
				"file %q exceeds %d bytes", filePath, l.maxFileBytes)
		}
		return nil, model.WrapErrorf(model.CodeTool, "env.local.read_file", err, "read file %q", filePath)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if offset >= int64(len(data)) {
		return []byte{}, nil
	}
	end := int64(len(data))
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	return data[offset:end], nil
}

// WriteFile implements env.Environment.
func (l *Local) WriteFile(ctx context.Context, filePath string, data []byte, mode fs.FileMode) error {
	if err := validateFileContext(ctx); err != nil {
		return err
	}
	resolved, err := l.guard.Resolve(filePath, security.WritePath)
	if err != nil {
		return err
	}
	permission := mode.Perm()
	if permission == 0 {
		permission = 0o644
	}
	if err := atomicWriteFile(ctx, resolved, data, permission); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return model.WrapErrorf(model.CodeTool, "env.local.write_file", err, "write file %q", filePath)
	}
	return nil
}

// Stat implements env.Environment.
func (l *Local) Stat(ctx context.Context, filePath string) (env.FileInfo, error) {
	if err := validateFileContext(ctx); err != nil {
		return env.FileInfo{}, err
	}
	resolved, err := l.guard.Resolve(filePath, security.StatPath)
	if err != nil {
		return env.FileInfo{}, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return env.FileInfo{}, model.WrapErrorf(model.CodeTool, "env.local.stat", err, "stat file %q", filePath)
	}
	return env.FileInfo{
		Path:    resolved,
		Size:    info.Size(),
		Mode:    info.Mode(),
		ModTime: info.ModTime(),
		IsDir:   info.IsDir(),
	}, nil
}

// Glob implements env.Environment. Results are workspace-relative, slash
// separated and sorted by the underlying directory walk.
func (l *Local) Glob(ctx context.Context, pattern string) ([]string, error) {
	if err := validateFileContext(ctx); err != nil {
		return nil, err
	}
	cleaned, err := cleanGlobPattern(pattern)
	if err != nil {
		return nil, err
	}
	// Validating the root also rejects a workspace root that is itself on the
	// protected list instead of silently returning no files.
	if _, err := l.guard.Resolve(".", security.DirPath); err != nil {
		return nil, err
	}
	results := make([]string, 0, 16)
	err = filepath.WalkDir(l.workspaceRoot, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if current == l.workspaceRoot {
				return walkErr
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if current == l.workspaceRoot {
			return nil
		}
		if l.guard.Protected(current) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 || entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		relative, err := filepath.Rel(l.workspaceRoot, current)
		if err != nil {
			return nil
		}
		relative = filepath.ToSlash(relative)
		if !matchGlob(cleaned, relative) {
			return nil
		}
		results = append(results, relative)
		if len(results) >= maxGlobResults {
			return errStopWalk
		}
		return nil
	})
	if errors.Is(err, errStopWalk) {
		return results, nil
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, model.WrapErrorf(model.CodeTool, "env.local.glob", err, "glob %q", pattern)
	}
	return results, nil
}

// Grep implements env.Environment. It walks the requested subtree without
// following symbolic links and skips protected paths, binary files and files
// above the configured size limit.
func (l *Local) Grep(ctx context.Context, pattern, searchPath string, options env.GrepOptions) ([]env.Match, error) {
	if err := validateFileContext(ctx); err != nil {
		return nil, err
	}
	if pattern == "" {
		return nil, model.NewError(model.CodeInvalidInput, "env.local.grep", "pattern is empty")
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "env.local.grep", err, "compile pattern")
	}
	if searchPath == "" {
		searchPath = "."
	}
	root, err := l.guard.Resolve(searchPath, security.DirPath)
	if err != nil {
		return nil, err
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
	if maxFileBytes > l.maxFileBytes {
		maxFileBytes = l.maxFileBytes
	}
	excluded := make(map[string]bool, len(options.ExcludeDirs))
	for _, name := range options.ExcludeDirs {
		if name != "" {
			excluded[name] = true
		}
	}

	matches := make([]env.Match, 0, min(maxResults, 64))
	err = filepath.WalkDir(root, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if current == root {
				return walkErr
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if current == root {
			return nil
		}
		if l.guard.Protected(current) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			if excluded[entry.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		relative, err := filepath.Rel(l.workspaceRoot, current)
		if err != nil {
			return nil
		}
		relative = filepath.ToSlash(relative)
		if globPattern != "" && !matchGlob(globPattern, relative) {
			return nil
		}
		if info.Size() > maxFileBytes {
			return nil
		}
		data, err := readFileBounded(current, maxFileBytes)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return nil
		}
		if isBinaryData(data) {
			return nil
		}
		lines := splitFileLines(data)
		for index, line := range lines {
			if index%1024 == 0 && ctx.Err() != nil {
				return ctx.Err()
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
				return errStopWalk
			}
		}
		return nil
	})
	if errors.Is(err, errStopWalk) {
		return matches, nil
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, model.WrapErrorf(model.CodeTool, "env.local.grep", err, "search %q", searchPath)
	}
	return matches, nil
}

func validateFileContext(ctx context.Context) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "env.local.file", "context is nil")
	}
	return ctx.Err()
}

func readFileBounded(filePath string, maxBytes int64) ([]byte, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: more than %d bytes", errFileTooLarge, maxBytes)
	}
	return data, nil
}

func atomicWriteFile(ctx context.Context, target string, data []byte, mode fs.FileMode) (err error) {
	directory := filepath.Dir(target)
	temp, err := os.CreateTemp(directory, ".shelton-write-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = temp.Close()
		}
		if err != nil {
			_ = os.Remove(tempName)
		}
	}()

	if _, err = temp.Write(data); err != nil {
		return err
	}
	if err = temp.Sync(); err != nil {
		return err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
		return err
	}
	if err = temp.Close(); err != nil {
		return err
	}
	closed = true
	// Keep the partial file at CreateTemp's 0600 until the full content is on
	// disk, then apply the target mode immediately before the atomic rename.
	if err = os.Chmod(tempName, mode); err != nil {
		return err
	}
	if err = os.Rename(tempName, target); err != nil {
		return err
	}
	return nil
}

func cleanGlobPattern(pattern string) (string, error) {
	if strings.TrimSpace(pattern) == "" {
		return "", model.NewError(model.CodeInvalidInput, "env.local.glob", "pattern is empty")
	}
	if strings.ContainsRune(pattern, 0) {
		return "", model.NewError(model.CodeInvalidInput, "env.local.glob", "pattern contains a NUL byte")
	}
	normalized := filepath.ToSlash(filepath.FromSlash(pattern))
	if filepath.IsAbs(filepath.FromSlash(normalized)) {
		return "", model.NewError(model.CodeInvalidInput, "env.local.glob", "pattern must be relative to the workspace")
	}
	cleanedPath := filepath.ToSlash(filepath.Clean(filepath.FromSlash(normalized)))
	if cleanedPath == ".." || strings.HasPrefix(cleanedPath, "../") {
		return "", model.NewError(model.CodeInvalidInput, "env.local.glob", "pattern escapes the workspace")
	}
	if _, err := path.Match(cleanedPath, ""); err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "env.local.glob", err, "invalid glob pattern")
	}
	return cleanedPath, nil
}

func isBinaryData(data []byte) bool {
	return bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data)
}

func matchGlob(pattern, relative string) bool {
	pattern = filepath.ToSlash(pattern)
	if strings.Contains(pattern, "/") {
		matched, _ := path.Match(pattern, relative)
		return matched
	}
	matched, _ := path.Match(pattern, path.Base(relative))
	return matched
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
