package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	appdb "github.com/universaltill/universal-till/internal/db"
)

// ut-docs#7596 review F1: a re-join that fails AFTER the replay keeps this
// till's old database and old main till, so the replay must not mark the
// sales it sent as pushed: the old main till never got them.
func TestRejoinFailedAfterReplayKeepsSalesQueued_7596(t *testing.T) {
	s := newRejoinShop(t)
	ctx := context.Background()
	seedLocalSale(t, s.till, "fj-1", "T2-000000011", "2026-10-26T09:00:00Z")
	seedLocalSale(t, s.till, "fj-2", "T2-000000012", "2026-10-26T09:05:00Z")
	// The new main till accepts enrolment and the replay, then fails the snapshot.
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/sync/snapshot" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		s.mainMux.ServeHTTP(w, r)
	}))
	t.Cleanup(failing.Close)

	before := countUnsentSales(ctx, s.till)
	if before != 2 {
		t.Fatalf("unsent before = %d, want 2", before)
	}
	rec := postSyncJoin(t, s.tillMux, "/api/sync/join", url.Values{
		"code": {issueEnrolCode(t, s.mainMux, failing.URL)}, "name": {"Till 2"}, "replace_local_data": {"1"},
	})
	if rec.Code == http.StatusOK {
		t.Fatalf("join succeeded despite a failing snapshot: %s", rec.Body.String())
	}
	if !r2(s, "fj-1") || !r2(s, "fj-2") {
		t.Fatal("the replay did not reach the new main till (test premise)")
	}
	if appdb.PendingRestore(s.tillPath) {
		t.Fatal("a failed join staged the wipe")
	}
	if after := countUnsentSales(ctx, s.till); after != before {
		t.Fatalf("unsent %d -> %d: a failed join marked sales pushed to a main till this till is not joined to", before, after)
	}
	if got, _, _ := s.till.Settings.Get(ctx, "sync.primary_url"); got != "http://127.0.0.1:1" {
		t.Fatalf("sync.primary_url changed to %q", got)
	}
}

func r2(s *rejoinShop, id string) bool {
	var n int
	_ = s.main.Db.QueryRow(`SELECT COUNT(*) FROM sales WHERE id = ?`, id).Scan(&n)
	return n == 1
}
