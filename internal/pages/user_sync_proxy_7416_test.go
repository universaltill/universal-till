package pages

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Additional-till side of ut-docs#7416: actor_pin is attached only where
// the request already holds a PIN (elevated override_pin, own current_pin)
// and only ever sent over pinned TLS.

// bodyRecorder wraps a handler and keeps the request bodies it saw.
type bodyRecorder struct {
	mu     sync.Mutex
	bodies []string
	tls    []bool
}

func (b *bodyRecorder) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(raw)))
		b.mu.Lock()
		b.bodies = append(b.bodies, string(raw))
		b.tls = append(b.tls, r.TLS != nil)
		b.mu.Unlock()
		h.ServeHTTP(w, r)
	})
}

func (b *bodyRecorder) last(t *testing.T) (string, bool) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.bodies) == 0 {
		t.Fatal("the main till saw no request")
	}
	return b.bodies[len(b.bodies)-1], b.tls[len(b.tls)-1]
}

// pinnedProofMain is a real main till (flag ON) behind a pinned-TLS server;
// the peer transport is pointed at it.
func pinnedProofMain(t *testing.T) (*userSyncMain, *bodyRecorder, string) {
	t.Helper()
	m := &userSyncMain{}
	m.mux, m.dp = newSyncUsersTestDeps(t)
	setProofFlag(t, m.dp, "true")
	useProofLimiter(t)
	rec := &bodyRecorder{}
	srv := httptest.NewTLSServer(rec.wrap(m.mux))
	t.Cleanup(srv.Close)
	m.srv = srv
	plain := "http://" + srv.Listener.Addr().String()
	pin := lantls.PinOf(srv.Certificate())
	t.Cleanup(lantls.SetPeerSource(func(context.Context) (lantls.PeerTarget, error) {
		return lantls.PeerTarget{PrimaryURL: plain, Pin: pin}, nil
	}))
	return m, rec, plain
}

func elevatedCreateForm() url.Values {
	return url.Values{"username": {"rana"}, "display_name": {"Rana"}, "role": {"cashier"}, "override_pin": {"7391"}}
}

func TestUserWriteThrough_ElevatedSendsApproverPINOverPinnedTLS_7416(t *testing.T) {
	// Every write-through op that can be elevated with override_pin must
	// carry the approver's actor_pin, over pinned TLS, and land on the main.
	cases := []struct {
		name    string
		path    string
		form    url.Values
		applied func(t *testing.T, dp *common.Deps) bool
	}{
		{"create", "/api/users", elevatedCreateForm(), func(t *testing.T, dp *common.Deps) bool {
			taken, _ := data.NewAuthRepo(dp.Db).UsernameTaken(t.Context(), "rana")
			return taken
		}},
		{"set_pin", "/api/users/c-1/pin", url.Values{"pin": {"4455"}, "override_pin": {"7391"}}, func(t *testing.T, dp *common.Deps) bool {
			return auth.VerifyPIN("4455", mustGetUser(t, dp, "c-1").PinHash)
		}},
		{"set_active", "/api/users/c-1/active", url.Values{"active": {"0"}, "override_pin": {"7391"}}, func(t *testing.T, dp *common.Deps) bool {
			return !mustGetUser(t, dp, "c-1").IsActive
		}},
		{"set_role", "/api/users/c-1/role", url.Values{"role": {"manager"}, "override_pin": {"7391"}}, func(t *testing.T, dp *common.Deps) bool {
			return mustGetUser(t, dp, "c-1").Role == "manager"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			main, rec, plain := pinnedProofMain(t)
			mux, dp := newUserSyncReplica(t, main, plain)
			insertTestUserWithPIN(t, dp.Db, "c-9", "c9", "Cashier Nine", "cashier", "")
			seedBoth(t, main, dp, "c-1", "cara", "Cara", "cashier", "")
			resp := postForm(mux, tc.path, tc.form, &auth.User{ID: "c-9", Role: "cashier"})
			wantUsersOK(t, resp)
			if resp.Code != http.StatusOK {
				t.Fatalf("status %d, want 200", resp.Code)
			}
			body, wasTLS := rec.last(t)
			if !wasTLS {
				t.Fatal("the operator PIN travelled over plain HTTP")
			}
			if !strings.Contains(body, `"actor_pin":"7391"`) || !strings.Contains(body, `"actor_id":"adm-1"`) {
				t.Fatalf("the elevated %s request did not carry the approver's actor_id and actor_pin", tc.name)
			}
			if !tc.applied(t, main.dp) {
				t.Fatalf("proven %s did not land on the main till", tc.name)
			}
		})
	}
}

// A till whose link is not pinned TLS never sends a PIN: the main till (flag
// on) refuses the plain request as tls_required and the till says so.
func TestUserWriteThrough_UnpinnedTillSendsNoPIN_7416(t *testing.T) {
	main := &userSyncMain{}
	main.mux, main.dp = newSyncUsersTestDeps(t)
	setProofFlag(t, main.dp, "true")
	useProofLimiter(t)
	rec := &bodyRecorder{}
	main.srv = httptest.NewServer(rec.wrap(main.mux))
	t.Cleanup(main.srv.Close)
	t.Cleanup(lantls.SetPeerSource(func(context.Context) (lantls.PeerTarget, error) {
		return lantls.PeerTarget{PrimaryURL: main.srv.URL}, nil
	}))
	mux, dp := newUserSyncReplica(t, main, main.srv.URL)
	insertTestUserWithPIN(t, dp.Db, "c-9", "c9", "Cashier Nine", "cashier", "")
	resp := postForm(mux, "/api/users", elevatedCreateForm(), &auth.User{ID: "c-9", Role: "cashier"})
	wantUsersRefused(t, resp, "users.error.main_till_tls_required")
	body, _ := rec.last(t)
	if strings.Contains(body, "actor_pin") || strings.Contains(body, "7391") {
		t.Fatalf("an unpinned till sent a PIN: %s", body)
	}
}

func TestUserWriteThrough_ProofRefusalsMapToKeys_7416(t *testing.T) {
	for code, key := range map[string]string{
		"operator_proof_required": "users.error.main_till_proof_required",
		"operator_proof_invalid":  "users.error.main_till_proof_invalid",
		"operator_proof_locked":   "users.error.main_till_proof_locked",
		"tls_required":            "users.error.main_till_tls_required",
	} {
		if got := userSyncErrorKey(&errUserSync{Status: 403, Code: code}); got != key {
			t.Errorf("code %q -> %q, want %q", code, got, key)
		}
	}
	if got := elevationProofPIN(elevationCheck{Outcome: elevated}, "1234"); got != "1234" {
		t.Errorf("elevated: %q", got)
	}
	for _, o := range []elevationOutcome{allowed, needsElevation} {
		if got := elevationProofPIN(elevationCheck{Outcome: o}, "1234"); got != "" {
			t.Errorf("outcome %v leaked the override PIN", o)
		}
	}
}

// A PIN-bearing request that the transport would send as plain HTTP is
// refused client-side as tls_required (not "unreachable") and never reaches
// the main till. The peer source holds a pin but names the main till by a
// different host than sync.primary_url (localhost vs 127.0.0.1), so the
// link counts as pinned yet the request routes plain.
func TestUserWriteThrough_TLSRequiredErrorMapsToCode_7416(t *testing.T) {
	main := &userSyncMain{}
	main.mux, main.dp = newSyncUsersTestDeps(t)
	setProofFlag(t, main.dp, "true")
	useProofLimiter(t)
	rec := &bodyRecorder{}
	main.srv = httptest.NewServer(rec.wrap(main.mux))
	t.Cleanup(main.srv.Close)
	other := strings.Replace(main.srv.URL, "127.0.0.1", "localhost", 1)
	if other == main.srv.URL {
		t.Fatalf("test server URL %q is not on 127.0.0.1", main.srv.URL)
	}
	t.Cleanup(lantls.SetPeerSource(func(context.Context) (lantls.PeerTarget, error) {
		return lantls.PeerTarget{PrimaryURL: other, Pin: "sha256:held-but-not-for-this-host"}, nil
	}))
	mux, dp := newUserSyncReplica(t, main, main.srv.URL)
	insertTestUserWithPIN(t, dp.Db, "c-9", "c9", "Cashier Nine", "cashier", "")
	resp := postForm(mux, "/api/users", elevatedCreateForm(), &auth.User{ID: "c-9", Role: "cashier"})
	wantUsersRefused(t, resp, "users.error.main_till_tls_required")
	rec.mu.Lock()
	n := len(rec.bodies)
	rec.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d request(s) reached the main till, want none", n)
	}
}

func TestUserWriteThrough_OwnPINChangeSendsCurrentPIN_7416(t *testing.T) {
	main, rec, plain := pinnedProofMain(t)
	mux, dp := newUserSyncReplica(t, main, plain)
	h := mustHashPIN("2468")
	seedBoth(t, main, dp, "c-1", "cara", "Cara", "cashier", h)
	resp := postForm(mux, "/api/pin/change", url.Values{"current_pin": {"2468"}, "new_pin": {"482915"}, "new_pin2": {"482915"}}, &auth.User{ID: "c-1", Role: "cashier"})
	if resp.Code != http.StatusSeeOther || !strings.HasPrefix(resp.Header().Get("Location"), "/login") {
		t.Fatalf("own PIN change = %d to %q", resp.Code, resp.Header().Get("Location"))
	}
	body, wasTLS := rec.last(t)
	if !wasTLS || !strings.Contains(body, `"actor_pin":"2468"`) {
		t.Fatalf("own PIN change did not send the current PIN over TLS (tls=%v)", wasTLS)
	}
	if !auth.VerifyPIN("482915", mustGetUser(t, main.dp, "c-1").PinHash) {
		t.Fatal("main till does not hold the new PIN")
	}
}

// No PIN, hash or actor_pin in any log line across the elevated flows.
func TestUserWriteThrough_ElevatedNeverLogsPIN_7416(t *testing.T) {
	var buf lockedBuffer
	t.Cleanup(logging.CaptureForTest(&buf))
	main, _, plain := pinnedProofMain(t)
	mux, dp := newUserSyncReplica(t, main, plain)
	insertTestUserWithPIN(t, dp.Db, "c-9", "c9", "Cashier Nine", "cashier", "")
	form := elevatedCreateForm()
	form.Set("override_pin", "7391")
	wantUsersOK(t, postForm(mux, "/api/users", form, &auth.User{ID: "c-9", Role: "cashier"}))
	// A refused attempt too (wrong PIN is caught on the replica, so use the
	// main directly with a distinct wrong PIN).
	_ = postSyncUserApplyTLS(main.mux, `{"op":"set_active","user_id":"c-9","active":false,"actor_id":"adm-1","actor_pin":"905124"}`, syncUsersBearer)
	out := buf.String()
	if !strings.Contains(out, "refused (operator_proof_invalid)") {
		t.Fatalf("log capture did not see the refusal:\n%s", out)
	}
	if secret := loggedSecret(out, "7391", "905124", "actor_pin"); secret != "" {
		t.Fatalf("log output leaks %q:\n%s", secret, out)
	}
}

// loggedSecret returns the first of secrets that out contains outside of random
// ids, "" for none.
func loggedSecret(out string, secrets ...string) string {
	out = uuidPattern.ReplaceAllString(out, "<id>")
	for _, s := range secrets {
		if strings.Contains(out, s) {
			return s
		}
	}
	return ""
}

// A till or user id is random hex and can hold the digits of a PIN by chance
// (seen in CI: ...-fd739105fd06 and the PIN 7391). That is no leak.
func TestLoggedSecretIgnoresRandomIDs(t *testing.T) {
	const line = "sync users: created user 3e48d32e-9c1d-42f7-b168-de37b8ff9daa from dae470f0-dad1-4748-9c1b-fd739105fd06"
	if got := loggedSecret(line, "7391"); got != "" {
		t.Errorf("a random id counts as a leaked %q", got)
	}
	for _, leak := range []string{line + " pin 7391", line + ` {"override_pin":"7391"}`, "x7391y"} {
		if loggedSecret(leak, "7391") != "7391" {
			t.Errorf("not seen: %s", leak)
		}
	}
}

// A session operator who is not elevated has no PIN to send: over pinned TLS
// the main till answers operator_proof_required and (ut-docs#7902) the till
// opens the PIN dialog instead of telling them to use the main till.
func TestUserWriteThrough_SessionOperatorWithoutPINGetsPINPrompt_7416(t *testing.T) {
	main, rec, plain := pinnedProofMain(t)
	mux, _ := newUserSyncReplica(t, main, plain)
	resp := postForm(mux, "/api/users", url.Values{"username": {"rana"}, "display_name": {"Rana"}, "role": {"cashier"}}, &admin1)
	wantProofPrompt(t, resp, "")
	if body, _ := rec.last(t); strings.Contains(body, "actor_pin") {
		t.Fatalf("a PIN-less request carried actor_pin: %s", body)
	}
	if taken, _ := data.NewAuthRepo(main.dp.Db).UsernameTaken(t.Context(), "rana"); taken {
		t.Fatal("refused create landed")
	}
}
