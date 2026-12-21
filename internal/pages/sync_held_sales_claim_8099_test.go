package pages

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8099: POST /api/sync/held-sales/claim with an optional expectation.

func claim8099Setup(t *testing.T) (*http.ServeMux, *data.HeldSalesRepo, data.HeldSale) {
	t.Helper()
	mux, dp := newSyncHeldSalesTestDeps(t)
	seedSyncOrdersTill(t, dp, "Till 2", "bearer-t2")
	repo := data.NewHeldSalesRepo(dp.Db)
	if err := repo.Upsert(t.Context(), data.HeldSale{ID: "h1", Label: "Table 4", Payload: `{"lines":[]}`, TotalMinor: 700, LineCount: 2}); err != nil {
		t.Fatal(err)
	}
	h, ok, err := repo.Get(t.Context(), "h1")
	if err != nil || !ok {
		t.Fatalf("get: %v %v", ok, err)
	}
	return mux, repo, h
}

func TestSyncHeldSalesClaim8099_NoExpectationBodyHasNoChangedKey(t *testing.T) {
	mux, _, _ := claim8099Setup(t)
	for _, id := range []string{"h1", "h1", "never"} { // claimed, known=false (own tombstone), not known
		rec := postSyncHeldSaleJSON(mux, "claim", `{"id":"`+id+`"}`, "bearer-t2")
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "changed") {
			t.Fatalf("%s: unconditional answer must not carry changed: %d %s", id, rec.Code, rec.Body.String())
		}
	}
}

func TestSyncHeldSalesClaim8099_StaleExpectationAnswersChanged(t *testing.T) {
	mux, repo, h := claim8099Setup(t)
	body, _ := json.Marshal(map[string]string{"id": "h1", "expected_updated_at": "2000-01-01 00:00:00",
		"expected_payload_sha256": data.HeldPayloadSHA256(h.Payload)})
	rec := postSyncHeldSaleJSON(mux, "claim", string(body), "bearer-t2")
	got := decodeSyncHeldSaleClaim(t, rec)
	if got.Claimed || got.Known || !got.Changed || got.Row != nil {
		t.Fatalf("want changed only, got %+v", got)
	}
	if _, ok, _ := repo.Get(t.Context(), "h1"); !ok {
		t.Fatal("row must stay on the primary")
	}
	if has, _ := repo.HasTombstone(t.Context(), "h1"); has {
		t.Fatal("no tombstone on a changed answer")
	}
}

func TestSyncHeldSalesClaim8099_MatchingExpectationClaims(t *testing.T) {
	mux, repo, h := claim8099Setup(t)
	body, _ := json.Marshal(map[string]string{"id": "h1", "expected_updated_at": h.UpdatedAt,
		"expected_payload_sha256": data.HeldPayloadSHA256(h.Payload)})
	got := decodeSyncHeldSaleClaim(t, postSyncHeldSaleJSON(mux, "claim", string(body), "bearer-t2"))
	if !got.Claimed || got.Changed || got.Row == nil || got.Row.ID != "h1" {
		t.Fatalf("got %+v", got)
	}
	if _, ok, _ := repo.Get(t.Context(), "h1"); ok {
		t.Fatal("claimed row must be gone")
	}
}

func TestSyncHeldSalesClaim8099_InvalidExpectationIs400(t *testing.T) {
	mux, repo, h := claim8099Setup(t)
	hash := data.HeldPayloadSHA256(h.Payload)
	for name, body := range map[string]string{
		"hash without updated_at": `{"id":"h1","expected_payload_sha256":"` + hash + `"}`,
		"malformed hash":          `{"id":"h1","expected_updated_at":"` + h.UpdatedAt + `","expected_payload_sha256":"xyz"}`,
		"uppercase hash":          `{"id":"h1","expected_updated_at":"` + h.UpdatedAt + `","expected_payload_sha256":"` + strings.ToUpper(hash) + `"}`,
	} {
		if rec := postSyncHeldSaleJSON(mux, "claim", body, "bearer-t2"); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400", name, rec.Code)
		}
	}
	if _, ok, _ := repo.Get(t.Context(), "h1"); !ok {
		t.Fatal("a refused claim must not touch the row")
	}
}
