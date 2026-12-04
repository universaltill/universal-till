package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7345 (ADR-0228 S-1): commit-then-reveal pairing code, main side.

// A standalone six-digit token: never a digit run inside a UUID/hex id (those
// are random and made this test flaky).
var sixDigits = regexp.MustCompile(`(?:^|[^0-9A-Za-z-])\d{6}(?:[^0-9A-Za-z-]|$)`)

func postJSON(t *testing.T, h http.Handler, path, remote string, body any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	if remote != "" {
		req.RemoteAddr = remote
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type v2Answer struct {
	ID        string
	MainNonce string
}

// v2Request opens a v2 pair request; the joiner's nonce is returned.
func v2Request(t *testing.T, mux http.Handler, name, remote string) (v2Answer, string, string) {
	t.Helper()
	nj := newPairNonce()
	rec := postJSON(t, mux, "/api/sync/pair-request", remote, map[string]string{
		"device_name": name, "commitment": commitOf("secret-" + name), "nonce_commitment": nonceCommitment(nj),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("pair-request: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Data struct {
			ID        string `json:"id"`
			MainNonce string `json:"main_nonce"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return v2Answer{out.Data.ID, out.Data.MainNonce}, nj, "secret-" + name
}

func listState(t *testing.T, mux http.Handler) []struct{ ID, Code, State string } {
	t.Helper()
	rec := doGet(t, mux, "/api/sync/pair-requests")
	var out struct {
		Data struct {
			Pending []struct {
				ID    string `json:"id"`
				Code  string `json:"verification_code"`
				State string `json:"code_state"`
			} `json:"pending"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	var res []struct{ ID, Code, State string }
	for _, p := range out.Data.Pending {
		res = append(res, struct{ ID, Code, State string }{p.ID, p.Code, p.State})
	}
	return res
}

func TestPairingCodeV2_ChangesWithEachNonce(t *testing.T) {
	a, b := newPairNonce(), newPairNonce()
	base := derivedVerificationCodeV2("c", "till", "pin", a, b)
	if base != derivedVerificationCodeV2("c", "till", "pin", a, b) {
		t.Fatal("not deterministic")
	}
	varied := 0
	for i := 0; i < 20; i++ {
		if derivedVerificationCodeV2("c", "till", "pin", newPairNonce(), b) != base {
			varied++
		}
		if derivedVerificationCodeV2("c", "till", "pin", a, newPairNonce()) != base {
			varied++
		}
	}
	if varied < 38 {
		t.Fatalf("code barely depends on the nonces: %d/40 differ", varied)
	}
}

func TestPairingCodeV2_Uniform(t *testing.T) {
	var digits [6][10]int
	for i := 0; i < 10000; i++ {
		c := derivedVerificationCodeV2("c", "till", "pin", newPairNonce(), newPairNonce())
		if len(c) != 6 {
			t.Fatalf("code %q is not six digits", c)
		}
		for p := 0; p < 6; p++ {
			if c[p] < '0' || c[p] > '9' {
				t.Fatalf("code %q has a non-digit", c)
			}
			digits[p][c[p]-'0']++
		}
	}
	for p := 0; p < 6; p++ {
		for d := 0; d < 10; d++ {
			if n := digits[p][d]; n < 800 || n > 1200 { // expect 1000, sd ~30
				t.Fatalf("position %d digit %d appeared %d/10000 times", p, d, n)
			}
		}
	}
}

func TestPairingCodeV2_DomainSeparated(t *testing.T) {
	n := newPairNonce()
	same := 0
	for i := 0; i < 50; i++ {
		c := newPairNonce()
		if derivedVerificationCodeV2(c, "till", "pin", n, n) == derivedVerificationCode(c, "till", "pin") {
			same++
		}
	}
	if same > 2 { // chance level is 50e-6
		t.Fatalf("v2 code tracks the legacy code (%d/50)", same)
	}
}

func TestPairRequest_V2AnswersMainNonce(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _, _ := newPairingAPITestDeps(t)
	ans, _, _ := v2Request(t, mux, "Bar Till", "10.0.0.5:1")
	if !validNonceHex(ans.MainNonce) || ans.ID == "" {
		t.Fatalf("answer %+v", ans)
	}
	// legacy body: no main_nonce
	rec := postPairRequest(t, mux, "Old Till", commitOf("s"), "10.0.0.6:1")
	if strings.Contains(rec.Body.String(), "main_nonce") {
		t.Fatalf("a legacy request got a main_nonce: %s", rec.Body.String())
	}
	// malformed commitment: refused, nothing stored
	for _, bad := range []string{"xyz", strings.Repeat("A", 64), strings.Repeat("a", 63)} {
		rec := postJSON(t, mux, "/api/sync/pair-request", "10.0.0.7:1", map[string]string{
			"device_name": "Bad", "commitment": commitOf("b"), "nonce_commitment": bad})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("nonce_commitment %q: %d", bad, rec.Code)
		}
	}
	if got := listState(t, mux); len(got) != 2 {
		t.Fatalf("rows %+v, want just the v2 and the legacy one", got)
	}
}

func TestPairRequests_NoCodeBeforeReveal(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, d, _ := newPairingAPITestDeps(t)
	ans, nj, _ := v2Request(t, mux, "Bar Till", "10.0.0.5:1")
	st := listState(t, mux)
	if len(st) != 1 || st[0].State != "waiting" || st[0].Code != "" {
		t.Fatalf("before reveal: %+v", st)
	}
	frag := doGet(t, mux2UI(t, d), "/ui/tills/pending-pairings")
	if sixDigits.MatchString(frag.Body.String()) {
		t.Fatalf("a 6-digit run in the waiting fragment: %s", frag.Body.String())
	}
	if !strings.Contains(frag.Body.String(), "pending-approve-waiting") || !strings.Contains(frag.Body.String(), "pairing-code-waiting") {
		t.Fatalf("no waiting state in fragment: %s", frag.Body.String())
	}
	rec := doPostForm(t, mux, "/api/sync/pair-requests/"+ans.ID+"/approve", nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "pair_reveal_pending") {
		t.Fatalf("approve before reveal: %d %s", rec.Code, rec.Body.String())
	}
	if rows, _ := data.NewPairingRepo(d.Db).ListPending(t.Context()); len(rows) != 1 || rows[0].Status != "pending" || rows[0].Token != "" {
		t.Fatalf("row changed: %+v", rows)
	}
	// reveal -> code, approvable
	if rec := postJSON(t, mux, "/api/sync/pair-requests/"+ans.ID+"/reveal", "10.0.0.5:2", map[string]string{"nonce": nj}); rec.Code != http.StatusOK {
		t.Fatalf("reveal: %d %s", rec.Code, rec.Body.String())
	}
	st = listState(t, mux)
	if st[0].State != "ready" || !sixDigits.MatchString(st[0].Code) {
		t.Fatalf("after reveal: %+v", st)
	}
	frag = doGet(t, mux2UI(t, d), "/ui/tills/pending-pairings")
	if strings.Contains(frag.Body.String(), "pending-approve-waiting") || !strings.Contains(frag.Body.String(), st[0].Code) {
		t.Fatalf("ready fragment: %s", frag.Body.String())
	}
	if rec := doPostForm(t, mux, "/api/sync/pair-requests/"+ans.ID+"/approve", nil); rec.Code != http.StatusOK {
		t.Fatalf("approve after reveal: %d %s", rec.Code, rec.Body.String())
	}
}

func TestPairReveal_MismatchFailsForGood(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _, _ := newPairingAPITestDeps(t)
	ans, nj, _ := v2Request(t, mux, "Bar Till", "10.0.0.5:1")
	rec := postJSON(t, mux, "/api/sync/pair-requests/"+ans.ID+"/reveal", "10.0.0.5:2", map[string]string{"nonce": newPairNonce()})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "pair_reveal_mismatch") {
		t.Fatalf("wrong nonce: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postJSON(t, mux, "/api/sync/pair-requests/"+ans.ID+"/reveal", "10.0.0.5:2", map[string]string{"nonce": nj}); rec.Code != http.StatusNotFound {
		t.Fatalf("correct nonce after a bad one: %d", rec.Code)
	}
	if rec := doPostForm(t, mux, "/api/sync/pair-requests/"+ans.ID+"/approve", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("approve after a failed reveal: %d", rec.Code)
	}
	if got := listState(t, mux); len(got) != 0 {
		t.Fatalf("row kept: %+v", got)
	}
}

func TestPairReveal_IdempotentAndFixed(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _, _ := newPairingAPITestDeps(t)
	ans, nj, _ := v2Request(t, mux, "Bar Till", "10.0.0.5:1")
	for i := 0; i < 2; i++ {
		if rec := postJSON(t, mux, "/api/sync/pair-requests/"+ans.ID+"/reveal", "10.0.0.5:2", map[string]string{"nonce": nj}); rec.Code != http.StatusOK {
			t.Fatalf("reveal #%d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	rec := postJSON(t, mux, "/api/sync/pair-requests/"+ans.ID+"/reveal", "10.0.0.5:2", map[string]string{"nonce": newPairNonce()})
	if rec.Code != http.StatusConflict {
		t.Fatalf("other nonce after success: %d", rec.Code)
	}
	if got := listState(t, mux); len(got) != 1 || got[0].State != "ready" {
		t.Fatalf("row not kept ready: %+v", got)
	}
}

func TestPairReveal_LegacyUnknownAndMalformed(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _, _ := newPairingAPITestDeps(t)
	rec := postPairRequest(t, mux, "Old Till", commitOf("s"), "10.0.0.6:1")
	var out struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec := postJSON(t, mux, "/api/sync/pair-requests/"+out.Data.ID+"/reveal", "10.0.0.6:2", map[string]string{"nonce": newPairNonce()}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "pair_reveal_not_expected") {
		t.Fatalf("legacy row: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postJSON(t, mux, "/api/sync/pair-requests/nope/reveal", "10.0.0.6:2", map[string]string{"nonce": newPairNonce()}); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id: %d", rec.Code)
	}
	ans, _, _ := v2Request(t, mux, "Bar Till", "10.0.0.5:1")
	if rec := postJSON(t, mux, "/api/sync/pair-requests/"+ans.ID+"/reveal", "10.0.0.5:2", map[string]string{"nonce": "ZZ"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed nonce: %d", rec.Code)
	}
	if got := listState(t, mux); len(got) != 2 {
		t.Fatalf("a malformed reveal must not delete the row: %+v", got)
	}
}

func TestPairReveal_RateLimited(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _, _ := newPairingAPITestDeps(t)
	ans, _, _ := v2Request(t, mux, "Bar Till", "10.0.0.5:1")
	var last int
	for i := 0; i < 12; i++ {
		last = postJSON(t, mux, "/api/sync/pair-requests/"+ans.ID+"/reveal", "10.0.0.9:2", map[string]string{"nonce": "ZZ"}).Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("12th reveal from one source: %d", last)
	}
}

func TestPairRequest_GlobalWindowCap(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _, _ := newPairingAPITestDeps(t)
	now := time.Now()
	old := pairGlobalNow
	pairGlobalNow = func() time.Time { return now }
	t.Cleanup(func() { pairGlobalNow = old })
	dev := "dev-1"
	for i := 0; i < 20; i++ {
		// 20 sources; the #7097 device-id replacement keeps the queue short, the cap still counts.
		rec := postJSON(t, mux, "/api/sync/pair-request", "10.1.0."+strconv.Itoa(i)+":1", map[string]string{
			"device_name": "Phone", "commitment": commitOf("s" + strconv.Itoa(i)), "device_id": dev})
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	rec := postJSON(t, mux, "/api/sync/pair-request", "10.1.0.99:1", map[string]string{"device_name": "Phone", "commitment": commitOf("x")})
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "pair_queue_full") {
		t.Fatalf("21st: %d %s", rec.Code, rec.Body.String())
	}
	now = now.Add(pairingRequestTTL + time.Second)
	if rec := postJSON(t, mux, "/api/sync/pair-request", "10.1.0.99:1", map[string]string{"device_name": "Phone", "commitment": commitOf("x")}); rec.Code != http.StatusOK {
		t.Fatalf("after the window: %d %s", rec.Code, rec.Body.String())
	}
}

func mux2UI(t *testing.T, d *common.Deps) *http.ServeMux {
	t.Helper()
	m := http.NewServeMux()
	registerPendingPairingsUI(m, d)
	return m
}
