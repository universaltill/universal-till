package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#8648 (owner decision 2026-12-23, ADR-0065 note of that date): a
// journal entry carries the contract version that describes it. A main till
// that meets an entry newer than it knows refuses the WHOLE batch loudly with
// an "update the main till" message and never sets the entry aside, with the
// widened quarantine switch on or off.

func cleanVersionGateProblems(t *testing.T) {
	t.Helper()
	cleanProblems(t)
	resolve := func() {
		logging.ResolveProblemsWhere(func(k string) bool { return strings.HasPrefix(k, MainTillOutdatedProblemKeyPrefix) })
		logging.ResolveProblems(PushMainTillOutdatedProblemKey)
	}
	resolve()
	t.Cleanup(resolve)
}

func salesCount(t *testing.T, dp *common.Deps) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM sales`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func gateAuditCount(t *testing.T, dp *common.Deps, action string) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestJournalVersionGate_NewerEntryRefusesTheWholeBatchAndIsNeverQuarantined_8648(t *testing.T) {
	for _, widened := range []string{"", "1"} {
		t.Run("widened="+widened, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			mux, dp := newSyncSalesTestDeps(t)
			initTillRoleI18n(t)
			cleanVersionGateProblems(t)
			widenedFlag(t, dp, widened)
			tillID := enrolTill(t, dp, "b1")
			before := salesCount(t, dp)

			good := widenedJournal("ver-good")
			good.ContractVersion = JournalContractVersion
			// What a newer additional till sends: a shape this main till does
			// not know. Here it would also be "invalid input" to this build
			// (an unreadable created_at is quarantined at first sight when the
			// widened switch is on), which is exactly what must not happen.
			newer := widenedJournal("ver-newer")
			newer.ContractVersion = JournalContractVersion + 1
			newer.Sale.CreatedAt = "a-shape-from-the-future"

			for attempt := 1; attempt <= 3; attempt++ {
				rec := postBatch(t, mux, "b1", []journalSale{good, newer})
				if rec.Code != http.StatusUnprocessableEntity {
					t.Fatalf("attempt %d: status = %d, want 422: %s", attempt, rec.Code, rec.Body.String())
				}
				if got := rec.Header().Get(SyncRefusalHeader); got != SyncRefusalMainTillOutdated {
					t.Fatalf("attempt %d: %s = %q, want %q", attempt, SyncRefusalHeader, got, SyncRefusalMainTillOutdated)
				}
				if !strings.Contains(rec.Body.String(), "Update the main till") {
					t.Fatalf("attempt %d: body lacks the update message: %q", attempt, rec.Body.String())
				}
			}
			// The whole batch: the well-formed sale before the newer one is
			// not applied either.
			if got := salesCount(t, dp); got != before {
				t.Fatalf("sales = %d, want %d (the whole batch is refused)", got, before)
			}
			if rows := quarantineRows(t, dp); len(rows) != 0 {
				t.Fatalf("a newer-version entry was quarantined: %+v", rows)
			}
			if n := failureRows(t, dp); n != 0 {
				t.Fatalf("a newer-version entry was counted towards the strike rule: %d row(s)", n)
			}
			if logging.HasOpenProblem(JournalEntryFailingProblemKey) {
				t.Fatal("the version refusal must not open the entry-failing Problem")
			}
			if !logging.HasOpenProblem(MainTillOutdatedProblemKeyPrefix + tillID) {
				t.Fatal("the main till shows no update-required Problem")
			}
			var line string
			for _, p := range logging.Recent() {
				if p.Key == MainTillOutdatedProblemKeyPrefix+tillID {
					line = p.Msg
				}
			}
			if !strings.Contains(line, "update this main till") {
				t.Fatalf("Problem line does not tell the operator to update: %q", line)
			}
			// Audited once, not once per 30 s retry.
			if n := gateAuditCount(t, dp, "sales_sync_refused_newer_version"); n != 1 {
				t.Fatalf("sales_sync_refused_newer_version audit rows = %d, want 1", n)
			}

			// After the update (the entry's version is now known) the same
			// batch applies and the Problem closes by itself.
			newer.ContractVersion = JournalContractVersion
			newer.Sale.CreatedAt = nowStamp()
			rec := postBatch(t, mux, "b1", []journalSale{good, newer})
			if rec.Code != http.StatusOK {
				t.Fatalf("after the update: status = %d: %s", rec.Code, rec.Body.String())
			}
			if got := salesCount(t, dp); got != before+2 {
				t.Fatalf("sales after the update = %d, want %d", got, before+2)
			}
			if logging.HasOpenProblem(MainTillOutdatedProblemKeyPrefix + tillID) {
				t.Fatal("the update-required Problem stayed open after a batch passed")
			}
		})
	}
}

// An entry with no contract_version is one from a till older than the field:
// it is accepted as before.
func TestJournalVersionGate_EntryWithoutAVersionStillApplies_8648(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncSalesTestDeps(t)
	cleanVersionGateProblems(t)
	enrolTill(t, dp, "b1")
	old := widenedJournal("ver-legacy")
	raw, _ := json.Marshal(old)
	if strings.Contains(string(raw), "contract_version") {
		t.Fatalf("an unstamped entry must not carry the key (older tills' bytes are unchanged): %s", raw)
	}
	if rec := postBatch(t, mux, "b1", []journalSale{old}); rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if ok, _ := data.NewPOSRepo(dp.Db).SaleExists(context.Background(), "ver-legacy"); !ok {
		t.Fatal("the legacy entry was not applied")
	}
}

func TestBuildJournal_StampsTheContractVersion_8648(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	seedLocalSale(t, dp, "ver-local", "R-VER-1", "2026-01-01T10:00:00Z")
	j, found, err := buildJournal(context.Background(), data.NewPOSRepo(dp.Db), "R-VER-1")
	if err != nil || !found {
		t.Fatalf("buildJournal: found=%v err=%v", found, err)
	}
	if j.ContractVersion != JournalContractVersion || JournalContractVersion < 1 {
		t.Fatalf("contract version = %d, want %d (>= 1)", j.ContractVersion, JournalContractVersion)
	}
	raw, _ := json.Marshal(j)
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if v, ok := wire["contract_version"].(float64); !ok || int(v) != JournalContractVersion {
		t.Fatalf("wire contract_version = %v in %s", wire["contract_version"], raw)
	}
}

// The acceptance test of the card: an OLD main till receiving a NEWER till's
// entry, end to end through the real push loop. The sale is refused, stays
// queued on the till that rang it, is never set aside on the main till, both
// tills say "update the main till", and it goes through once the main till
// knows the version.
func TestSyncPush_OldMainTillRefusesANewerTillsEntry_8648(t *testing.T) {
	for _, widened := range []string{"", "1"} {
		t.Run("widened="+widened, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			now := time.Now().UTC().Truncate(time.Second)
			pdp, rdp, push := pushSettleHarness(t, now)
			cleanVersionGateProblems(t)
			widenedFlag(t, pdp, widened)
			// The main till is one contract version behind the sending till.
			prev := journalContractSupported
			journalContractSupported = JournalContractVersion - 1
			t.Cleanup(func() { journalContractSupported = prev })

			at := now.Add(-time.Minute).Format(time.RFC3339)
			seedLocalSale(t, rdp, "skew-1", "R-SKEW-1", at)
			seedLocalSale(t, rdp, "skew-2", "R-SKEW-2", at)
			ctx := context.Background()

			push()
			push()
			if n := primarySaleCount(t, pdp, "skew-%"); n != 0 {
				t.Fatalf("the old main till applied %d newer-version sale(s), want 0", n)
			}
			if rows := quarantineRows(t, pdp); len(rows) != 0 {
				t.Fatalf("the old main till quarantined a newer-version sale: %+v", rows)
			}
			if n := failureRows(t, pdp); n != 0 {
				t.Fatalf("strike rows on the old main till = %d, want 0", n)
			}
			if n, err := data.NewPOSRepo(rdp.Db).CountUnpushedLocalSales(ctx); err != nil || n != 2 {
				t.Fatalf("queued on the sending till = %d (err %v), want 2: nothing is lost or marked sent", n, err)
			}
			if !logging.HasOpenProblem(PushMainTillOutdatedProblemKey) {
				t.Fatal("the sending till shows no update-the-main-till Problem")
			}
			var line string
			for _, p := range logging.Recent() {
				if p.Key == PushMainTillOutdatedProblemKey {
					line = p.Msg
				}
			}
			if !strings.Contains(line, "update the main till") || !strings.Contains(line, "2 sale(s)") {
				t.Fatalf("sending till's Problem line: %q", line)
			}

			// The main till is updated.
			journalContractSupported = JournalContractVersion
			push()
			if n := primarySaleCount(t, pdp, "skew-%"); n != 2 {
				t.Fatalf("after the update the main till holds %d of the sales, want 2", n)
			}
			if logging.HasOpenProblem(PushMainTillOutdatedProblemKey) {
				t.Fatal("the sending till's Problem stayed open after the main till accepted")
			}
		})
	}
}

// A 422 without the refusal header is any other rejection: no update Problem.
func TestSyncPush_PlainRejectionOpensNoUpdateProblem_8648(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	_, rdp := newSyncSalesTestDeps(t)
	cleanVersionGateProblems(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Sync apply failed", http.StatusUnprocessableEntity)
	}))
	t.Cleanup(server.Close)
	ctx := context.Background()
	if err := rdp.Settings.Set(ctx, "sync.primary_url", server.URL); err != nil {
		t.Fatal(err)
	}
	seedLocalSale(t, rdp, "plain-1", "R-PLAIN-1", "2026-01-01T10:00:00Z")
	syncPushSales(ctx, rdp, &http.Client{Timeout: 5 * time.Second}, server.URL, "token-abc")
	if logging.HasOpenProblem(PushMainTillOutdatedProblemKey) {
		t.Fatal("a plain 422 must not be reported as an outdated main till")
	}
}

// The gate answers before the entry is decoded: a newer till that changed a
// field's type still gets "update the main till", not a plain bad batch.
func TestJournalVersionGate_AnswersForAnEntryThisBuildCannotDecode_8648(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncSalesTestDeps(t)
	initTillRoleI18n(t)
	cleanVersionGateProblems(t)
	tillID := enrolTill(t, dp, "b1")
	body := fmt.Sprintf(`[{"contract_version":%d,"sale":{"id":"shape-1","receipt_no":"T2-SHAPE-1","sale_type":"sale","lines":{"not":"a list"}}}]`, JournalContractVersion+1)
	post := func(raw string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/sync/sales", strings.NewReader(raw))
		req.Header.Set("Authorization", "Bearer b1")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	rec := post(body)
	if rec.Code != http.StatusUnprocessableEntity || rec.Header().Get(SyncRefusalHeader) != SyncRefusalMainTillOutdated {
		t.Fatalf("undecodable newer entry: %d %q, want 422 with the refusal header: %s", rec.Code, rec.Header().Get(SyncRefusalHeader), rec.Body.String())
	}
	if !logging.HasOpenProblem(MainTillOutdatedProblemKeyPrefix + tillID) {
		t.Fatal("no update-required Problem for an undecodable newer entry")
	}
	// The same broken shape at a version this till knows is a bad batch.
	known := strings.Replace(body, fmt.Sprintf(`"contract_version":%d`, JournalContractVersion+1), fmt.Sprintf(`"contract_version":%d`, JournalContractVersion), 1)
	if rec := post(known); rec.Code != http.StatusBadRequest || rec.Header().Get(SyncRefusalHeader) != "" {
		t.Fatalf("undecodable entry at a known version: %d %q, want a plain 400", rec.Code, rec.Header().Get(SyncRefusalHeader))
	}
	if rec := post(`{"not":"an array"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("non-array body: %d, want 400", rec.Code)
	}
}

// A re-join whose unsent sales the main till refuses as too new says so: the
// replay error is the named one, and the join error tells staff to update the
// main till (not the general "could not be sent").
func TestRejoinReplay_MainTillOutdatedIsNamed_8648(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(SyncRefusalHeader, SyncRefusalMainTillOutdated)
		http.Error(w, "update the main till", http.StatusUnprocessableEntity)
	}))
	t.Cleanup(server.Close)
	err := postJournal(context.Background(), &http.Client{Timeout: 5 * time.Second}, server.URL+"/api/sync/sales", "b", []journalSale{widenedJournal("rj-1")})
	if !errors.Is(err, errMainTillOutdated) {
		t.Fatalf("postJournal error = %v, want errMainTillOutdated", err)
	}
	if got := unsentJournalErrKind(err); got != joinErrUnsentMainOutdated {
		t.Fatalf("join error kind = %v, want joinErrUnsentMainOutdated", got)
	}
	if got := unsentJournalErrKind(errors.New("answered 422")); got != joinErrUnsentNotSent {
		t.Fatalf("a plain refusal maps to %v, want joinErrUnsentNotSent", got)
	}
	initTillRoleI18n(t)
	msg := httpx.T("en", joinErrLocaleKey[joinErrUnsentMainOutdated])
	if !strings.Contains(msg, "Update the main till") || !strings.Contains(msg, "%s") {
		t.Fatalf("join error text: %q", msg)
	}
}
