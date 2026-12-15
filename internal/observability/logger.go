package observability

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// LoggerOptions controls logger construction.
type LoggerOptions struct {
	Level     string
	Leveler   slog.Leveler
	Format    string
	File      string
	Writer    io.Writer
	AddSource bool
}

// NewLogger builds a structured logger with redaction enabled. If Writer is
// set it takes precedence over File. When File is used, the parent directory
// is created with 0700 and the file is opened with 0600.
//
// The returned closer is non-nil only when the logger owns an opened file; the
// caller must close it during shutdown.
func NewLogger(opts LoggerOptions) (*slog.Logger, io.Closer, error) {
	level, err := parseLevel(opts.Level)
	if err != nil {
		return nil, nil, err
	}
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" {
		format = "text"
	}
	if format != "text" && format != "json" {
		return nil, nil, fmt.Errorf("unsupported log format %q: use text or json", opts.Format)
	}

	var (
		writer io.Writer = os.Stderr
		closer io.Closer
	)
	switch {
	case opts.Writer != nil:
		writer = opts.Writer
	case strings.TrimSpace(opts.File) != "":
		file, err := openLogFile(opts.File)
		if err != nil {
			return nil, nil, err
		}
		writer = file
		closer = file
	}

	handlerLevel := slog.Leveler(level)
	if opts.Leveler != nil {
		handlerLevel = opts.Leveler
	}
	handlerOpts := &slog.HandlerOptions{
		Level:     handlerLevel,
		AddSource: opts.AddSource,
	}
	var handler slog.Handler
	switch format {
	case "json":
		handler = slog.NewJSONHandler(writer, handlerOpts)
	default:
		handler = slog.NewTextHandler(writer, handlerOpts)
	}

	return slog.New(NewRedactingHandler(handler)), closer, nil
}

func parseLevel(value string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("unsupported log level %q: use debug, info, warn or error", value)
	}
}

func openLogFile(path string) (*os.File, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create log directory %s: %w", dir, err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open log file %s: %w", path, err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("set log file permissions %s: %w", path, err)
	}
	return file, nil
}
