package acp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

const (
	jsonrpcVersion = "2.0"

	// maxFrameBytes bounds one line-delimited JSON-RPC frame. ACP clients send
	// one JSON object per line; a line over this limit is rejected without
	// buffering the rest of the stream in memory.
	maxFrameBytes = 1 << 20

	codeInvalidRequest    = -32600
	codeMethodNotFound    = -32601
	codeInvalidParams     = -32602
	codeInternal          = -32603
	codeBusy              = -32000
	codeUnsupported       = -32001
	codeServerUnavailable = -32002
)

var errFrameTooLarge = errors.New("acp: frame exceeds 1 MiB")

// rpcIncoming is the common shape of a client request, notification or
// response. Exactly one of Method (request/notification) or Result/Error
// (response) is expected.
type rpcIncoming struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      rpcRequestID    `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcRequestID struct {
	// raw preserves the client's exact JSON-RPC id so responses echo it
	// byte-for-byte (numbers, strings and null are all legal).
	raw json.RawMessage
}

// UnmarshalJSON keeps the id bytes verbatim. encoding/json would otherwise
// treat the underlying []byte as base64.
func (id *rpcRequestID) UnmarshalJSON(data []byte) error {
	id.raw = append(json.RawMessage(nil), data...)
	return nil
}

func (id rpcRequestID) present() bool {
	return len(id.raw) > 0 && string(id.raw) != "null"
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcOutgoing struct {
	JSONRPC string `json:"jsonrpc"`
	// ID is omitted for notifications. Responses always set it, including the
	// literal null used when a malformed request had no usable id.
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params any             `json:"params,omitempty"`
	Result any             `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

// frameWriter serializes protocol frames. stdout has exactly one writer so
// concurrent handlers can never interleave partial JSON lines.
type frameWriter struct {
	mu  sync.Mutex
	out io.Writer
}

func newFrameWriter(out io.Writer) *frameWriter {
	return &frameWriter{out: out}
}

func (w *frameWriter) write(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("acp: encode frame: %w", err)
	}
	data = append(data, '\n')
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.out.Write(data); err != nil {
		return fmt.Errorf("acp: write frame: %w", err)
	}
	return nil
}

// readFrame reads one newline-delimited frame. A final line without a newline
// is accepted so a client closing stdin immediately after its last request
// still gets a response. Oversized lines are drained to the next newline and
// rejected without retaining their contents.
func readFrame(reader *bufio.Reader) ([]byte, error) {
	var frame []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		if len(frame)+len(chunk) > maxFrameBytes+1 {
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = reader.ReadSlice('\n')
			}
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, err
			}
			return nil, errFrameTooLarge
		}
		frame = append(frame, chunk...)
		switch {
		case err == nil:
			return frame, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if len(frame) == 0 {
				return nil, io.EOF
			}
			return frame, nil
		default:
			return nil, err
		}
	}
}

func errorData(code int, sessionKey string) map[string]any {
	data := map[string]any{"code": code}
	if sessionKey != "" {
		data["session_key"] = sessionKey
	}
	return data
}
