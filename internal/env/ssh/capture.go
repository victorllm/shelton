package ssh

import (
	"strings"
	"sync"
)

const truncationMarker = "\n...[truncated]...\n"

// capture keeps the head and tail of one output stream within a fixed budget.
// A large write never grows the buffer beyond limit plus the marker.
type capture struct {
	mu        sync.Mutex
	head      []byte
	tail      []byte
	headLimit int
	tailLimit int
	limit     int
	total     int64
}

func newCapture(limit int) *capture {
	if limit < 2 {
		limit = 2
	}
	headLimit := limit / 2
	return &capture{
		headLimit: headLimit,
		tailLimit: limit - headLimit,
		limit:     limit,
	}
}

func (c *capture) Write(data []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	written := len(data)
	c.total += int64(written)
	if len(c.head) < c.headLimit {
		take := c.headLimit - len(c.head)
		if take > len(data) {
			take = len(data)
		}
		c.head = append(c.head, data[:take]...)
		data = data[take:]
	}
	if len(data) == 0 {
		return written, nil
	}
	if len(data) >= c.tailLimit {
		c.tail = append(c.tail[:0], data[len(data)-c.tailLimit:]...)
		return written, nil
	}
	c.tail = append(c.tail, data...)
	if len(c.tail) > c.tailLimit {
		c.tail = append(c.tail[:0], c.tail[len(c.tail)-c.tailLimit:]...)
	}
	return written, nil
}

// Snapshot returns the captured text and whether any middle bytes were
// dropped.
func (c *capture) Snapshot() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var builder strings.Builder
	builder.Grow(len(c.head) + len(c.tail) + len(truncationMarker))
	builder.Write(c.head)
	dropped := c.total > int64(c.limit)
	if dropped {
		builder.WriteString(truncationMarker)
	}
	builder.Write(c.tail)
	return builder.String(), dropped
}

// SnapshotText returns only the captured text.
func (c *capture) SnapshotText() string {
	value, _ := c.Snapshot()
	return value
}
