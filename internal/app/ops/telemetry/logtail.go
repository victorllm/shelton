package telemetry

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"

	"shelton/internal/observability"
)

// readLogTail returns at most limit redacted lines from the end of path. It
// reads a bounded tail window so a large log cannot block a command.
func ReadLogTail(path string, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 40
	}
	if limit > 200 {
		limit = 200
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	const tailBytes = int64(256 << 10)
	start := info.Size() - tailBytes
	if start < 0 {
		start = 0
	}
	if _, err := file.Seek(start, 0); err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 64*1024)
	lines := make([]string, 0, limit)
	for scanner.Scan() {
		lines = append(lines, observability.RedactString(scanner.Text()))
		if len(lines) > limit {
			lines = lines[1:]
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return lines, nil
}

func RuntimeLogPath(home, configured string) string {
	configured = strings.TrimSpace(configured)
	if configured != "" {
		return configured
	}
	return filepath.Join(home, "logs", "shelton.log")
}
