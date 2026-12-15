package actiontrail

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestRingKeepsNewest50OldestFirst(t *testing.T) {
	r := &Ring{}
	for i := 1; i <= 120; i++ {
		r.Record(Entry{At: time.Unix(int64(i), 0).UTC(), Route: fmt.Sprintf("/r%d", i)})
	}
	got := r.Snapshot()
	if len(got) != Cap {
		t.Fatalf("len = %d, want %d", len(got), Cap)
	}
	if got[0].Route != "/r71" || got[Cap-1].Route != "/r120" {
		t.Fatalf("order wrong: first %s last %s", got[0].Route, got[Cap-1].Route)
	}
}

func TestRingPartialFill(t *testing.T) {
	r := &Ring{}
	r.Record(Entry{Route: "/a"})
	r.Record(Entry{Route: "/b"})
	got := r.Snapshot()
	if len(got) != 2 || got[0].Route != "/a" || got[1].Route != "/b" {
		t.Fatalf("got %+v", got)
	}
}

func TestRingConcurrentRecord(t *testing.T) {
	r := &Ring{}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				r.Record(Entry{Route: "/x"})
				_ = r.Snapshot()
			}
		}()
	}
	wg.Wait()
	if n := len(r.Snapshot()); n != Cap {
		t.Fatalf("len = %d", n)
	}
}

func TestSnapshotIsACopy(t *testing.T) {
	r := &Ring{}
	r.Record(Entry{Route: "/a"})
	s := r.Snapshot()
	s[0].Route = "/mutated"
	if r.Snapshot()[0].Route != "/a" {
		t.Fatal("snapshot aliases the ring")
	}
}
