package cloudsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/catalogpull"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7443 (ADR-0162 §6): which ticks adopt, hand over or stay quiet.

// adoptionCloud answers the adoption, complete and change-upload endpoints.
type adoptionCloud struct {
	mu                                      sync.Mutex
	adoptCalls, completeCalls, changesCalls int
	completeStatus                          int  // forced answer of complete (0 = 200)
	completeLostOnce                        bool // apply, then answer 500
	adoptStatus                             int  // forced answer of the adoption call (0 = normal)
	adoptCode                               string
	changesStatus                           int
	changesCode                             string
}

func (a *adoptionCloud) counts() (adopt, complete, changes int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.adoptCalls, a.completeCalls, a.changesCalls
}

func (a *adoptionCloud) adopt(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Rows []struct {
			Kind    string `json:"kind"`
			LocalID string `json:"local_id"`
		} `json:"rows"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	a.mu.Lock()
	a.adoptCalls++
	status, code := a.adoptStatus, a.adoptCode
	a.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": map[string]string{"code": code}})
		return
	}
	results := make([]map[string]any, len(req.Rows))
	for i, row := range req.Rows {
		// A cloud id per local id, valid UUID shape.
		results[i] = map[string]any{"kind": row.Kind, "local_id": row.LocalID, "status": "refused", "code": "invalid_request", "current": []any{}}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"results": results}, "error": nil})
}

func (a *adoptionCloud) complete(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.completeCalls++
	status, lost := a.completeStatus, a.completeLostOnce
	if lost {
		a.completeLostOnce = false
	}
	a.mu.Unlock()
	if lost {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"catalog_master": "cloud", "high_water": 1}, "error": nil})
}

func (a *adoptionCloud) changes(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.changesCalls++
	status, code := a.changesStatus, a.changesCode
	a.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": map[string]string{"code": code}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"results": []any{}}, "error": nil})
}

// catalogTill is a till against a fake cloud that carries the feed and the
// adoption endpoints.
type catalogTill struct {
	t     *testing.T
	d     *sql.DB
	cfg   func() error
	feed  *catalogFeed
	cloud *fakeCloud
	ad    *adoptionCloud
	set   *data.SettingsRepo
}

func newCatalogTill(t *testing.T, block string, primaryURL string) *catalogTill {
	t.Helper()
	d := openMigratedDB(t, "adopt.db")
	ct := &catalogTill{t: t, d: d.DB, feed: &catalogFeed{}, ad: &adoptionCloud{}, set: data.NewSettingsRepo(d.DB)}
	if primaryURL != "" {
		if err := ct.set.Set(context.Background(), "sync.primary_url", primaryURL); err != nil {
			t.Fatal(err)
		}
	}
	ct.cloud = &fakeCloud{entitlement: json.RawMessage(block)}
	mux := http.NewServeMux()
	mux.Handle("/v1/stores/catalog", ct.feed)
	mux.HandleFunc("/v1/stores/catalog/apply-failures", ct.feed.report)
	mux.HandleFunc("/v1/stores/catalog/changes", ct.ad.changes)
	mux.HandleFunc("/v1/stores/catalog/adoption", ct.ad.adopt)
	mux.HandleFunc("/v1/stores/catalog/adoption/complete", ct.ad.complete)
	mux.Handle("/", ct.cloud.handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ct.cfg = func() error { return Tick(context.Background(), testCfg(srv.URL), d.DB, Hooks{}) }
	return ct
}

func blockOf(master string) string {
	return `{"plan":"shop","subscription_status":"active","catalog_master":"` + master + `"}`
}

func (ct *catalogTill) tick() {
	ct.t.Helper()
	if err := ct.cfg(); err != nil {
		ct.t.Fatalf("Tick: %v", err)
	}
}

func (ct *catalogTill) setting(k string) string {
	ct.t.Helper()
	v, _, err := ct.set.Get(context.Background(), k)
	if err != nil {
		ct.t.Fatal(err)
	}
	return v
}

func (ct *catalogTill) block(master string) {
	ct.cloud.mu.Lock()
	ct.cloud.entitlement = json.RawMessage(blockOf(master))
	ct.cloud.mu.Unlock()
}

// T1: with the cloud's switches off (the block stays till, or cloud), nothing
// of the adoption or handover runs, and a till-master till makes no catalogue
// request at all.
func TestCatalogSync_InertWithCloudSwitchesOff(t *testing.T) {
	for _, master := range []string{"till", "cloud"} {
		t.Run(master, func(t *testing.T) {
			ct := newCatalogTill(t, blockOf(master), "")
			for i := 0; i < 3; i++ {
				ct.tick()
			}
			adopt, complete, _ := ct.ad.counts()
			if adopt != 0 || complete != 0 {
				t.Fatalf("%s: %d adoption and %d complete requests, want none", master, adopt, complete)
			}
			if master == "till" && ct.feed.count() != 0 {
				t.Fatalf("till-master made %d feed requests, want none", ct.feed.count())
			}
			if ct.setting(catalogpull.KeyHandoverAt) != "" {
				t.Fatal("a handover stamp appeared")
			}
		})
	}
}

// T22: a replica never adopts and never records a catalogue mode.
func TestAdopt_ReplicaNever(t *testing.T) {
	ct := newCatalogTill(t, blockOf("adopting"), "https://main-till.local:8443")
	ct.tick()
	adopt, complete, changes := ct.ad.counts()
	if adopt+complete+changes != 0 || ct.setting(catalogpull.KeyModeSeen) != "" {
		t.Fatalf("replica: %d/%d/%d requests, mode_seen %q; want none", adopt, complete, changes, ct.setting(catalogpull.KeyModeSeen))
	}
}

// An adopting store runs the upload; every row refused here, complete says
// 200, and the same tick pulls the feed from 0.
func TestAdopt_TickStartsUploadsCompletesAndPullsFromZero(t *testing.T) {
	ct := newCatalogTill(t, blockOf("adopting"), "")
	ct.tick()
	adopt, complete, _ := ct.ad.counts()
	if adopt == 0 || complete != 1 {
		t.Fatalf("%d adoption and %d complete requests, want some and 1", adopt, complete)
	}
	if ct.setting(catalogpull.KeyModeSeen) != "cloud" || ct.setting("entitlement.catalog_master") != "cloud" {
		t.Fatalf("mode_seen %q cached %q, want cloud cloud", ct.setting(catalogpull.KeyModeSeen), ct.setting("entitlement.catalog_master"))
	}
	if ct.feed.count() == 0 || ct.setting(catalogpull.KeyCursor) != "1" {
		t.Fatalf("feed calls %d cursor %q, want a pull from 0 ending at 1", ct.feed.count(), ct.setting(catalogpull.KeyCursor))
	}
	if ct.setting(catalogpull.KeyAdoptionRefused) == "" || ct.setting(catalogpull.KeyAdoptionRefused) == "0" {
		t.Fatalf("refused count %q, want the refused rows kept for the chip", ct.setting(catalogpull.KeyAdoptionRefused))
	}
}

// T13: complete took effect but its answer was lost; the next block says
// cloud, so the till finishes without a second complete.
func TestAdopt_CompleteAnswerLost(t *testing.T) {
	ct := newCatalogTill(t, blockOf("adopting"), "")
	ct.ad.completeLostOnce = true
	ct.tick()
	if _, c, _ := ct.ad.counts(); c != 1 || ct.setting(catalogpull.KeyModeSeen) != "adopting" {
		t.Fatalf("after the lost answer: %d complete calls, mode_seen %q; want 1 and adopting", c, ct.setting(catalogpull.KeyModeSeen))
	}
	ct.block("cloud")
	ct.tick()
	if _, c, _ := ct.ad.counts(); c != 1 {
		t.Fatalf("%d complete calls, want no second one", c)
	}
	if ct.setting(catalogpull.KeyModeSeen) != "cloud" || ct.setting(catalogpull.KeyCursor) != "1" {
		t.Fatalf("mode_seen %q cursor %q, want cloud and a pull from 0", ct.setting(catalogpull.KeyModeSeen), ct.setting(catalogpull.KeyCursor))
	}
	// A9: finished as a complete 200 would (FinishAdoption), not merely synced
	// as a cloud store: the run's state is cleared (Tester, mutation: skipping
	// FinishAdoption went unnoticed).
	if ct.setting(catalogpull.KeyAdoptionGen) != "" || ct.setting(catalogpull.KeyAdoptionScan) != "" {
		t.Fatalf("adoption_gen %q scan %q, want both cleared by FinishAdoption", ct.setting(catalogpull.KeyAdoptionGen), ct.setting(catalogpull.KeyAdoptionScan))
	}
}

// Handover through the block: cloud, then till; the feed's 409 finishes it,
// the outbox is dropped and the stamp is set.
func TestHandover_BlockTillAfterCloud(t *testing.T) {
	ct := newCatalogTill(t, blockOf("cloud"), "")
	ct.tick() // records mode_seen = cloud
	if ct.setting(catalogpull.KeyModeSeen) != "cloud" {
		t.Fatalf("mode_seen %q after a cloud tick", ct.setting(catalogpull.KeyModeSeen))
	}
	if _, err := ct.d.Exec(`INSERT INTO cloud_outbox (entity, local_id, created_at) VALUES ('item','x','2030-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	ct.feed.mu.Lock()
	ct.feed.status, ct.feed.code = http.StatusConflict, "catalog_master_till"
	ct.feed.mu.Unlock()
	ct.block("till")
	ct.tick()
	var marks int
	_ = ct.d.QueryRow(`SELECT COUNT(*) FROM cloud_outbox`).Scan(&marks)
	if marks != 0 || ct.setting(catalogpull.KeyModeSeen) != "till" || ct.setting(catalogpull.KeyHandoverAt) == "" {
		t.Fatalf("marks %d mode_seen %q handover_at %q, want 0 till set", marks, ct.setting(catalogpull.KeyModeSeen), ct.setting(catalogpull.KeyHandoverAt))
	}
	// And then it is quiet again: a till-master till sends nothing.
	before := ct.feed.count()
	ct.tick()
	if ct.feed.count() != before {
		t.Fatal("a handed-over till still asks the feed")
	}
}

// The upload answers 409 catalog_master_till while the cache still says
// cloud: the handover runs in the same tick.
func TestHandover_UploadAnswers409(t *testing.T) {
	ct := newCatalogTill(t, blockOf("cloud"), "")
	ct.tick()
	if _, err := ct.d.Exec(`INSERT INTO items (id, sku, name, base_price) VALUES ('i1','S1','A',1)`); err != nil {
		t.Fatal(err)
	}
	ct.ad.mu.Lock()
	ct.ad.changesStatus, ct.ad.changesCode = http.StatusConflict, "catalog_master_till"
	ct.ad.mu.Unlock()
	ct.feed.mu.Lock()
	ct.feed.status, ct.feed.code = http.StatusConflict, "catalog_master_till"
	ct.feed.mu.Unlock()
	ct.tick()
	var marks int
	_ = ct.d.QueryRow(`SELECT COUNT(*) FROM cloud_outbox`).Scan(&marks)
	if marks != 0 || ct.setting(catalogpull.KeyModeSeen) != "till" {
		t.Fatalf("marks %d mode_seen %q, want 0 and till", marks, ct.setting(catalogpull.KeyModeSeen))
	}
}

// Contract 1.4.0 A8: a 409 catalog_master_till from the adoption call is the
// handover rule: the feed's final pull runs until the feed answers 409
// catalog_master_till and the outbox is then dropped, all in the same tick; no
// notice.
func TestAdopt_MasterTill409RunsFinalPull(t *testing.T) {
	ct := newCatalogTill(t, blockOf("adopting"), "")
	ct.ad.adoptStatus, ct.ad.adoptCode = http.StatusConflict, "catalog_master_till"
	ct.feed.mu.Lock()
	ct.feed.status, ct.feed.code = http.StatusConflict, "catalog_master_till"
	ct.feed.mu.Unlock()
	ct.tick()
	if ct.feed.count() == 0 {
		t.Fatal("A8: the feed's final pull did not run")
	}
	var marks int
	_ = ct.d.QueryRow(`SELECT COUNT(*) FROM cloud_outbox`).Scan(&marks)
	if marks != 0 || ct.setting(catalogpull.KeyModeSeen) != "till" || ct.setting(catalogpull.KeyHandoverAt) != "" {
		t.Fatalf("marks %d mode_seen %q handover_at %q, want 0 till and no notice", marks, ct.setting(catalogpull.KeyModeSeen), ct.setting(catalogpull.KeyHandoverAt))
	}
}

// A8: a block that says till while the till is adopting runs the same final
// pull (a lost complete answer then a handover would leave my. edits there).
func TestAdopt_BlockTillWhileAdoptingRunsFinalPull(t *testing.T) {
	ct := newCatalogTill(t, blockOf("adopting"), "")
	ct.ad.completeLostOnce = true
	ct.tick() // adopts, complete answer lost: mode_seen stays adopting
	if ct.setting(catalogpull.KeyModeSeen) != "adopting" {
		t.Fatalf("mode_seen %q, want adopting", ct.setting(catalogpull.KeyModeSeen))
	}
	before := ct.feed.count()
	ct.feed.mu.Lock()
	ct.feed.status, ct.feed.code = http.StatusConflict, "catalog_master_till"
	ct.feed.mu.Unlock()
	ct.block("till")
	ct.tick()
	if ct.feed.count() <= before || ct.setting(catalogpull.KeyModeSeen) != "till" || ct.setting(catalogpull.KeyHandoverAt) != "" {
		t.Fatalf("feed calls %d->%d mode_seen %q handover_at %q, want a final pull, till, no notice", before, ct.feed.count(), ct.setting(catalogpull.KeyModeSeen), ct.setting(catalogpull.KeyHandoverAt))
	}
}
