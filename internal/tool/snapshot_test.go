package tool

import (
	"sync"
	"testing"
)

func TestToolSnapshotStorePublishAndHistory(t *testing.T) {
	store := NewSnapshotStore(2)
	set := &Set{}
	first, err := store.Publish("/a", set, []ToolSource{{Kind: "builtin", Count: 1}}, nil)
	if err != nil || first.Version != 1 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	second, _ := store.Publish("/a", set, nil, nil)
	if second.Version != 2 || store.Current("/a") != second {
		t.Fatalf("current=%+v second=%+v", store.Current("/a"), second)
	}
	third, _ := store.Publish("/a", set, nil, nil)
	if third.Version != 3 {
		t.Fatalf("version=%d", third.Version)
	}
	history := store.History("/a")
	if len(history) != 2 || history[0].Version != 2 || history[1].Version != 3 {
		t.Fatalf("history=%+v", history)
	}
	other, _ := store.Publish("/b", set, nil, nil)
	if other.Version != 4 || store.Current("/a") != third || store.Current("/b") != other {
		t.Fatalf("workspace isolation failed")
	}
}

func TestToolSnapshotStoreConcurrentPublish(t *testing.T) {
	store := NewSnapshotStore(4)
	set := &Set{}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = store.Publish("/a", set, nil, nil) }()
	}
	wg.Wait()
	if store.Current("/a") == nil || store.Current("/a").Version != 20 {
		t.Fatalf("version=%v", store.Current("/a"))
	}
}

func TestToolSnapshotStoreRejectsNil(t *testing.T) {
	store := NewSnapshotStore(1)
	if _, err := store.Publish("/a", nil, nil, nil); err == nil {
		t.Fatal("nil set accepted")
	}
	var nilStore *SnapshotStore
	if _, err := nilStore.Publish("/a", &Set{}, nil, nil); err == nil {
		t.Fatal("nil store accepted")
	}
}
