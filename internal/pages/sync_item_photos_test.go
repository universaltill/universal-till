package pages

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/paths"
)

// Owner 2026-12-13: a photo taken on an additional till is stored on the main
// till, and waits in the outbox while the main is away.
func TestSyncPushItemPhotos_DeliversToTheMainAndWaitsOffline(t *testing.T) {
	useTempDataDir(t) // paths.Data is set by paths.Init, not by the environment: without this the photo lands in the working tree
	mux, mdp := newSyncSalesTestDeps(t)
	registerSyncItemPhotos(mux, mdp)
	if _, err := data.NewTillsRepo(mdp.Db).InsertTill(context.Background(), "Replica 1", hashBearer("token-abc")); err != nil {
		t.Fatal(err)
	}
	rdp := newRecordsReplicaDeps(t)
	for _, h := range []interface {
		Exec(string, ...any) (sql.Result, error)
	}{mdp.Db, rdp.Db} {
		if _, err := h.Exec(`INSERT OR IGNORE INTO items (id, name, base_price) VALUES ('itm1', 'Flat White', 320)`); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(mux)
	recordsPointAt(t, rdp, srv.URL)
	repo := data.NewItemPhotoOutboxRepo(rdp.Db)
	if err := repo.Put(context.Background(), "itm1", testPNGBytes(t), time.Now()); err != nil {
		t.Fatal(err)
	}

	// Main away: the photo stays queued.
	srv.Close()
	syncPushTick(context.Background(), rdp, &http.Client{Timeout: 2 * time.Second})
	if q, _ := repo.List(context.Background(), 5); len(q) != 1 {
		t.Fatalf("offline: queued = %d, want the photo to wait", len(q))
	}

	// Main back: delivered, stored on the main, queue empty.
	srv2 := httptest.NewServer(mux)
	t.Cleanup(srv2.Close)
	recordsPointAt(t, rdp, srv2.URL)
	syncPushTick(context.Background(), rdp, &http.Client{Timeout: 5 * time.Second})
	if q, _ := repo.List(context.Background(), 5); len(q) != 0 {
		t.Fatalf("after delivery: queued = %d, want 0", len(q))
	}
	var path string
	if err := mdp.Db.QueryRow(`SELECT path FROM item_images WHERE item_id='itm1' AND role='thumbnail'`).Scan(&path); err != nil || path != "/public/assets/items/itm1/thumb.png" {
		t.Fatalf("main till has no thumbnail row for the photo: path=%q err=%v", path, err)
	}
	if _, err := os.Stat(paths.Data("public", "assets", "items", "itm1", "thumb.png")); err != nil {
		t.Fatalf("main till has no photo file: %v", err)
	}
}
