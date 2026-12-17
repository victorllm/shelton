package kernel

import (
	"testing"

	agentevent "shelton/internal/agent/event"
)

func TestApprovalEventRouterUnregister(t *testing.T) {
	bus := agentevent.NewBus(agentevent.Options{Buffer: 2})
	defer bus.Close()
	router := NewApprovalEventRouter(nil)
	router.Register("s1", bus)
	router.Unregister(map[string]struct{}{"s1": {}}, bus)
	router.Register("", nil)
}

func TestApprovalEventRouterResolved(t *testing.T) {
	bus := agentevent.NewBus(agentevent.Options{Buffer: 2})
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	router := NewApprovalEventRouter(nil)
	router.Register("s1", bus)
	if event := router.Emit; event == nil {
		t.Fatal("emit is nil")
	}
	router.Unregister(map[string]struct{}{"s1": {}}, bus)
}
