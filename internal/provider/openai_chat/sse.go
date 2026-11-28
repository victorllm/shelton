package openaichat

import (
	"bufio"
	"io"
	"strings"
)

const (
	sseInitialBuffer = 64 << 10
	sseMaxLineBytes  = 16 << 20
)

// sseEvent is one dispatched server-sent event. Data is the value of all
// `data:` fields joined with newlines, as required by the SSE format.
type sseEvent struct {
	Event string
	Data  string
}

// sseScanner implements the line-oriented subset of the SSE format used by
// OpenAI-compatible providers. It tolerates comments, blank lines, unknown
// fields and multi-line data. The caller is responsible for interpreting
// event names and the `[DONE]` sentinel.
type sseScanner struct {
	scanner *bufio.Scanner
}

func newSSEScanner(reader io.Reader) *sseScanner {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, sseInitialBuffer), sseMaxLineBytes)
	return &sseScanner{scanner: scanner}
}

// Next returns the next dispatched event. It returns ok=false at end of input.
// A final event without a trailing blank line is still dispatched.
func (s *sseScanner) Next() (sseEvent, bool, error) {
	var (
		eventName string
		data      []string
	)
	for s.scanner.Scan() {
		line := s.scanner.Text()
		if line == "" {
			if len(data) == 0 && eventName == "" {
				continue
			}
			return sseEvent{Event: eventName, Data: strings.Join(data, "\n")}, true, nil
		}
		if strings.HasPrefix(line, ":") {
			continue
		}

		field, value, hasValue := strings.Cut(line, ":")
		if hasValue && strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		switch field {
		case "event":
			eventName = value
		case "data":
			data = append(data, value)
		case "id", "retry":
			// Fields defined by SSE but not needed for Chat Completions.
		default:
			// Forward-compatible: ignore unknown fields.
		}
	}
	if err := s.scanner.Err(); err != nil {
		return sseEvent{}, false, err
	}
	if len(data) > 0 || eventName != "" {
		return sseEvent{Event: eventName, Data: strings.Join(data, "\n")}, true, nil
	}
	return sseEvent{}, false, nil
}
