package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// ut-docs#7345: the joining till's side of commit-then-reveal, against a fake
// main till that records what it was sent.
type v2FakeMain struct {
	mu           sync.Mutex
	srv          *httptest.Server
	answerNonce  string // "" = behave like an older main till
	revealStatus []int  // statuses to answer successive reveals with (last repeats)
	reveals      []string
	commitment   string
	nonceCommit  string
	order        []string
}

func newV2FakeMain(t *testing.T, answerNonce string, revealStatus ...int) *v2FakeMain {
	t.Helper()
	f := &v2FakeMain{answerNonce: answerNonce, revealStatus: revealStatus}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/sync/pair-request", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		f.commitment, f.nonceCommit = in["commitment"], in["nonce_commitment"]
		f.order = append(f.order, "request")
		f.mu.Unlock()
		ans := map[string]any{"id": "req-1", "pending_link": false}
		if f.answerNonce != "" {
			ans["main_nonce"] = f.answerNonce
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": ans, "error": nil})
	})
	mux.HandleFunc("POST /api/sync/pair-requests/{id}/reveal", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.order = append(f.order, "reveal")
		f.reveals = append(f.reveals, in["nonce"])
		st := http.StatusOK
		if n := len(f.reveals); n <= len(f.revealStatus) {
			st = f.revealStatus[n-1]
		} else if len(f.revealStatus) > 0 {
			st = f.revealStatus[len(f.revealStatus)-1]
		}
		w.WriteHeader(st)
		_, _ = w.Write([]byte(`{"data":null,"error":"x"}`))
	})
	mux.HandleFunc("GET /api/sync/pair-requests/{id}", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func joinerMux(t *testing.T) *http.ServeMux {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	replica, _ := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)
	return rmux
}

func TestPairStart_V2_RevealsAfterAnswer(t *testing.T) {
	nm := newPairNonce()
	f := newV2FakeMain(t, nm)
	rec := postPairStart(t, joinerMux(t), f.srv.URL, "till-1", "Bar Till")
	if len(f.reveals) != 1 || !validNonceHex(f.reveals[0]) {
		t.Fatalf("reveals %v (%s)", f.reveals, rec.Body.String())
	}
	if f.order[0] != "request" || f.order[1] != "reveal" {
		t.Fatalf("order %v", f.order)
	}
	if nonceCommitment(f.reveals[0]) != f.nonceCommit {
		t.Fatal("the revealed nonce does not hash to the commitment sent first")
	}
	want := derivedVerificationCodeV2(f.commitment, "till-1", "", f.reveals[0], nm)
	body := rec.Body.String()
	if !strings.Contains(body, want) || strings.Contains(body, "pairing-legacy-method") {
		t.Fatalf("screen: %s", body)
	}
}

func TestPairStart_OldMain_LegacyLabelNoReveal(t *testing.T) {
	f := newV2FakeMain(t, "")
	rec := postPairStart(t, joinerMux(t), f.srv.URL, "till-1", "Bar Till")
	if len(f.reveals) != 0 {
		t.Fatalf("a reveal went to an older main till: %v", f.reveals)
	}
	want := derivedVerificationCode(f.commitment, "till-1", "")
	if !strings.Contains(rec.Body.String(), want) || !strings.Contains(rec.Body.String(), "pairing-legacy-method") {
		t.Fatalf("screen: %s", rec.Body.String())
	}
}

func TestPairStart_MalformedMainNonce_Errors(t *testing.T) {
	f := newV2FakeMain(t, "NOT-HEX")
	rec := postPairStart(t, joinerMux(t), f.srv.URL, "till-1", "Bar Till")
	if len(f.reveals) != 0 || !strings.Contains(rec.Body.String(), "Pairing failed") || sixDigits.MatchString(rec.Body.String()) {
		t.Fatalf("screen: %s reveals %v", rec.Body.String(), f.reveals)
	}
}

func TestPairStatus_RetriesReveal(t *testing.T) {
	f := newV2FakeMain(t, newPairNonce(), http.StatusServiceUnavailable, http.StatusOK)
	rmux := joinerMux(t)
	postPairStart(t, rmux, f.srv.URL, "till-1", "Bar Till")
	if len(f.reveals) != 1 {
		t.Fatalf("first reveal: %v", f.reveals)
	}
	getPairStatus(t, rmux)
	getPairStatus(t, rmux)
	if len(f.reveals) != 2 {
		t.Fatalf("expected one retry then silence, got %d reveals", len(f.reveals))
	}
	if f.reveals[0] != f.reveals[1] {
		t.Fatal("a retry must reveal the same nonce")
	}
}

func TestPairStart_RevealMismatch_ShowsCheckFailed(t *testing.T) {
	f := newV2FakeMain(t, newPairNonce(), http.StatusConflict)
	rec := postPairStart(t, joinerMux(t), f.srv.URL, "till-1", "Bar Till")
	if !strings.Contains(rec.Body.String(), "could not confirm each other") {
		t.Fatalf("screen: %s", rec.Body.String())
	}
}

func TestPairStatus_RevealMismatchOnRetry_ShowsCheckFailed(t *testing.T) {
	f := newV2FakeMain(t, newPairNonce(), http.StatusServiceUnavailable, http.StatusConflict)
	rmux := joinerMux(t)
	postPairStart(t, rmux, f.srv.URL, "till-1", "Bar Till")
	rec := getPairStatus(t, rmux)
	if !strings.Contains(rec.Body.String(), "could not confirm each other") || sixDigits.MatchString(rec.Body.String()) {
		t.Fatalf("screen: %s", rec.Body.String())
	}
}
