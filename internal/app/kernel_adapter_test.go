package app

import (
	"testing"

	"shelton/internal/app/kernel"
)

func TestKernelRuntimeAdapterCompiles(t *testing.T) {
	if kernel.SessionDeleteCloseTimeout <= 0 {
		t.Fatal("delete timeout must be positive")
	}
}
