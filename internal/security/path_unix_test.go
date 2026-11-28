//go:build unix

package security

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"
)

func TestResolveRejectsFIFO(t *testing.T) {
	root := t.TempDir()
	pipe := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("mkfifo is unavailable: %v", err)
	}
	guard := newGuardAt(t, root, []string{})
	for _, mode := range []PathMode{ReadPath, WritePath} {
		if _, err := guard.Resolve("pipe", mode); !errors.Is(err, ErrNotRegular) {
			t.Fatalf("Resolve(pipe, %d) error = %v, want ErrNotRegular", mode, err)
		}
	}
}
