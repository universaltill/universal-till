package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Additional-till side of ut-docs#7417: with the mirrored
// users.apply_pin_recheck on, a pinned till with the main till's directive
// key seals the new PIN and sends pin_sealed next to pin_hash.

// reqLog keeps method, path and body of every request the main till saw and
// lets a test intercept one.
type reqLog struct {
	mu      sync.Mutex
	entries []reqEntry
	// intercept, when set, may answer a request itself (true = handled).
	intercept func(w http.ResponseWriter, r *http.Request, n int) bool
}

type reqEntry struct {
	method, path, body string
	tls                bool
}

func (l *reqLog) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := new(strings.Builder)
		if r.Body != nil {
			buf := make([]byte, 4096)
			for {
				n, err := r.Body.Read(buf)
				raw.Write(buf[:n])
				if err != nil {
					break
				}
			}
		}
		r.Body = http.NoBody
		if raw.Len() > 0 {
			r.Body = nopCloser{strings.NewReader(raw.String())}
		}
		l.mu.Lock()
		l.entries = append(l.entries, reqEntry{r.Method, r.URL.Path, raw.String(), r.TLS != nil})
		n := 0
		for _, e := range l.entries {
			if e.method == r.Method && e.path == r.URL.Path {
				n++
			}
		}
		l.mu.Unlock()
		if l.intercept != nil && l.intercept(w, r, n) {
			return
		}
		h.ServeHTTP(w, r)
	})
}

type nopCloser struct{ *strings.Reader }

func (nopCloser) Close() error { return nil }

func (l *reqLog) count(method, path string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, e := range l.entries {
		if e.method == method && e.path == path {
			n++
		}
	}
	return n
}

func (l *reqLog) bodies(method, path string) []reqEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []reqEntry
	for _, e := range l.entries {
		if e.method == method && e.path == path {
			out = append(out, e)
		}
	}
	return out
}

const (
	keyPath   = "/api/sync/directive-key"
	applyPath = "/api/sync/users/apply"
)

type sealMain struct {
	*userSyncMain
	log    *reqLog
	keys   *directivekey.Store
	tillID string
}

// newSealMain is a real main till with the key endpoint and the apply
// endpoint, behind pinned TLS (pinned=true, peer source set) or plain HTTP.
// recheck sets users.apply_pin_recheck on the MAIN till.
func newSealMain(t *testing.T, pinned, recheck bool) (*sealMain, string) {
	t.Helper()
	m := &userSyncMain{}
	m.mux, m.dp = newSyncUsersTestDeps(t)
	keys := useDirectiveKeyStore(t)
	registerSyncDirectiveKey(m.mux, m.dp)
	if recheck {
		if err := m.dp.Settings.Set(t.Context(), common.KeyUserApplyPINRecheck, "true"); err != nil {
			t.Fatal(err)
		}
	}
	tills, err := data.NewTillsRepo(m.dp.Db).ListTills(t.Context())
	if err != nil || len(tills) != 1 {
		t.Fatalf("tills: %v %v", tills, err)
	}
	log := &reqLog{}
	var base string
	if pinned {
		m.srv = httptest.NewTLSServer(log.wrap(m.mux))
		base = "http://" + m.srv.Listener.Addr().String()
		pin := lantls.PinOf(m.srv.Certificate())
		t.Cleanup(lantls.SetPeerSource(func(context.Context) (lantls.PeerTarget, error) {
			return lantls.PeerTarget{PrimaryURL: base, Pin: pin}, nil
		}))
	} else {
		m.srv = httptest.NewServer(log.wrap(m.mux))
		base = m.srv.URL
	}
	t.Cleanup(m.srv.Close)
	lanPINKeys.drop()
	t.Cleanup(lanPINKeys.drop)
	return &sealMain{userSyncMain: m, log: log, keys: keys, tillID: tills[0].ID}, base
}

// newSealReplica is the additional till: switch mirrored, sync.till_id the
// main till's id for it.
func newSealReplica(t *testing.T, sm *sealMain, base string, recheck bool) (*http.ServeMux, *common.Deps) {
	t.Helper()
	mux, dp := newUserSyncReplica(t, sm.userSyncMain, base)
	if err := dp.Settings.Set(t.Context(), "sync.till_id", sm.tillID); err != nil {
		t.Fatal(err)
	}
	if recheck {
		if err := dp.Settings.Set(t.Context(), common.KeyUserApplyPINRecheck, "true"); err != nil {
			t.Fatal(err)
		}
	}
	return mux, dp
}

type sentApply struct {
	PinHash   string `json:"pin_hash"`
	PinSealed string `json:"pin_sealed"`
	UserID    string `json:"user_id"`
}

func lastApply(t *testing.T, sm *sealMain) (sentApply, reqEntry) {
	t.Helper()
	es := sm.log.bodies(http.MethodPost, applyPath)
	if len(es) == 0 {
		t.Fatal("the main till saw no apply")
	}
	e := es[len(es)-1]
	var s sentApply
	if err := json.Unmarshal([]byte(e.body), &s); err != nil {
		t.Fatal(err)
	}
	return s, e
}

func seedSealUsers(t *testing.T, sm *sealMain, dp *common.Deps) {
	t.Helper()
	seedBoth(t, sm.userSyncMain, dp, "b-1", "ben", "Ben", "cashier", mustHashPIN("2468"))
}

func TestWriteThroughPIN_SwitchOn_SendsPinSealed_OverTLS(t *testing.T) {
	sm, base := newSealMain(t, true, true)
	mux, dp := newSealReplica(t, sm, base, true)
	seedSealUsers(t, sm, dp)

	wantUsersOK(t, postForm(mux, "/api/users/b-1/pin", url.Values{"pin": {"8642"}}, &admin1))

	got, e := lastApply(t, sm)
	if !e.tls {
		t.Fatal("sealed apply travelled over plain HTTP")
	}
	if got.PinSealed == "" {
		t.Fatal("no pin_sealed sent with the switch on")
	}
	if strings.Contains(e.body, "8642") {
		t.Fatal("the plaintext PIN is in the request body")
	}
	// Opens with the main till's key for (this till's id, set_pin, user).
	pt, err := sm.keys.OpenSealed(got.PinSealed, directivekey.LANPINInfo, directivekey.LANPINAAD("till-id-from-bearer", "set_pin", "b-1"))
	if err == nil {
		t.Fatalf("opened with a wrong till id: %q", pt)
	}
	pt, err = sm.keys.OpenSealed(got.PinSealed, directivekey.LANPINInfo, directivekey.LANPINAAD(sm.tillID, "set_pin", "b-1"))
	if err != nil || string(pt) != "8642" || !auth.VerifyPIN(string(pt), got.PinHash) {
		t.Fatalf("seal does not open to the PIN of pin_hash: %q %v", pt, err)
	}
	if !auth.VerifyPIN("8642", mustGetUser(t, sm.dp, "b-1").PinHash) {
		t.Fatal("PIN did not land on the main till")
	}
}

func TestWriteThroughPIN_SwitchOff_NoKeyFetch_NoPinSealed(t *testing.T) {
	sm, base := newSealMain(t, true, false)
	mux, dp := newSealReplica(t, sm, base, false)
	seedSealUsers(t, sm, dp)

	wantUsersOK(t, postForm(mux, "/api/users/b-1/pin", url.Values{"pin": {"8642"}}, &admin1))

	if n := sm.log.count(http.MethodGet, keyPath); n != 0 {
		t.Fatalf("key fetched %d times with the switch off", n)
	}
	got, _ := lastApply(t, sm)
	if got.PinSealed != "" {
		t.Fatal("pin_sealed sent with the switch off")
	}
}

func TestWriteThroughPIN_OldMain404_FallsBackToHashOnly(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusUnauthorized} {
		sm, base := newSealMain(t, true, true)
		sm.log.intercept = func(w http.ResponseWriter, r *http.Request, n int) bool {
			if r.URL.Path == keyPath {
				http.Error(w, "nope", status)
				return true
			}
			return false
		}
		mux, dp := newSealReplica(t, sm, base, true)
		seedSealUsers(t, sm, dp)
		wantUsersOK(t, postForm(mux, "/api/users/b-1/pin", url.Values{"pin": {"8642"}}, &admin1))
		got, _ := lastApply(t, sm)
		if got.PinSealed != "" || got.PinHash == "" {
			t.Fatalf("status %d: want hash-only, got %+v", status, got)
		}
		if !auth.VerifyPIN("8642", mustGetUser(t, sm.dp, "b-1").PinHash) {
			t.Fatalf("status %d: hash-only fallback did not apply", status)
		}
	}
}

func TestWriteThroughPIN_NotPinned_NoSeal_NoFetch(t *testing.T) {
	sm, base := newSealMain(t, false, true)
	mux, dp := newSealReplica(t, sm, base, true)
	seedSealUsers(t, sm, dp)
	wantUsersOK(t, postForm(mux, "/api/users/b-1/pin", url.Values{"pin": {"8642"}}, &admin1))
	if n := sm.log.count(http.MethodGet, keyPath); n != 0 {
		t.Fatalf("key fetched %d times over an unpinned link", n)
	}
	if got, _ := lastApply(t, sm); got.PinSealed != "" {
		t.Fatal("pin_sealed sent over an unpinned link")
	}
}

func TestWriteThroughPIN_KeyUnknown_RefetchesOnceAndRetries(t *testing.T) {
	sm, base := newSealMain(t, true, true)
	sm.log.intercept = func(w http.ResponseWriter, r *http.Request, n int) bool {
		if r.Method == http.MethodPost && r.URL.Path == applyPath && n == 1 {
			// The main till's key changed: the first seal cannot open.
			_ = os.Remove(sm.keys.Path())
			writeSyncUserError(w, http.StatusConflict, "pin_key_unknown", "x")
			return true
		}
		return false
	}
	mux, dp := newSealReplica(t, sm, base, true)
	seedSealUsers(t, sm, dp)
	wantUsersOK(t, postForm(mux, "/api/users/b-1/pin", url.Values{"pin": {"8642"}}, &admin1))
	if g, p := sm.log.count(http.MethodGet, keyPath), sm.log.count(http.MethodPost, applyPath); g != 2 || p != 2 {
		t.Fatalf("GETs = %d, POSTs = %d, want 2 and 2", g, p)
	}
	if !auth.VerifyPIN("8642", mustGetUser(t, sm.dp, "b-1").PinHash) {
		t.Fatal("retry did not land")
	}
}

func TestWriteThroughPIN_KeyUnknownTwice_MainTillUnreachable(t *testing.T) {
	sm, base := newSealMain(t, true, true)
	sm.log.intercept = func(w http.ResponseWriter, r *http.Request, n int) bool {
		if r.Method == http.MethodPost && r.URL.Path == applyPath {
			writeSyncUserError(w, http.StatusConflict, "pin_key_unknown", "x")
			return true
		}
		return false
	}
	mux, dp := newSealReplica(t, sm, base, true)
	seedSealUsers(t, sm, dp)
	before := mustGetUser(t, dp, "b-1").PinHash
	wantUsersRefused(t, postForm(mux, "/api/users/b-1/pin", url.Values{"pin": {"8642"}}, &admin1), "users.error.main_till_unreachable")
	if g, p := sm.log.count(http.MethodGet, keyPath), sm.log.count(http.MethodPost, applyPath); g != 2 || p != 2 {
		t.Fatalf("GETs = %d, POSTs = %d, want 2 and 2 (one retry, no loop)", g, p)
	}
	if mustGetUser(t, dp, "b-1").PinHash != before {
		t.Fatal("a refused change wrote locally")
	}
}

// AC1/AC2 and R6: the replica's mirror is stale (it lacks a-1's PIN), so its
// own check passes; the MAIN till refuses.
func TestPINRecheck_StaleMirror_MainRefuses(t *testing.T) {
	sm, base := newSealMain(t, true, true)
	mux, dp := newSealReplica(t, sm, base, true)
	seedSealUsers(t, sm, dp)
	// a-1 holds 4321 on the main till; the replica has not pulled it yet.
	insertTestUserWithPIN(t, sm.dp.Db, "a-1", "ann", "Ann", "cashier", mustHashPIN("4321"))
	insertTestUserWithPIN(t, dp.Db, "a-1", "ann", "Ann", "cashier", "")

	before := mustGetUser(t, sm.dp, "b-1").PinHash
	localBefore := mustGetUser(t, dp, "b-1").PinHash
	wantUsersRefused(t, postForm(mux, "/api/users/b-1/pin", url.Values{"pin": {"4321"}}, &admin1), "users.error.pin_taken")
	if n := sm.log.count(http.MethodPost, applyPath); n != 1 {
		t.Fatalf("main saw %d applies: the replica's own check refused instead of the main till", n)
	}
	if mustGetUser(t, sm.dp, "b-1").PinHash != before || mustGetUser(t, dp, "b-1").PinHash != localBefore {
		t.Fatal("a refused clash changed a hash")
	}

	// Own-PIN change: /api/pin/change redirects with the same key.
	ben := auth.User{ID: "b-1", Role: "cashier"}
	rec := postForm(mux, "/api/pin/change", url.Values{"current_pin": {"2468"}, "new_pin": {"4321"}, "new_pin2": {"4321"}}, &ben)
	if rec.Header().Get("Location") != "/pin?err=users.error.pin_taken" {
		t.Fatalf("own PIN change Location = %q", rec.Header().Get("Location"))
	}
	if mustGetUser(t, sm.dp, "b-1").PinHash != before {
		t.Fatal("own PIN change clash changed the main till's hash")
	}
}

func TestWriteThroughPIN_OwnPINChange_SendsPinSealed(t *testing.T) {
	sm, base := newSealMain(t, true, true)
	mux, dp := newSealReplica(t, sm, base, true)
	seedSealUsers(t, sm, dp)
	ben := auth.User{ID: "b-1", Role: "cashier"}
	rec := postForm(mux, "/api/pin/change", url.Values{"current_pin": {"2468"}, "new_pin": {"8642"}, "new_pin2": {"8642"}}, &ben)
	if rec.Header().Get("Location") != "/login" {
		t.Fatalf("Location = %q", rec.Header().Get("Location"))
	}
	if got, _ := lastApply(t, sm); got.PinSealed == "" {
		t.Fatal("own PIN change sent no pin_sealed")
	}
	if !auth.VerifyPIN("8642", mustGetUser(t, sm.dp, "b-1").PinHash) {
		t.Fatal("own PIN change did not land")
	}
}

func TestWriteThroughPIN_TLSRequired_NeverPlainHTTP(t *testing.T) {
	sm, base := newSealMain(t, true, true)
	pin := lantls.PinOf(sm.srv.Certificate())
	var mu sync.Mutex
	dropped := false
	t.Cleanup(lantls.SetPeerSource(func(context.Context) (lantls.PeerTarget, error) {
		mu.Lock()
		defer mu.Unlock()
		if dropped {
			return lantls.PeerTarget{PrimaryURL: base}, nil // the pin is gone
		}
		return lantls.PeerTarget{PrimaryURL: base, Pin: pin}, nil
	}))
	// The pin disappears right after the key was served.
	sm.log.intercept = func(w http.ResponseWriter, r *http.Request, n int) bool {
		if r.URL.Path == keyPath {
			sm.mux.ServeHTTP(w, r)
			mu.Lock()
			dropped = true
			mu.Unlock()
			return true
		}
		return false
	}
	mux, dp := newSealReplica(t, sm, base, true)
	seedSealUsers(t, sm, dp)
	wantUsersRefused(t, postForm(mux, "/api/users/b-1/pin", url.Values{"pin": {"8642"}}, &admin1), "users.error.main_till_tls_required")
	if n := sm.log.count(http.MethodPost, applyPath); n != 0 {
		t.Fatalf("%d applies reached the main till after the pin was dropped", n)
	}
}

// Secrecy: neither the PIN nor any part of a seal reaches a log line, an
// audit row or an error body, on either till, across success, clash,
// mismatch, key_unknown and invalid.
func TestPINRecheck_PlaintextAndSealNeverLogged(t *testing.T) {
	const pin = "739154"
	var buf lockedBuffer
	t.Cleanup(logging.CaptureForTest(&buf))
	sm, base := newSealMain(t, true, true)
	mux, dp := newSealReplica(t, sm, base, true)
	seedSealUsers(t, sm, dp)
	insertTestUserWithPIN(t, sm.dp.Db, "a-1", "ann", "Ann", "cashier", mustHashPIN(pin))
	insertTestUserWithPIN(t, dp.Db, "a-1", "ann", "Ann", "cashier", "")
	insertTestUserWithPIN(t, sm.dp.Db, "c-1", "cat", "Cat", "cashier", mustHashPIN("1357"))

	var bodies []string
	collect := func(s string) { bodies = append(bodies, s) }

	// Clash through the replica (the main refuses).
	collect(postForm(mux, "/api/users/b-1/pin", url.Values{"pin": {pin}}, &admin1).Body.String())
	// Success: another PIN, then the main till's own copy of it.
	collect(postForm(mux, "/api/users/b-1/pin", url.Values{"pin": {"862417"}}, &admin1).Body.String())

	// Direct to the main till: mismatch, key unknown (AAD), invalid, clash.
	f := &recheckFixture{mux: sm.mux, dp: sm.dp, keys: sm.keys, tillID: sm.tillID}
	seals := []string{
		f.seal(t, sm.tillID, "set_pin", "c-1", pin),
		f.seal(t, sm.tillID, "set_pin", "b-1", pin),
		f.seal(t, "other-till", "set_pin", "c-1", pin),
	}
	collect(f.setPIN(t, "c-1", "111222", seals[0]).Body.String()) // mismatch
	collect(f.setPIN(t, "c-1", pin, seals[2]).Body.String())      // key unknown
	collect(f.setPIN(t, "c-1", pin, "garbage."+pin).Body.String())
	collect(f.setPIN(t, "c-1", pin, seals[0]).Body.String()) // clash with a-1

	// Everything the replica sent to the main till.
	for _, e := range sm.log.bodies(http.MethodPost, applyPath) {
		if s := (sentApply{}); json.Unmarshal([]byte(e.body), &s) == nil && s.PinSealed != "" {
			seals = append(seals, s.PinSealed)
		}
	}

	var haystack []string
	haystack = append(haystack, buf.String())
	haystack = append(haystack, bodies...)
	for _, db := range []*common.Deps{sm.dp, dp} {
		rows, err := db.Db.Query(`SELECT COALESCE(action,'') || ' ' || COALESCE(data_json,'') FROM audit_log`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			haystack = append(haystack, s)
		}
		rows.Close()
	}
	var needles []string
	needles = append(needles, pin, "862417")
	for _, s := range seals {
		needles = append(needles, s)
		for _, part := range strings.Split(s, ".")[2:] {
			if len(part) > 8 {
				needles = append(needles, part)
			}
		}
	}
	for _, h := range haystack {
		for _, n := range needles {
			if strings.Contains(h, n) {
				t.Fatalf("%q leaked into %q", n, h)
			}
		}
	}
	if !strings.Contains(buf.String(), "refused (pin_taken)") {
		t.Fatalf("log capture did not see the refusal line:\n%s", buf.String())
	}
}
