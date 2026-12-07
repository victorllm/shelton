package provider

import (
	"errors"
	"io"
	"sync"
	"time"
)

// DefaultStreamIdleTimeout bounds how long an SSE stream may go without data
// before it is treated as stalled. It matches the default total request
// timeout; raising the total timeout also requires a sensible idle timeout.
const DefaultStreamIdleTimeout = 120 * time.Second

// ErrStreamIdle reports that an SSE stream produced no data within the
// configured idle timeout.
var ErrStreamIdle = errors.New("provider stream idle timeout")

// NewIdleReader wraps body so that a Read lasting longer than timeout closes
// the underlying body and returns ErrStreamIdle. A non-positive timeout returns
// body unchanged. The returned reader must be closed by the caller.
func NewIdleReader(body io.ReadCloser, timeout time.Duration) io.ReadCloser {
	if body == nil || timeout <= 0 {
		return body
	}
	reader := &idleReader{body: body, timeout: timeout}
	reader.timer = time.AfterFunc(timeout, reader.expire)
	return reader
}

type idleReader struct {
	body    io.ReadCloser
	timeout time.Duration
	timer   *time.Timer

	mu       sync.Mutex
	timedOut bool
	closed   bool
}

func (r *idleReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return n, err
	}
	if r.timedOut {
		r.mu.Unlock()
		return n, ErrStreamIdle
	}
	if n > 0 {
		r.timer.Reset(r.timeout)
	}
	r.mu.Unlock()
	return n, err
}

func (r *idleReader) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	if r.timer != nil {
		r.timer.Stop()
	}
	r.mu.Unlock()
	return r.body.Close()
}

func (r *idleReader) expire() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.timedOut = true
	r.mu.Unlock()
	_ = r.body.Close()
}
