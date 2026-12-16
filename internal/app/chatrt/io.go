package chatrt

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"shelton/internal/model"
)

const maxLineBytes = 1 << 20

type LineResult struct {
	Line string
	Err  error
}

// ReadLines scans input on a goroutine so a canceled context can end the REPL
// while the process is blocked on a terminal read.
func ReadLines(ctx context.Context, in io.Reader) <-chan LineResult {
	lines := make(chan LineResult)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 64*1024), maxLineBytes)
		for scanner.Scan() {
			select {
			case lines <- LineResult{Line: scanner.Text()}:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case lines <- LineResult{Err: model.WrapErrorf(model.CodeInvalidInput, "app.chat.input", err, "read input")}:
			case <-ctx.Done():
			}
		}
	}()
	return lines
}

type readResult struct {
	data []byte
	err  error
}

func ReadLimitedContext(ctx context.Context, r io.Reader, limit int64) ([]byte, error) {
	result := make(chan readResult, 1)
	go func() {
		data, err := ReadLimited(r, limit)
		result <- readResult{data: data, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, CanceledChatError(ctx, nil)
	case res := <-result:
		return res.data, res.err
	}
}

func ReadLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.chat.input", err)
	}
	if int64(len(data)) > limit {
		return nil, model.NewError(model.CodeInvalidInput, "app.chat.input",
			fmt.Sprintf("input exceeds %d bytes", limit))
	}
	return data, nil
}

func CanceledChatError(ctx context.Context, err error) error {
	if model.IsCode(err, model.CodeCanceled) {
		return err
	}
	if ctx.Err() != nil {
		return model.WrapError(model.CodeCanceled, "app.chat", ctx.Err())
	}
	if err != nil {
		return err
	}
	return model.NewError(model.CodeCanceled, "app.chat", "canceled")
}

func WriteBanner(w io.Writer, version, profile, home, modelSpec, sessionID string, resumed bool) {
	label := "Shelton"
	if version = strings.TrimSpace(version); version != "" {
		label += " " + version
	}
	fmt.Fprintf(w, "%s (standalone)\n", label)
	fmt.Fprintf(w, "profile: %s\n", profile)
	fmt.Fprintf(w, "home:    %s\n", home)
	fmt.Fprintf(w, "model:   %s\n", modelSpec)
	if resumed {
		fmt.Fprintf(w, "session: %s (resumed)\n", sessionID)
	} else {
		fmt.Fprintf(w, "session: %s\n", sessionID)
	}
	fmt.Fprintln(w, "Type /help for commands, /exit to quit.")
}

func WriteAssistant(w io.Writer, message model.Message) {
	text := strings.TrimRight(message.Text(), "\n")
	if strings.TrimSpace(text) == "" {
		fmt.Fprintln(w, "(empty response)")
		return
	}
	fmt.Fprintln(w, text)
}

func WriteUsage(w io.Writer, usage model.Usage) {
	fmt.Fprintf(w, "usage: input=%d output=%d cache_read=%d cache_write=%d reasoning=%d\n",
		usage.InputTokens, usage.OutputTokens, usage.CacheReadTokens,
		usage.CacheWriteTokens, usage.ReasoningTokens)
}

func IsTerminalInput(r io.Reader) bool {
	file, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
