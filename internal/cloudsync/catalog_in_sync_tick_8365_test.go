package cloudsync

import (
	"context"
	"net/http"
	"testing"
)

// Review round 3: the tick reads catalog_in_sync before its snapshot push and
// hands that to reportAfterDirectives; a push the cloud refuses in this tick
// therefore reports at once.
func TestTickSnapshotPushHandsOverWasInSync(t *testing.T) {
	f := newSnapshotGuardFixture(t)
	f.push(t)
	if _, err := f.db.Exec(`UPDATE items SET name = 'Cola' WHERE id = 'it-1'`); err != nil {
		t.Fatal(err)
	}
	f.status.Store(http.StatusRequestEntityTooLarge)
	was, err := pushMainSnapshot(context.Background(), testCfg(f.srv.URL), f.db, nil)
	if err != nil {
		t.Fatalf("a refused snapshot is not an error of the tick: %v", err)
	}
	if !was || catalogInSync() {
		t.Fatalf("wasInSync = %v, in sync now = %v; want true, false", was, catalogInSync())
	}
	if !reportAfterDirectives(false, true, was, catalogInSync(), false) {
		t.Fatal("the tick must report the change in the same tick")
	}
}
