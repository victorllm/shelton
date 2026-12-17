package kernel

import "testing"

func TestQueueStorePortShape(t *testing.T) {
	var store QueueStore
	if store != nil {
		t.Fatal("zero queue store must be nil")
	}
}
