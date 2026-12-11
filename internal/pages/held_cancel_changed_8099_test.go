package pages

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#8099: an elevated held-order cancel claims the order only if it is
// still the one the PIN approved. Nothing is cancelled when it changed.

const hold8099ID = "hold-8099"
const hold8099Bearer = "b-8099"

// primary8099 is a real primary whose claim endpoint can run an edit before
// serving (the edit lands between the retry's bound read and the claim),
// replace the answer, and records every claim request body.
type primary8099 struct {
	url    string
	repo   *data.HeldSalesRepo
	db     *common.Deps
	mu     sync.Mutex
	bodies []string

	beforeClaim   func()
	overrideClaim func(w http.ResponseWriter, r *http.Request)
}

func (p *primary8099) claimBodies() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.bodies...)
}

func newPrimary8099(t *testing.T) *primary8099 {
	t.Helper()
	dbase := openPagesTestDB(t)
	t.Cleanup(func() { dbase.Close() })
	dp := &common.Deps{Db: dbase}
	mux := http.NewServeMux()
	registerSyncTables(mux, dp)
	registerSyncTablesClaim(mux, dp)
	registerSyncHeldSales(mux, dp)
	seedSyncOrdersTill(t, dp, "Replica", hold8099Bearer)
	p := &primary8099{repo: data.NewHeldSalesRepo(dbase), db: dp}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/sync/held-sales/claim" {
			b, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(strings.NewReader(string(b)))
			p.mu.Lock()
			p.bodies = append(p.bodies, string(b))
			before, override := p.beforeClaim, p.overrideClaim
			p.mu.Unlock()
			if before != nil {
				before()
			}
			if override != nil {
				override(w, r)
				return
			}
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	p.url = srv.URL
	return p
}

func heldTime8099(offset time.Duration) string {
	return time.Now().UTC().Add(offset).Format("2006-01-02 15:04:05")
}

func (p *primary8099) seed(t *testing.T, payload string, updatedAt string) {
	t.Helper()
	if _, err := p.repo.UpsertIfNewer(context.Background(), data.HeldSale{
		ID: hold8099ID, Label: "Sarah", TotalMinor: 480, LineCount: 1, Payload: payload,
		CreatedAt: heldTime8099(-time.Hour), UpdatedAt: updatedAt,
	}); err != nil {
		t.Fatal(err)
	}
}

// edit re-parks the order on the primary with other lines and a later stamp.
func (p *primary8099) edit(t *testing.T) func() {
	return func() {
		p.seed(t, `{"lines":["edited"]}`, heldTime8099(time.Hour))
	}
}

func replica8099(t *testing.T, p *primary8099) gateEnv {
	t.Helper()
	e := bindEnv(t)
	setReplicaSettings(t, e.dp.Settings, p.url, hold8099Bearer)
	return e
}

func (e gateEnv) noCancelSideEffects(t *testing.T) {
	t.Helper()
	if n := len(cancelAuditRows(t, e.dp)); n != 0 {
		t.Fatalf("nothing was cancelled, so no audit row: got %d", n)
	}
}

func TestHeldCancel8099_Replica_EditedBeforeClaim_PageRefused(t *testing.T) {
	p := newPrimary8099(t)
	p.seed(t, `{"lines":[]}`, heldTime8099(-time.Minute))
	e := replica8099(t, p)
	form := heldCancelForm(hold8099ID)
	form.Set("view", "page")
	retry := promptRetry(t, e, "/api/pos/held/cancel", form, e.cashier)
	p.beforeClaim = p.edit(t)
	rec := e.post("/api/pos/held/cancel", retry)
	if got := rec.Header().Get("HX-Redirect"); got != "/open-orders?tab=hold&err=open_orders.cancel.error.changed" {
		t.Fatalf("HX-Redirect = %q; body %s", got, rec.Body.String())
	}
	cur, ok, _ := p.repo.Get(context.Background(), hold8099ID)
	if !ok || cur.Payload != `{"lines":["edited"]}` {
		t.Fatalf("the edited order must stay on the primary: ok=%v %+v", ok, cur)
	}
	if !heldSaleExists(t, e.dp, hold8099ID) {
		t.Fatal("the replica's local copy must stay")
	}
	e.noCancelSideEffects(t)
}

func TestHeldCancel8099_Replica_EditedBeforeClaim_PopupRefused(t *testing.T) {
	p := newPrimary8099(t)
	p.seed(t, `{"lines":[]}`, heldTime8099(-time.Minute))
	e := replica8099(t, p)
	retry := promptRetry(t, e, "/api/pos/held/cancel", heldCancelForm(hold8099ID), e.cashier)
	p.beforeClaim = p.edit(t)
	rec := e.post("/api/pos/held/cancel", retry)
	if !strings.Contains(html.UnescapeString(rec.Body.String()), httpx.T("en", "open_orders.cancel.error.changed")) {
		t.Fatalf("popup must carry the changed toast: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("HX-Trigger"), "held-changed") {
		t.Fatalf("HX-Trigger = %q, want held-changed", rec.Header().Get("HX-Trigger"))
	}
	if _, ok, _ := p.repo.Get(context.Background(), hold8099ID); !ok {
		t.Fatal("order must stay on the primary")
	}
	e.noCancelSideEffects(t)
}

func TestHeldCancel8099_Replica_UnchangedRetryCancels(t *testing.T) {
	p := newPrimary8099(t)
	p.seed(t, `{"lines":[]}`, heldTime8099(-time.Minute))
	e := replica8099(t, p)
	retry := promptRetry(t, e, "/api/pos/held/cancel", heldCancelForm(hold8099ID), e.cashier)
	rec := e.post("/api/pos/held/cancel", retry)
	if isElevationPrompt(rec) || strings.Contains(rec.Body.String(), html.EscapeString(httpx.T("en", "open_orders.cancel.error.changed"))) {
		t.Fatalf("unchanged order must cancel: %s", rec.Body.String())
	}
	if _, ok, _ := p.repo.Get(context.Background(), hold8099ID); ok {
		t.Fatal("order must be gone from the primary")
	}
	if n := len(cancelAuditRows(t, e.dp)); n != 1 {
		t.Fatalf("audit rows = %d, want 1", n)
	}
	bodies := p.claimBodies()
	if len(bodies) != 1 {
		t.Fatalf("claim bodies = %v", bodies)
	}
	var in syncHeldSaleClaimRequest
	if err := json.Unmarshal([]byte(bodies[0]), &in); err != nil {
		t.Fatal(err)
	}
	if in.ExpectedUpdatedAt == "" || in.ExpectedPayloadSHA256 != data.HeldPayloadSHA256(`{"lines":[]}`) {
		t.Fatalf("claim must carry the bound expectation, got %+v", in)
	}
}

func TestHeldCancel8099_Replica_LocalOnlyRowNeverDeletedOnChanged(t *testing.T) {
	p := newPrimary8099(t)
	p.seed(t, `{"lines":[]}`, heldTime8099(-time.Minute))
	e := replica8099(t, p)
	// A local-only copy (primary_synced=0) of the same id.
	seedCancelHeldOrder(t, e.dp, hold8099ID, "Sarah", "")
	retry := promptRetry(t, e, "/api/pos/held/cancel", heldCancelForm(hold8099ID), e.cashier)
	p.beforeClaim = p.edit(t)
	e.post("/api/pos/held/cancel", retry)
	if !heldSaleExists(t, e.dp, hold8099ID) {
		t.Fatal("a changed answer must never delete the local copy")
	}
	e.noCancelSideEffects(t)
}

func TestHeldCancel8099_Replica_OldPrimaryClaimedChangedRowGivenBack(t *testing.T) {
	p := newPrimary8099(t)
	p.seed(t, `{"lines":[]}`, heldTime8099(-time.Minute))
	e := replica8099(t, p)
	retry := promptRetry(t, e, "/api/pos/held/cancel", heldCancelForm(hold8099ID), e.cashier)
	// An old primary ignores the expectation: it claims whatever is there --
	// here a row edited after the approval.
	p.overrideClaim = func(w http.ResponseWriter, r *http.Request) {
		edited := data.HeldSale{ID: hold8099ID, Label: "Sarah", TotalMinor: 900, LineCount: 2,
			Payload: `{"lines":["edited"]}`, CreatedAt: heldTime8099(-time.Hour), UpdatedAt: heldTime8099(time.Hour)}
		if _, ok, _, err := p.repo.ClaimAndTombstone(r.Context(), hold8099ID, "x"); err != nil || !ok {
			t.Errorf("stub claim: ok=%v err=%v", ok, err)
		}
		row := heldSaleToSyncRow(edited)
		writeSyncOrdersJSON(w, http.StatusOK, syncHeldSaleClaimResult{Claimed: true, Known: true, Row: &row}, nil)
	}
	rec := e.post("/api/pos/held/cancel", retry)
	if !strings.Contains(html.UnescapeString(rec.Body.String()), httpx.T("en", "open_orders.cancel.error.changed")) {
		t.Fatalf("want the changed toast: %s", rec.Body.String())
	}
	if _, ok, _ := p.repo.Get(context.Background(), hold8099ID); !ok {
		t.Fatal("the claimed-but-changed row must be handed back to the primary")
	}
	e.noCancelSideEffects(t)
}

func TestHeldCancel8099_Primary_EditedSinceApprovalRefused(t *testing.T) {
	e := bindEnv(t)
	repo := data.NewHeldSalesRepo(e.dp.Db)
	seedCancelHeldOrder(t, e.dp, hold8099ID, "Sarah", "")
	before, _, _ := repo.Get(context.Background(), hold8099ID)
	expect := heldSaleExpectOf(before)
	if _, err := e.dp.Db.Exec(`UPDATE held_sales SET payload = ?, updated_at = ? WHERE id = ?`, `{"lines":["edited"]}`, heldTime8099(time.Hour), hold8099ID); err != nil {
		t.Fatal(err)
	}
	elev := elevationCheck{Outcome: elevated, ApproverID: e.mgrID, ActorID: e.cashierID}
	got := cancelHeldSale(context.Background(), e.dp, repo, data.NewPOSRepo(e.dp.Db), hold8099ID, elev, false, expect)
	if got != cancelChanged {
		t.Fatalf("outcome = %v, want cancelChanged", got)
	}
	if !heldSaleExists(t, e.dp, hold8099ID) {
		t.Fatal("row must stay")
	}
	if has, _ := repo.HasTombstone(context.Background(), hold8099ID); has {
		t.Fatal("no tombstone on changed")
	}
	e.noCancelSideEffects(t)
}

func TestHeldCancel8099_Primary_UnchangedCancels(t *testing.T) {
	e := bindEnv(t)
	repo := data.NewHeldSalesRepo(e.dp.Db)
	seedCancelHeldOrder(t, e.dp, hold8099ID, "Sarah", "")
	before, _, _ := repo.Get(context.Background(), hold8099ID)
	elev := elevationCheck{Outcome: elevated, ApproverID: e.mgrID, ActorID: e.cashierID}
	got := cancelHeldSale(context.Background(), e.dp, repo, data.NewPOSRepo(e.dp.Db), hold8099ID, elev, false, heldSaleExpectOf(before))
	if got != cancelOK || heldSaleExists(t, e.dp, hold8099ID) {
		t.Fatalf("outcome = %v, exists=%v", got, heldSaleExists(t, e.dp, hold8099ID))
	}
}

func TestHeldCancel8099_ManagerAndResumeSendNoExpectation(t *testing.T) {
	p := newPrimary8099(t)
	p.seed(t, `{"lines":[]}`, heldTime8099(-time.Minute))
	e := replica8099(t, p)
	rec := postFormHtmx(e.mux, "/api/pos/held/cancel", heldCancelForm(hold8099ID), e.manager)
	if isElevationPrompt(rec) {
		t.Fatalf("manager must not be prompted: %s", rec.Body.String())
	}
	p.seed(t, `{"lines":[]}`, heldTime8099(-time.Minute))
	if _, found, claimed := heldSaleClaimForResume(context.Background(), e.dp, data.NewHeldSalesRepo(e.dp.Db), hold8099ID); !found || !claimed {
		t.Fatalf("resume claim: found=%v claimed=%v", found, claimed)
	}
	bodies := p.claimBodies()
	if len(bodies) != 2 {
		t.Fatalf("claim bodies = %v", bodies)
	}
	for _, b := range bodies {
		if strings.Contains(b, "expected_") {
			t.Fatalf("manager cancel / resume must send no expectation: %s", b)
		}
	}
}

func TestHeldCancel8099_UnreachableMainTill_SyncedMirrorRefusedBeforePrompt(t *testing.T) {
	e := bindEnv(t)
	setReplicaSettings(t, e.dp.Settings, deadPrimaryURL(), hold8099Bearer)
	if err := data.NewHeldSalesRepo(e.dp.Db).Upsert(context.Background(), data.HeldSale{
		ID: hold8099ID, Label: "Sarah", TotalMinor: 480, LineCount: 1, Payload: `{"lines":[]}`, PrimarySynced: true,
	}); err != nil {
		t.Fatal(err)
	}
	rec := e.post("/api/pos/held/cancel", heldCancelForm(hold8099ID))
	if isElevationPrompt(rec) || strings.Contains(rec.Body.String(), `name="approval"`) {
		t.Fatalf("no prompt/approval for an unreachable main till: %s", rec.Body.String())
	}
	if !strings.Contains(html.UnescapeString(rec.Body.String()), httpx.T("en", "open_orders.cancel.error.main_till_unreachable")) {
		t.Fatalf("want main_till_unreachable: %s", rec.Body.String())
	}
	if !heldSaleExists(t, e.dp, hold8099ID) {
		t.Fatal("row must stay")
	}
}

func TestHeldCancel8099_UnreachableMainTill_LocalOnlyStillPrompts(t *testing.T) {
	e := bindEnv(t)
	setReplicaSettings(t, e.dp.Settings, deadPrimaryURL(), hold8099Bearer)
	seedCancelHeldOrder(t, e.dp, hold8099ID, "Sarah", "") // primary_synced=0
	rec := e.post("/api/pos/held/cancel", url.Values{"id": {hold8099ID}, "view": {"parked-orders"}, "tab": {"hold"}})
	if !isElevationPrompt(rec) {
		t.Fatalf("a local-only order must still prompt: %s", rec.Body.String())
	}
}

// A local-only order (the main till never learned of it) edited on this till
// between the retry's bound read and the claim: the replica's own fallback
// must check the expectation too -- nothing cancelled, the edit kept.
func TestHeldCancel8099_Replica_LocalOnlyEditedBeforeClaimRefused(t *testing.T) {
	p := newPrimary8099(t) // knows nothing of the order: answers claimed=false, known=false
	e := replica8099(t, p)
	seedCancelHeldOrder(t, e.dp, hold8099ID, "Sarah", "") // primary_synced=0
	retry := promptRetry(t, e, "/api/pos/held/cancel", heldCancelForm(hold8099ID), e.cashier)
	p.beforeClaim = func() {
		if _, err := e.dp.Db.Exec(`UPDATE held_sales SET payload = ?, updated_at = ? WHERE id = ?`,
			`{"lines":["edited"]}`, heldTime8099(time.Hour), hold8099ID); err != nil {
			t.Errorf("edit: %v", err)
		}
	}
	rec := e.post("/api/pos/held/cancel", retry)
	if !strings.Contains(html.UnescapeString(rec.Body.String()), httpx.T("en", "open_orders.cancel.error.changed")) {
		t.Fatalf("want the changed toast: %s", rec.Body.String())
	}
	if !heldSaleExists(t, e.dp, hold8099ID) {
		t.Fatal("the edited local order must stay")
	}
	e.noCancelSideEffects(t)
}
