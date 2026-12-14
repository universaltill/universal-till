package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ADR-0259: an additional till asks the main till for its order number.
func TestRemoteOrderNoAsk_MainIssuesRetryIsStableOfflineIsLetter(t *testing.T) {
	ctx := context.Background()
	mux, mdp := newSyncSalesTestDeps(t)
	registerSyncOrderNo(mux, mdp)
	tills := data.NewTillsRepo(mdp.Db)
	id, err := tills.InsertTill(ctx, "Replica 1", hashBearer("token-abc"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	rdp := newRecordsReplicaDeps(t)
	recordsPointAt(t, rdp, srv.URL)
	client := &http.Client{Timeout: 2 * time.Second}

	// Not every till reports the capability yet: the replica keeps its block.
	if mode, no := remoteOrderNoAsk(ctx, rdp, client, "sale-1", ""); mode != data.OrderNoLegacy || no != "" {
		t.Fatalf("before the capability: mode %v no %q, want legacy", mode, no)
	}
	if err := tills.RecordTillCapabilities(ctx, id, []string{data.OrderNoLocationCap}, time.Now()); err != nil {
		t.Fatal(err)
	}
	mode, no := remoteOrderNoAsk(ctx, rdp, client, "sale-1", "")
	if mode != data.OrderNoRemote || no != "1" {
		t.Fatalf("mode %v no %q, want remote 1", mode, no)
	}
	if _, again := remoteOrderNoAsk(ctx, rdp, client, "sale-1", ""); again != "1" {
		t.Fatalf("a retry of the same sale gave %q, want 1", again)
	}
	if _, next := remoteOrderNoAsk(ctx, rdp, client, "sale-2", ""); next != "2" {
		t.Fatalf("next sale gave %q, want 2", next)
	}
	// Main gone: the till continues with its letter, never waits.
	srv.Close()
	start := time.Now()
	if mode, _ := remoteOrderNoAsk(ctx, rdp, client, "sale-3", ""); mode != data.OrderNoOffline {
		t.Fatalf("offline mode = %v, want letter numbers", mode)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("the offline answer must not wait for the full client timeout")
	}
}
