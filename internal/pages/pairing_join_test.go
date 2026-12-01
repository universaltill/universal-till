package pages

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	appdb "github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// registerPairingJoinAPIT registers the pairing join API on a context the
// test cancels and joins at cleanup: a leaked watch hangs the test, loudly.
func registerPairingJoinAPIT(t *testing.T, mux *http.ServeMux, d *common.Deps) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	registerPairingJoinAPI(mux, d, ctx, &wg)
	t.Cleanup(func() { cancel(); wg.Wait() })
}

// --- registerPairingJoinAPI: the replica-side "select a discovered primary
// -> pair" flow (ADR-0033 part 3/3, ut-docs#185). ---

func postPairStart(t *testing.T, mux *http.ServeMux, baseURL, tillID, name string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"base_url": {baseURL}, "till_id": {tillID}, "name": {name}}
	req := httptest.NewRequest(http.MethodPost, "/api/sync/pair-start", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func getPairStatus(t *testing.T, mux *http.ServeMux) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/sync/pair-status", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestPairStart_RequiresManager(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	replica, _ := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)

	rec := postPairStart(t, rmux, "http://example.invalid", "primary-till-1", "Till 2")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without a manager session, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPairStart_SendsRequestAndShowsIndependentlyDerivedCode(t *testing.T) {
	t.Setenv("UT_AUTH", "off")

	// Real primary serving the pairing backend (#184).
	primary, _ := newSyncDepsWithPath(t, "primary.db")
	psvc := auth.NewService(primary.Db)
	pmux := http.NewServeMux()
	ptokens := registerSyncAPI(pmux, primary)
	registerPairingAPI(pmux, primary, psvc, ptokens)
	srv := httptest.NewServer(pmux)
	t.Cleanup(srv.Close)

	primaryTillID, err := discovery.TillID(t.Context(), data.NewSettingsRepo(primary.Db))
	if err != nil {
		t.Fatalf("discovery.TillID: %v", err)
	}

	// Replica driving POST /api/sync/pair-start against the real primary.
	replica, _ := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)

	rec := postPairStart(t, rmux, srv.URL, primaryTillID, "Bar Till")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 starting a pair request, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	// The primary must actually have a pending request now.
	preq := httptest.NewRequest(http.MethodGet, "/api/sync/pair-requests", nil)
	prec := httptest.NewRecorder()
	pmux.ServeHTTP(prec, preq)
	var pout struct {
		Data struct {
			Pending []struct {
				VerificationCode string `json:"verification_code"`
			} `json:"pending"`
		} `json:"data"`
	}
	if err := json.Unmarshal(prec.Body.Bytes(), &pout); err != nil {
		t.Fatal(err)
	}
	if len(pout.Data.Pending) != 1 {
		t.Fatalf("expected exactly one pending request on the primary, got %+v", pout.Data.Pending)
	}

	// The replica's own rendered waiting screen must show the SAME code,
	// independently computed — not echoed by the primary (the primary's
	// pair-request response never even carries the primary's derivation).
	wantCode := pout.Data.Pending[0].VerificationCode
	if !strings.Contains(body, wantCode) {
		t.Fatalf("expected the replica's waiting screen to show verification code %q, got body: %s", wantCode, body)
	}
}

func TestPairStart_SurfacesUnreachablePrimary(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	replica, _ := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)

	rec := postPairStart(t, rmux, "http://127.0.0.1:1", "some-till-id", "Bar Till")
	// Always 200 — htmx (vendored 1.9.12 here) does not swap non-2xx
	// responses by default, so a non-200 render would be invisible to the
	// manager. The failure is encoded in the body as the "error" state
	// instead.
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 (error encoded in the body, not the status) when the primary is unreachable, got %d: %s", rec.Code, rec.Body.String())
	}
	// ut-docs#1544: this used to assert raw English prose; the message is
	// now translated via httpx.T with the network error's text substituted
	// into the %s placeholder, so only the static (translated) prefix is
	// checked here, not the OS-dependent connection-refused text after it.
	wantPrefix := strings.SplitN(httpx.T("en", "tills.pairing.error.unreachable"), "%s", 2)[0]
	if !strings.Contains(rec.Body.String(), wantPrefix) {
		t.Fatalf("expected the rendered error state naming the failure (prefix %q), got: %s", wantPrefix, rec.Body.String())
	}
	// ut-docs#1540 review: a pair-start failure must NOT self-poll. This
	// branch returns before rp.set(), so there is no active attempt for the
	// poll to read — it would render the "idle" view and silently replace
	// this diagnosis with "No pairing attempt in progress." 15s later (or
	// resurrect an EARLIER attempt's stale waiting screen and verification
	// code). The retry re-renders this div directly anyway: the "Request to
	// pair" button posts with hx-target on the status host. Only
	// pairStatusHandler's errors, which do carry active state, keep polling
	// (TestPairStatus_ErrorStateKeepsPollingAndKeepsItsMessage).
	if strings.Contains(rec.Body.String(), "hx-trigger") {
		t.Fatal("a pair-start error must not poll: the poll would replace this message with the idle view")
	}
}

// TestPairStart_SurfacesUnreachablePrimary_MultiLocale is ut-docs#1612's
// fix: TestPairStart_SurfacesUnreachablePrimary above only ever drove
// pairStartHandler with the default "en" locale, so nothing proved the
// httpx.ResolveLocale/httpx.T threading it actually has (confirmed by code
// reading in the ut-docs#1544 review) renders translated for a non-English
// operator — a regression that hardcoded the English string again in this
// branch would slip past every existing test. Mirrors
// TestFriendlyJoinError_TranslatesEachKind's locale loop, driven via
// ?lang= the same way pairStartHandler's own httpx.ResolveLocale reads it.
func TestPairStart_SurfacesUnreachablePrimary_MultiLocale(t *testing.T) {
	for _, locale := range []string{"en", "ar", "fa", "tr"} {
		t.Run(locale, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			replica, _ := newSyncDepsWithPath(t, "replica.db")
			rmux := http.NewServeMux()
			registerPairingJoinAPIT(t, rmux, replica)

			wantPrefix := strings.SplitN(httpx.T(locale, "tills.pairing.error.unreachable"), "%s", 2)[0]
			if wantPrefix == "tills.pairing.error.unreachable" {
				t.Fatalf("locale %q has no translation for tills.pairing.error.unreachable (httpx.T fell back to the key itself)", locale)
			}

			form := url.Values{"base_url": {"http://127.0.0.1:1"}, "till_id": {"some-till-id"}, "name": {"Bar Till"}}
			req := httptest.NewRequest(http.MethodPost, "/api/sync/pair-start?lang="+locale, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			rmux.ServeHTTP(rec, req)

			// Same reasoning as TestPairStart_SurfacesUnreachablePrimary: always
			// 200, the failure is encoded in the body, not the status.
			if rec.Code != http.StatusOK {
				t.Fatalf("locale=%q: expected 200 (error encoded in the body, not the status), got %d: %s", locale, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), wantPrefix) {
				t.Fatalf("locale=%q: expected the rendered error state naming the failure (prefix %q), got: %s", locale, wantPrefix, rec.Body.String())
			}
		})
	}
}

// TestPairStart_RejectsInvalidBaseURL guards the base_url validation added
// after independent review flagged it as unvalidated external input
// (base_url originates from an untrusted LAN mDNS responder — CLAUDE.md:
// "validate all external input").
func TestPairStart_RejectsInvalidBaseURL(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	replica, _ := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)

	for _, bad := range []string{"javascript:alert(1)", "not a url", "ftp://example.com"} {
		rec := postPairStart(t, rmux, bad, "some-till-id", "Bar Till")
		if rec.Code != http.StatusOK {
			t.Fatalf("base_url=%q: expected 200 (error encoded in body), got %d", bad, rec.Code)
		}
		// ut-docs#1544: was a raw English literal, now translated. Compare
		// against the unescaped body — html/template renders the message's
		// apostrophe as &#39; (same reasoning as the name_required case
		// below), so the raw httpx.T() string never matches the escaped
		// HTML output directly.
		want := httpx.T("en", "tills.pairing.error.invalid_address")
		if !strings.Contains(html.UnescapeString(rec.Body.String()), want) {
			t.Fatalf("base_url=%q: expected the rendered validation-error state %q, got: %s", bad, want, rec.Body.String())
		}
	}
}

// TestPairStart_MissingNameRendersTranslatedFieldSpecificMessage guards
// ut-docs#1540's server-side half of the required-name fix: a blank name
// must render the field the operator actually sees on screen ("This
// till's name"), translated — never the raw base_url/till_id/name JSON
// keys this handler reads its form values into (the pre-fix message named
// none of those on any visible field, which is what turned a one-field
// typo into "pairing is broken"). The client-side `required` +
// reportValidity() check added alongside this makes the path below hard
// to reach from the real UI — this is the defense-in-depth path (JS
// disabled, or a direct POST).
func TestPairStart_MissingNameRendersTranslatedFieldSpecificMessage(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	replica, _ := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)

	rec := postPairStart(t, rmux, "http://primary.example", "some-till-id", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 (error encoded in body), got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "base_url") || strings.Contains(body, "till_id") {
		t.Fatalf("expected the message to name the visible field, not a JSON key, got: %s", body)
	}
	// html/template escapes the apostrophe in "till's" as &#39; on render,
	// so compare against the unescaped rendered body rather than the raw
	// httpx.T() string (which would never match the escaped HTML output).
	want := httpx.T("en", "tills.pairing.error.name_required")
	if !strings.Contains(html.UnescapeString(body), want) {
		t.Fatalf("expected the translated name_required message %q, got: %s", want, body)
	}
	// Same as the unreachable-primary case above: no active attempt behind
	// this render, so it must stay terminal — otherwise the poll swaps this
	// exact message out for "No pairing attempt in progress." after 15s,
	// which is the defect this card was opened to remove.
	if strings.Contains(body, "hx-trigger") {
		t.Fatal("missing-name error state must not poll: the poll would erase the message")
	}
}

func TestPairStatus_NoActiveAttemptRendersSafely(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	replica, _ := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)

	rec := getPairStatus(t, rmux)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 even with no active pairing attempt, got %d: %s", rec.Code, rec.Body.String())
	}
	// Checking only the status code can't tell "safely renders nothing" apart
	// from "renders a bogus waiting state that polls forever" — both are 200.
	// A no-active-attempt render must not carry the self-polling trigger.
	if strings.Contains(rec.Body.String(), "hx-trigger") {
		t.Fatal("no active attempt must not render a polling state")
	}
}

// TestPairStatus_ErrorStateKeepsPollingAndKeepsItsMessage covers the half
// of ut-docs#1540's defect #2 that survived review: an error raised by
// pairStatusHandler DOES have an active attempt behind it, so its render
// keeps the self-poll — every tick re-renders the SAME stored errMsg (the
// message is never lost, unlike a pair-start error, which has no state to
// re-read), and a fresh attempt started from another tab or device against
// this till's single replicaPairing can still reach this screen.
func TestPairStatus_ErrorStateKeepsPollingAndKeepsItsMessage(t *testing.T) {
	t.Setenv("UT_AUTH", "off")

	// Stub primary: accepts the pair-request, then answers the status poll
	// with a 500 the replica can only report as an error.
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/sync/pair-request" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"req-1"},"error":null}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(primary.Close)

	replica, _ := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)

	if rec := postPairStart(t, rmux, primary.URL, "primary-till-1", "Bar Till"); rec.Code != http.StatusOK {
		t.Fatalf("pair-start: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// ut-docs#1544: this stub answers with a plain 500 (no body), which
	// pairStatusHandler renders via the WITH-status-suffix key — was a raw
	// English literal, now translated with resp.Status substituted in; only
	// the static prefix is checked, not the exact "500 ..." status text.
	wantPrefix := strings.SplitN(httpx.T("en", "tills.pairing.error.unexpected_response_status"), "%s", 2)[0]

	rec := getPairStatus(t, rmux)
	body := rec.Body.String()
	if !strings.Contains(body, wantPrefix) {
		t.Fatalf("expected the error state naming the failure (prefix %q), got: %s", wantPrefix, body)
	}
	if !strings.Contains(body, `hx-trigger="every 15s"`) {
		t.Fatalf("a pair-status error has active state behind it and must keep polling, got: %s", body)
	}

	// The next tick must not degrade: same message, still polling.
	again := getPairStatus(t, rmux).Body.String()
	if !strings.Contains(again, wantPrefix) {
		t.Fatalf("the re-poll must re-render the stored message, not lose it, got: %s", again)
	}
	if !strings.Contains(again, `hx-trigger="every 15s"`) {
		t.Fatalf("the re-poll must stay polling, got: %s", again)
	}
}

// TestPairStatus_FullFlow_CompletesJoinAndStagesRestore is the actual
// end-to-end path this card exists to build: discover -> pair-start ->
// primary manager approves -> replica polls pair-status -> completeJoin
// stages a restore + identity, exactly like the QR flow already does.
func TestPairStatus_FullFlow_CompletesJoinAndStagesRestore(t *testing.T) {
	t.Setenv("UT_AUTH", "off")

	primary, _ := newSyncDepsWithPath(t, "primary.db")
	if err := primary.Settings.Set(t.Context(), "store.name", "Corner Shop"); err != nil {
		t.Fatalf("set store name: %v", err)
	}
	psvc := auth.NewService(primary.Db)
	pmux := http.NewServeMux()
	ptokens := registerSyncAPI(pmux, primary)
	registerPairingAPI(pmux, primary, psvc, ptokens)
	srv := httptest.NewServer(pmux)
	t.Cleanup(srv.Close)

	primaryTillID, err := discovery.TillID(t.Context(), data.NewSettingsRepo(primary.Db))
	if err != nil {
		t.Fatalf("discovery.TillID: %v", err)
	}

	replica, replicaPath := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)

	rec := postPairStart(t, rmux, srv.URL, primaryTillID, "Bar Till")
	if rec.Code != http.StatusOK {
		t.Fatalf("pair-start: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Still waiting: the primary hasn't approved yet.
	rec = getPairStatus(t, rmux)
	if rec.Code != http.StatusOK {
		t.Fatalf("pair-status (waiting): expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if appdb.PendingRestore(replicaPath) {
		t.Fatal("must not stage a restore before the primary approves")
	}

	// The manager approves on the primary.
	preq := httptest.NewRequest(http.MethodGet, "/api/sync/pair-requests", nil)
	prec := httptest.NewRecorder()
	pmux.ServeHTTP(prec, preq)
	var pout struct {
		Data struct {
			Pending []struct {
				ID string `json:"id"`
			} `json:"pending"`
		} `json:"data"`
	}
	if err := json.Unmarshal(prec.Body.Bytes(), &pout); err != nil {
		t.Fatal(err)
	}
	if len(pout.Data.Pending) != 1 {
		t.Fatalf("expected one pending request, got %+v", pout.Data.Pending)
	}
	arec := httptest.NewRecorder()
	areq := httptest.NewRequest(http.MethodPost, "/api/sync/pair-requests/"+pout.Data.Pending[0].ID+"/approve", nil)
	pmux.ServeHTTP(arec, areq)
	if arec.Code != http.StatusOK {
		t.Fatalf("approve: expected 200, got %d: %s", arec.Code, arec.Body.String())
	}

	// Now the replica's poll must retrieve the token and complete the join.
	rec = getPairStatus(t, rmux)
	if rec.Code != http.StatusOK {
		t.Fatalf("pair-status (joined): expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Corner Shop") {
		t.Fatalf("expected the primary's shop name in the joined state, got body: %s", rec.Body.String())
	}
	if !appdb.PendingRestore(replicaPath) {
		t.Fatal("expected a staged restore-pending.db after the replica completes the join")
	}

	// Idempotent: a subsequent poll doesn't error or re-attempt the join.
	rec = getPairStatus(t, rmux)
	if rec.Code != http.StatusOK {
		t.Fatalf("pair-status (re-poll after joined): expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPairStatus_TreatsPrimary404AsStillWaiting(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	stub := http.NewServeMux()
	stub.HandleFunc("POST /api/sync/pair-request", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"pending-1"},"error":null}`))
	})
	stub.HandleFunc("GET /api/sync/pair-requests/pending-1", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)

	replica, _ := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)

	rec := postPairStart(t, rmux, srv.URL, "stub-till-id", "Bar Till")
	if rec.Code != http.StatusOK {
		t.Fatalf("pair-start: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = getPairStatus(t, rmux)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 404-from-primary to render as a normal 200 'still waiting' state, got %d: %s", rec.Code, rec.Body.String())
	}
	// Both the "waiting" and "error" states return 200 (see pairWaitView) —
	// checking only the status code can't tell them apart, so a regression
	// that mis-routed 404 into the error branch would slip past. The
	// self-polling hx-trigger only appears in the "waiting" render.
	if !strings.Contains(rec.Body.String(), `hx-trigger="every 15s"`) {
		t.Fatalf("expected the 'waiting' state (with its polling trigger), got a different state: %s", rec.Body.String())
	}
}

func TestPairStatus_TreatsPrimary429AsStillWaiting(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	stub := http.NewServeMux()
	stub.HandleFunc("POST /api/sync/pair-request", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"pending-1"},"error":null}`))
	})
	stub.HandleFunc("GET /api/sync/pair-requests/pending-1", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	})
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)

	replica, _ := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)

	rec := postPairStart(t, rmux, srv.URL, "stub-till-id", "Bar Till")
	if rec.Code != http.StatusOK {
		t.Fatalf("pair-start: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = getPairStatus(t, rmux)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 429-from-primary to render as a normal 200 'still waiting' state (shared rate limiter, not fatal), got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `hx-trigger="every 15s"`) {
		t.Fatalf("expected the 'waiting' state (with its polling trigger), got a different state: %s", rec.Body.String())
	}
}

// TestPairStatus_ExpiresAfterTTL confirms the replica gives up client-side
// after the same TTL the primary's own pending row uses, rather than
// polling forever on a request that will never resolve (denied and expired
// are indistinguishable from this endpoint alone, per ADR-0033 §4).
// pairingJoinNow is overridden (same seam style as discoveryBrowse/mdnsQuery
// elsewhere in this codebase) so the test doesn't have to sleep 10 minutes.
func TestPairStatus_ExpiresAfterTTL(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	stub := http.NewServeMux()
	stub.HandleFunc("POST /api/sync/pair-request", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"pending-1"},"error":null}`))
	})
	stub.HandleFunc("GET /api/sync/pair-requests/pending-1", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)

	replica, _ := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)

	rec := postPairStart(t, rmux, srv.URL, "stub-till-id", "Bar Till")
	if rec.Code != http.StatusOK {
		t.Fatalf("pair-start: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	orig := pairingJoinNow
	pairingJoinNow = func() time.Time { return time.Now().Add(11 * time.Minute) }
	t.Cleanup(func() { pairingJoinNow = orig })

	rec = getPairStatus(t, rmux)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on an expired attempt, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `hx-trigger`) {
		t.Fatal("expired state must not keep polling (no hx-trigger in the terminal fragment)")
	}
}

// TestPairingSurface_ReachablePastAuthMiddleware is ut-docs#537's regression
// test. A joining replica has no session on the primary at all — it's a
// stranger LAN device sending its first-ever request there — so the two
// inbound pairing endpoints it calls before it holds a token must survive
// the REAL auth.Middleware. This is deliberately NOT the pattern the rest of
// this file (and setup_pairing_test.go's own "real primary" tests) use: they
// construct the primary as a bare *http.ServeMux with no middleware wrap at
// all, so those tests would keep passing even if internal/auth/
// middleware.go's exempt list regressed again — which is exactly how this
// shipped broken (every existing pairing test ran with UT_AUTH=off, or
// against an unwrapped mux, or both).
func TestPairingSurface_ReachablePastAuthMiddleware(t *testing.T) {
	t.Setenv("UT_AUTH", "on")

	primary, _ := newSyncDepsWithPath(t, "primary.db")
	psvc := auth.NewService(primary.Db)
	pmux := http.NewServeMux()
	ptokens := registerSyncAPI(pmux, primary)
	registerPairingAPI(pmux, primary, psvc, ptokens)
	ph := auth.Middleware(pmux, psvc) // the real middleware — the whole point of this test
	srv := httptest.NewServer(ph)
	t.Cleanup(srv.Close)

	// A stranger LAN device: no cookie jar, no session, no prior contact
	// with this primary at all.
	client := &http.Client{Timeout: 5 * time.Second}

	body, _ := json.Marshal(map[string]string{"device_name": "Till 2", "commitment": strings.Repeat("a", 64)})
	resp, err := client.Post(srv.URL+"/api/sync/pair-request", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/sync/pair-request through the real auth middleware: got %d, want 200 — "+
			"a session-less replica must be able to reach this handler (ut-docs#537)", resp.StatusCode)
	}
	var out struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&out) != nil || out.Data.ID == "" {
		t.Fatalf("expected a pending request id in the response, got: %s", resp.Status)
	}

	// Not yet approved: the possession-gated status poll must also survive
	// the middleware and reach the HANDLER's own "not approved yet" 404 —
	// not the middleware's 401 (the wrong secret here is fine; this proves
	// reachability, not the possession check itself — that's pairing_api_test.go's job).
	statusResp, err := client.Get(srv.URL + "/api/sync/pair-requests/" + out.Data.ID + "?request_secret=" + strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	defer statusResp.Body.Close()
	if statusResp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /api/sync/pair-requests/{id} through the real auth middleware: got %d, want 404 "+
			"(not-yet-approved, from the handler) — a 401 here means the middleware rejected it "+
			"before the handler ever ran (ut-docs#537)", statusResp.StatusCode)
	}

	// The narrowness half of the same regression: the manager-gated LIST
	// (no id) must stay genuinely behind a session, or any LAN caller could
	// read every pending device name + derived verification code.
	listResp, err := client.Get(srv.URL + "/api/sync/pair-requests")
	if err != nil {
		t.Fatal(err)
	}
	defer listResp.Body.Close()
	if listResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/sync/pair-requests (the manager list) through the real auth middleware: "+
			"got %d, want 401 — it must stay behind a session", listResp.StatusCode)
	}

	// ut-docs#537 independent review: approve/deny live one path segment
	// deeper under the SAME /api/sync/pair-requests/ prefix as the
	// possession-gated status GET above. A plain HasPrefix match on that
	// prefix (the shipped-then-caught bug) would exempt these too, turning
	// manager approval — ADR-0033 §8's stated trust boundary for inbound
	// pairing — into an anonymous LAN PIN-guessing oracle. Both must still
	// 401 through the real middleware with no session, regardless of the
	// (wrong, deliberately) PIN posted.
	for _, action := range []string{"approve", "deny"} {
		form := url.Values{"manager_pin": {"0000"}}
		actionResp, err := client.Post(srv.URL+"/api/sync/pair-requests/"+out.Data.ID+"/"+action,
			"application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		defer actionResp.Body.Close()
		if actionResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("POST /api/sync/pair-requests/{id}/%s through the real auth middleware, no session: "+
				"got %d, want 401 — manager approval must stay behind a session, not just a PIN "+
				"(ut-docs#537 review finding)", action, actionResp.StatusCode)
		}
	}
}

// TestPairingSurface_FullAuthenticatedRoundTrip is the AC4 "end-to-end test
// that pairs against an auth-enabled primary" this ticket asked for,
// completed rather than just reachability-checked: a session-less replica
// sends the pair request, a REAL logged-in manager (real /api/auth/login,
// real session cookie, real PIN check) approves it through the real
// auth.Middleware, and the replica retrieves a working token. Independent
// review flagged that the reachability test above proves the middleware
// lets requests through but never proves approve/deny stay correctly
// gated for a genuine session — this closes that gap by exercising the
// exact path (manager-authenticated approve) the review's blocker lived in.
func TestPairingSurface_FullAuthenticatedRoundTrip(t *testing.T) {
	t.Setenv("UT_AUTH", "on")

	// A real, fully-migrated schema (not the simplified seedForPages one
	// newSyncDepsWithPath uses) — this test creates a real operator with a
	// real PIN and logs in for real, and seedForPages' users table (built
	// for the join/snapshot tests, not the auth ones) has a NOT NULL
	// pin_hash that doesn't match production's actual first-boot shape.
	// Same pattern as TestPairingFlow_AgainstRealMigratedSchema.
	d := openPagesTestDB(t)
	t.Cleanup(func() { d.Close() })

	primary := &common.Deps{
		Cfg: &config.Config{Marketplace: config.MarketplaceConfig{EndpointURL: "http://localhost:8081"}},
		Db:  d,
	}
	psvc := auth.NewService(primary.Db)
	pmux := http.NewServeMux()
	registerPairingAPI(pmux, primary, psvc, &enrolTokens{tokens: map[string]time.Time{}})
	registerAuth(pmux, primary, psvc)
	ph := auth.Middleware(pmux, psvc)
	srv := httptest.NewServer(ph)
	t.Cleanup(srv.Close)
	seedOperatorWithPIN(t, psvc) // username "boss", PIN "2468" — see setup_pairing_test.go

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{
		Timeout: 5 * time.Second,
		Jar:     jar,
		// A successful login 303s to "/", which this minimal test mux never
		// registers (it only carries the auth + pairing routes this test
		// actually needs) — following that redirect would land on an
		// unrelated 404 and mask the login response itself. The Set-Cookie
		// header lands on the redirect response either way, so the jar
		// still picks it up without following it.
		CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
	}

	// A real request_secret + its sha256 commitment — same derivation
	// pairStartHandler itself uses (pairing_join.go) — since this test, unlike
	// the reachability-only one above, actually retrieves the token and needs
	// the possession check to genuinely succeed.
	rawSecret := make([]byte, 32)
	if _, err := rand.Read(rawSecret); err != nil {
		t.Fatal(err)
	}
	secret := hex.EncodeToString(rawSecret)
	sum := sha256.Sum256([]byte(secret))
	commitment := hex.EncodeToString(sum[:])

	// A stranger replica sends the pair request — no session needed, same
	// as the reachability test above.
	body, _ := json.Marshal(map[string]string{"device_name": "Till 2", "commitment": commitment})
	resp, err := client.Post(srv.URL+"/api/sync/pair-request", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&out) != nil || out.Data.ID == "" {
		t.Fatalf("pair-request: expected 200 with a pending id, got %d", resp.StatusCode)
	}

	// A real manager logs in on the primary — a genuine session cookie via
	// the real login handler, not a bypass.
	loginResp, err := client.PostForm(srv.URL+"/api/auth/login", url.Values{"pin": {"2468"}})
	if err != nil {
		t.Fatal(err)
	}
	defer loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("manager login: expected 303 (redirect on success — a 200 here means the PIN "+
			"was rejected and renderLogin's error state rendered instead), got %d", loginResp.StatusCode)
	}
	found := false
	for _, c := range jar.Cookies(mustParseURL(t, srv.URL)) {
		if c.Name == auth.CookieName {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a real session cookie (%s) after login — harness premise broken", auth.CookieName)
	}

	// The manager approves — through the real middleware, with the real
	// session cookie (now carried automatically by the jar) plus the
	// manager PIN the approve handler itself requires.
	approveResp, err := client.PostForm(srv.URL+"/api/sync/pair-requests/"+out.Data.ID+"/approve",
		url.Values{"manager_pin": {"2468"}})
	if err != nil {
		t.Fatal(err)
	}
	defer approveResp.Body.Close()
	if approveResp.StatusCode != http.StatusOK {
		t.Fatalf("approve with a real manager session: expected 200, got %d: the fixed exempt-list "+
			"prefix must not have re-widened to swallow this route", approveResp.StatusCode)
	}

	// The replica (still no session — the primary's session cookie is not
	// its concern) retrieves the token with its possession secret.
	statusResp, err := client.Get(srv.URL + "/api/sync/pair-requests/" + out.Data.ID + "?request_secret=" + secret)
	if err != nil {
		t.Fatal(err)
	}
	defer statusResp.Body.Close()
	var tokOut struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if statusResp.StatusCode != http.StatusOK || json.NewDecoder(statusResp.Body).Decode(&tokOut) != nil || tokOut.Data.Token == "" {
		t.Fatalf("expected a real enrolment token after approval, got %d", statusResp.StatusCode)
	}
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// ut-docs#4451: a plain-HTTP refusal that carries the stable reason header
// shows the person what to do; the same 403 without it stays generic.
func TestPairJoin_PlainRefusalHeaderShowsActionableMessage(t *testing.T) {
	cases := []struct {
		hdr      string
		startKey string
		pollKey  string
	}{
		{"", "tills.pairing.error.refused", "tills.pairing.error.unexpected_response_status"},
		{"unknown", "tills.pairing.error.refused", "tills.pairing.error.unexpected_response_status"},
		{plainRefusedTLSOnly, "tills.join_error.tls_only", "tills.join_error.tls_only"},
		{plainRefusedSatelliteTLSOnly, "tills.join_error.satellite_tls_only", "tills.join_error.satellite_tls_only"},
		{plainRefusedSatelliteNoTLS, "tills.join_error.main_no_tls", "tills.join_error.main_no_tls"},
	}
	for _, tc := range cases {
		t.Run("start/"+tc.hdr, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.hdr != "" {
					w.Header().Set(plainRefusedHeader, tc.hdr)
				}
				http.Error(w, "no", http.StatusForbidden)
			}))
			t.Cleanup(primary.Close)
			replica, _ := newSyncDepsWithPath(t, "replica.db")
			rmux := http.NewServeMux()
			registerPairingJoinAPIT(t, rmux, replica)
			rec := postPairStart(t, rmux, primary.URL, "primary-till-1", "Bar Till")
			want := strings.SplitN(httpx.T("en", tc.startKey), "%s", 2)[0]
			if !strings.Contains(html.UnescapeString(rec.Body.String()), want) {
				t.Fatalf("pair-start body lacks %q: %s", want, rec.Body.String())
			}
		})
		t.Run("poll/"+tc.hdr, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/api/sync/pair-request" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"data":{"id":"req-1"},"error":null}`))
					return
				}
				if tc.hdr != "" {
					w.Header().Set(plainRefusedHeader, tc.hdr)
				}
				http.Error(w, "no", http.StatusForbidden)
			}))
			t.Cleanup(primary.Close)
			replica, _ := newSyncDepsWithPath(t, "replica.db")
			rmux := http.NewServeMux()
			registerPairingJoinAPIT(t, rmux, replica)
			if rec := postPairStart(t, rmux, primary.URL, "primary-till-1", "Bar Till"); rec.Code != http.StatusOK {
				t.Fatalf("pair-start: %d %s", rec.Code, rec.Body.String())
			}
			want := strings.SplitN(httpx.T("en", tc.pollKey), "%s", 2)[0]
			for i := 0; i < 2; i++ { // the stored message survives the next tick
				body := html.UnescapeString(getPairStatus(t, rmux).Body.String())
				if !strings.Contains(body, want) {
					t.Fatalf("tick %d: pair-status body lacks %q: %s", i, want, body)
				}
				if !strings.Contains(body, `hx-trigger="every 15s"`) {
					t.Fatalf("tick %d: error state must keep polling: %s", i, body)
				}
			}
		})
	}
}

// T7 (ut-docs#7097): the joining till names its own device in the pair request
// so the main till can keep one pending request per device.
func TestPairStart_SendsTheRequestersDeviceID(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	old := pairRequestDeviceID
	pairRequestDeviceID = func() string { return "till-55555555-5555-4555-8555-555555555555" }
	t.Cleanup(func() { pairRequestDeviceID = old })
	var got map[string]string
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/sync/pair-request" {
			_ = json.NewDecoder(r.Body).Decode(&got)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"req-1"},"error":null}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(primary.Close)
	replica, _ := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerPairingJoinAPIT(t, rmux, replica)
	if rec := postPairStart(t, rmux, primary.URL, "primary-till-1", "Bar Till"); rec.Code != http.StatusOK {
		t.Fatalf("pair-start: %d %s", rec.Code, rec.Body.String())
	}
	if got["device_id"] != "till-55555555-5555-4555-8555-555555555555" {
		t.Fatalf("pair-request body = %v, want device_id", got)
	}
}
