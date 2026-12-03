package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7087: a failed replace-join no longer locks the till name. The main
// till remembers (in memory, bounded) which device just replaced a row, so the
// same device's approved retry is accepted and a withdraw undoes the replace.

func enrolBearer(t *testing.T, rec *httptest.ResponseRecorder) (tillID, bearer string, replaced bool) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("enrol: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Data struct {
			TillID   string `json:"till_id"`
			Bearer   string `json:"bearer"`
			Replaced bool   `json:"replaced"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Data.TillID, out.Data.Bearer, out.Data.Replaced
}

func pingStatus(mux *http.ServeMux, bearer string) int {
	req := httptest.NewRequest(http.MethodGet, "/api/sync/ping", nil)
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Code
}

func lastSeenOf(t *testing.T, dp *common.Deps, id string) (string, bool) {
	t.Helper()
	var s *string
	if err := dp.Db.QueryRow(`SELECT last_seen_at FROM tills WHERE id = ?`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	if s == nil {
		return "", false
	}
	return *s, true
}

// replacedOnce builds: "Phone" enrolled from devA, quiet for 2 days, then
// replaced by devB through an approved join. Returns the till id, the new
// bearer and the last_seen_at the row had before the replace.
func replacedOnce(t *testing.T) (*http.ServeMux, *common.Deps, string, string, string) {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	replacePending.reset()
	t.Cleanup(replacePending.reset)
	mux, dp, _ := newPairingAPITestDeps(t)
	tok, _ := pairRequestAndApprove(t, mux, dp, "Phone", devA, "", "")
	first, _, _ := enrolBearer(t, enrolForTest(t, mux, tok, "Phone", devA))
	quietTill(t, dp, first)
	before, _ := lastSeenOf(t, dp, first)
	tok2, rec := pairRequestAndApprove(t, mux, dp, "Phone", devB, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("approve: %d", rec.Code)
	}
	id, bearer, replaced := enrolBearer(t, enrolForTest(t, mux, tok2, "Phone", devB))
	if id != first || !replaced {
		t.Fatalf("setup: till %s replaced=%v, want %s true", id, replaced, first)
	}
	return mux, dp, id, bearer, before
}

func TestEnroll_ReplaceRetrySameDeviceWithin24h(t *testing.T) {
	mux, dp, id, bearer1, _ := replacedOnce(t)
	tok, _ := pairRequestAndApprove(t, mux, dp, "Phone", devB, "", "")
	id2, bearer2, replaced := enrolBearer(t, enrolForTest(t, mux, tok, "Phone", devB))
	if id2 != id || !replaced || bearer2 == bearer1 {
		t.Fatalf("retry: till %s (want %s) replaced=%v new bearer=%v", id2, id, replaced, bearer2 != bearer1)
	}
	if got := pingStatus(mux, bearer1); got != http.StatusUnauthorized {
		t.Fatalf("the first bearer answers %d, want 401", got)
	}
	if got := pingStatus(mux, bearer2); got != http.StatusOK {
		t.Fatalf("the new bearer answers %d, want 200", got)
	}
}

func TestEnroll_ReplaceRetryNeedsApproval(t *testing.T) {
	mux, _, _, _, _ := replacedOnce(t)
	rec := enrolForTest(t, mux, mintEnrolTokenForTest(t, mux), "Phone", devB) // a typed code
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("typed code with the same device id: %d, want 422: %s", rec.Code, rec.Body.String())
	}
}

func TestEnroll_ReplaceOtherDeviceStillNameTaken(t *testing.T) {
	mux, dp, _, _, _ := replacedOnce(t)
	tok, _ := pairRequestAndApprove(t, mux, dp, "Phone", devC, "", "")
	if rec := enrolForTest(t, mux, tok, "Phone", devC); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("another device: %d, want 422: %s", rec.Code, rec.Body.String())
	}
	if rec := enrolForTest(t, mux, mintEnrolTokenForTest(t, mux), "Phone", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("no device id: %d, want 422", rec.Code)
	}
}

func TestWithdraw_AfterReplaceWithin15Min(t *testing.T) {
	mux, dp, id, bearer, before := replacedOnce(t)
	rec := postWithdraw(t, mux, bearer)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("withdraw: %d %s", rec.Code, rec.Body.String())
	}
	if !tillExists(t, dp, id) {
		t.Fatal("the replaced row was deleted")
	}
	var name, prefix string
	if err := dp.Db.QueryRow(`SELECT name, COALESCE(receipt_prefix, '') FROM tills WHERE id = ?`, id).Scan(&name, &prefix); err != nil || name != "Phone" || prefix == "" {
		t.Fatalf("row after withdraw: name %q prefix %q err %v", name, prefix, err)
	}
	if got, _ := lastSeenOf(t, dp, id); got != before {
		t.Fatalf("last_seen_at = %q, want the value before the replace %q", got, before)
	}
	if got := pingStatus(mux, bearer); got != http.StatusUnauthorized {
		t.Fatalf("withdrawn bearer answers %d, want 401", got)
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'till_replace_withdrawn' AND entity_id = ?`, id).Scan(&n)
	if n != 1 {
		t.Fatalf("till_replace_withdrawn audit rows = %d, want 1", n)
	}
	// The marker is spent: a second withdraw has no bearer to use.
	if rec := postWithdraw(t, mux, bearer); rec.Code != http.StatusUnauthorized {
		t.Fatalf("second withdraw: %d, want 401", rec.Code)
	}
}

func TestWithdraw_AfterReplaceTooLate(t *testing.T) {
	mux, dp, id, bearer, _ := replacedOnce(t)
	replacePending.put(id, devB, "", "", time.Now().Add(-16*time.Minute))
	rec := postWithdraw(t, mux, bearer)
	if rec.Code != http.StatusConflict {
		t.Fatalf("withdraw after 16 minutes: %d, want 409", rec.Code)
	}
	if !tillExists(t, dp, id) || pingStatus(mux, bearer) != http.StatusOK {
		t.Fatal("a refused withdraw changed the till")
	}
}

func TestWithdraw_PlainEnrolmentUnchanged(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	replacePending.reset()
	pmux, primary := newSyncAPITestDeps(t)
	id, bearer := enrolOnPrimary(t, pmux, "Till A")
	if rec := postWithdraw(t, pmux, bearer); rec.Code != http.StatusNoContent {
		t.Fatalf("withdraw: %d", rec.Code)
	}
	if tillExists(t, primary, id) {
		t.Fatal("a plain enrolment must still be deleted")
	}
	var n int
	_ = primary.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'till_enrolment_withdrawn' AND entity_id = ?`, id).Scan(&n)
	if n != 1 {
		t.Fatalf("till_enrolment_withdrawn audit rows = %d, want 1", n)
	}
}

func TestReplacePending_Bounded(t *testing.T) {
	var s replacePendingStore
	now := time.Now()
	s.put("old", "dev", "", "", now.Add(-25*time.Hour))
	for i := 0; i < 65; i++ {
		s.put("t"+strconv.Itoa(i), "dev", "", "", now.Add(time.Duration(i)*time.Millisecond))
	}
	if n := s.len(); n != replacePendingMax {
		t.Fatalf("entries = %d, want %d", n, replacePendingMax)
	}
	if _, ok := s.get("old", now); ok {
		t.Fatal("a 25 h old entry survived")
	}
	if _, ok := s.get("t0", now); ok {
		t.Fatal("the oldest entry was not evicted when full")
	}
	if _, ok := s.get("t64", now); !ok {
		t.Fatal("the newest entry is missing")
	}
}

// Review 2026-12-01 (ut-docs#7087): a withdraw undoes the replace completely.
// The replace moved the row's device id to the joining device; the withdraw
// gives it back, so the withdrawn device is not left bound to a row whose
// bearer nobody holds (it could not record its id on a later enrolment, and
// the main-till recover check reads that id).
func TestWithdraw_AfterReplaceRestoresDeviceID(t *testing.T) {
	mux, dp, id, bearer, _ := replacedOnce(t)
	deviceOf := func(tillID string) string {
		t.Helper()
		var s string
		if err := dp.Db.QueryRow(`SELECT COALESCE(device_id, '') FROM tills WHERE id = ?`, tillID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := deviceOf(id); got != devB {
		t.Fatalf("setup: device_id after the replace = %q, want %q", got, devB)
	}
	if rec := postWithdraw(t, mux, bearer); rec.Code != http.StatusNoContent {
		t.Fatalf("withdraw: %d %s", rec.Code, rec.Body.String())
	}
	if got := deviceOf(id); got != devA {
		t.Fatalf("device_id after the withdraw = %q, want the one before the replace %q", got, devA)
	}
	// The withdrawn device joins under another name: its id is recorded.
	tok, _ := pairRequestAndApprove(t, mux, dp, "Back office", devB, "", "")
	other, _, _ := enrolBearer(t, enrolForTest(t, mux, tok, "Back office", devB))
	if got := deviceOf(other); got != devB {
		t.Fatalf("the withdrawn device's new row has device_id %q, want %q", got, devB)
	}
}
