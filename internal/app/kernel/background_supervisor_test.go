package kernel

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBackgroundSupervisorTracksErrorsAndWaits(t *testing.T) {
	s := NewBackgroundSupervisor()
	s.Go(context.Background(), "one", func(context.Context) error {
		time.Sleep(5 * time.Millisecond)
		return errors.New("boom")
	})
	if err := s.Wait(context.Background()); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if got := s.ErrorSummary(); got == "" {
		t.Fatal("background worker error was not recorded")
	}
}
