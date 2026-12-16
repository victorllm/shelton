package app

import (
	"context"
	"fmt"
	"sync"
)

// backgroundSupervisor tracks detached background workers and their failures.
// Workers receive a shutdown context and are waited for during Runtime.Close.
type backgroundSupervisor struct {
	mu   sync.Mutex
	errs map[string]error
	wg   sync.WaitGroup
}

func newBackgroundSupervisor() *backgroundSupervisor {
	return &backgroundSupervisor{errs: make(map[string]error)}
}

func (s *backgroundSupervisor) Go(ctx context.Context, name string, fn func(context.Context) error) {
	if s == nil || fn == nil {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if err := fn(ctx); err != nil {
			s.mu.Lock()
			s.errs[name] = err
			s.mu.Unlock()
		}
	}()
}

func (s *backgroundSupervisor) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("background workers did not stop: %w", ctx.Err())
	}
}

func (s *backgroundSupervisor) ErrorSummary() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.errs) == 0 {
		return ""
	}
	return fmt.Sprintf("%d background worker(s) reported errors", len(s.errs))
}
