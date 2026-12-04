package pages

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/procrestart"
)

// Seams over internal/procrestart so the handler/template tests can observe
// "a restart was scheduled" and render both platform branches without a
// real syscall.Exec replacing the test binary — same hermetic convention as
// update_api.go's autoUpdateApply/autoUpdateSupported over selfupdate.
var (
	pairingRestartFn        = procrestart.Restart
	pairingRestartSupported = procrestart.Supported
	// pairingRestorePending is a seam over db.PendingRestore so a test can
	// force either branch without staging (or not staging) a real
	// restore-pending file on disk.
	pairingRestorePending = db.PendingRestore
)

// pairingRestartURLFor maps a pair-status route to its sibling restart
// route, keeping the manager-vs-first-boot split (ut-docs#289) intact:
// /api/sync/pair-status → /api/sync/pairing-restart (manager-gated) and
// /api/setup/pair-status → /api/setup/pairing-restart (middleware-exempt).
// Derived from statusURL rather than threaded as one more parameter through
// every pairWaitView call site, since the two are only ever meaningful as a
// pair — a first-boot wizard rendered with the manager-gated restart route
// would 401 on the very click this card exists to fix.
func pairingRestartURLFor(statusURL string) string {
	return strings.TrimSuffix(statusURL, "pair-status") + "pairing-restart"
}

// Approve-to-pair, replica side (ADR-0033 part 3/3, ut-docs#185): once a
// primary is found via discovery.Browse (#183) and selected on the Tills
// page, this drives the whole outbound flow — generate a request_secret
// LOCALLY (never transmitted in the clear, only its sha256 commitment),
// send the pair-request, show the manager the SAME verification code the
// primary's approval card shows (independently derived here via
// derivedVerificationCode, never echoed by the primary), poll for a token,
// then complete enrolment via the existing snapshot/stage machinery
// (completeJoin, sync_api.go).
//
// A till only ever has one outbound pairing attempt in flight at a time —
// this is a page a manager is actively watching, not a background/ambient
// process — so a single mutex-guarded struct is enough, no map keyed by
// request id. Same ephemeral, lost-on-restart tradeoff as enrolTokens.

// pairJoinHTTPTimeout bounds both outbound calls this flow makes (the
// initial pair-request and each pair-status poll) — short, since these are
// interactive, user-is-watching calls, not the 60s snapshot download.
const pairJoinHTTPTimeout = 10 * time.Second

// pairingJoinNow is a seam over time.Now so tests can simulate the 10-minute
// TTL elapsing without sleeping (same style as discoveryBrowse/mdnsQuery
// elsewhere in this codebase).
var pairingJoinNow = time.Now

type pendingJoinState struct {
	id         string
	primaryURL string
	// dialURL is where this attempt talks to the main till: primaryURL's
	// same-port TLS URL when the pair request went over TLS, else
	// primaryURL itself. pin is the certificate pin seen on that request
	// ("" over plain HTTP); every later call of the attempt is pinned to
	// it (ut-docs#4091).
	dialURL       string
	pin           string
	primaryTillID string
	deviceName    string
	role          string // ut-docs#2781: the role this till asked to join as
	requestSecret string
	commitment    string
	// ut-docs#7345: commit-then-reveal. joinerNonce is ours; mainNonce is the
	// main till's answer ("" = an older main till: the original code, labelled).
	// revealed: the main till accepted our nonce. Never logged.
	joinerNonce string
	mainNonce   string
	codeV2      bool
	revealed    bool
	requestedAt time.Time
	status      string // "waiting" | "joined" | "expired" | "error"
	shopName    string
	errMsg      string
	// replaceLocalData: the manager confirmed at pair-start that joining
	// replaces this till's sales (ut-docs#4507). Without it, pair-status
	// re-checks for sales before completeJoin — the first sale can land
	// while the main till's manager is still deciding.
	replaceLocalData bool

	// ut-docs#5330 (pending link, joiner side).
	secretHeader    bool              // pair-request answered pending_link: secret only in the header
	link            *pendingLinkWatch // nil: no link this attempt (no pending_link, or unpinned)
	lastUpstream    time.Time         // last per-id GET; starts = requestedAt. Mutated in place under rp.mu.
	lastApprovedTry time.Time         // last per-id GET after the link said approved; zero = none yet
}

// code is the verification code this attempt shows: over the pin the
// joining till saw, so a MITM's certificate makes it differ from the main
// till's (ADR-0114 §7, ut-docs#4091).
func (s *pendingJoinState) code() string {
	if s.codeV2 {
		return derivedVerificationCodeV2(s.commitment, s.primaryTillID, s.pin, s.joinerNonce, s.mainNonce)
	}
	return derivedVerificationCode(s.commitment, s.primaryTillID, s.pin)
}

// revealOutcome is how the main till answered the nonce reveal.
type revealOutcome int

const (
	revealOK       revealOutcome = iota // 200: the main till holds our nonce
	revealRetry                         // not answered yet or a transient refusal: ask again on the next poll
	revealMismatch                      // 409: the main till failed the request for good
)

// sendReveal reveals our nonce to the main till over the attempt's pinned link
// (plain when the attempt has no pin), ut-docs#7345.
func sendReveal(ctx context.Context, state *pendingJoinState, plain *http.Client) revealOutcome {
	body, _ := json.Marshal(map[string]string{"nonce": state.joinerNonce})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		state.dialURL+"/api/sync/pair-requests/"+url.PathEscape(state.id)+"/reveal", bytes.NewReader(body))
	if err != nil {
		return revealRetry
	}
	req.Header.Set("Content-Type", "application/json")
	c := plain
	if state.pin != "" {
		c = newPairPinnedClient(state.pin).Client
	}
	resp, err := c.Do(req)
	if err != nil {
		return revealRetry
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	switch resp.StatusCode {
	case http.StatusOK:
		return revealOK
	case http.StatusConflict:
		return revealMismatch
	}
	return revealRetry // 404/429/5xx: the request's TTL ends it
}

// pairRequestDeviceID is this till's own device id, sent with the pair request
// (ut-docs#7097); a var so a test can set it.
var pairRequestDeviceID = func() string { return enroll.CurrentStatus().DeviceID }

// newPairPinnedClient builds the TLS client for one pairing call: learning
// the pin (expectPin "") for the pair request, enforcing it for the polls.
var newPairPinnedClient = func(expectPin string) *lantls.PinnedClient {
	return lantls.NewPinnedClient(pairJoinHTTPTimeout, expectPin)
}

// sendPairRequest sends the pair request, over TLS on the main till's LAN
// port first (ADR-0114 §7, ut-docs#4091) so the verification code can bind
// the certificate pin this till saw. Only when the TLS attempt gets no
// answer — a main till without TLS, or an older one, answering the
// handshake as a bad HTTP request (lantls.PinnedClient.Exchange) — does it
// fall back to plain HTTP, with no pin: both screens then show the original
// code (ADR-0114 §11). An attacker who strips TLS on both legs gets today's
// unpinned pairing; refusing that is ut-docs#2737's enforcement.
func sendPairRequest(req *http.Request, plain *http.Client, baseURL string, body []byte) (dialURL, pin string, resp *http.Response, err error) {
	if tlsBase, ok := lantls.HTTPSBase(baseURL); ok {
		tlsReq, rerr := http.NewRequestWithContext(req.Context(), http.MethodPost,
			tlsBase+"/api/sync/pair-request", bytes.NewReader(body))
		if rerr == nil {
			tlsReq.Header.Set("Content-Type", "application/json")
			pc := newPairPinnedClient("")
			resp, plainOK, err := pc.Exchange(tlsReq)
			if err == nil {
				return tlsBase, pc.Pin(), resp, nil
			}
			if !plainOK {
				// No till there, or the request already reached it: a
				// plain retry would only double the wait or the request.
				return tlsBase, "", nil, err
			}
		}
	}
	resp, err = plain.Do(req)
	return baseURL, "", resp, err
}

// replicaPairing holds the single active outbound pairing attempt, if any.
// GET /api/sync/pair-status holds mu for its ENTIRE handler body, including
// the outbound call to the primary and the eventual completeJoin — a
// deliberate choice, not an oversight: two browser tabs on the same Tills
// page polling concurrently must not both observe "waiting", both retrieve
// the (idempotently-readable, non-one-time) token, and both race
// completeJoin against the primary's one-time enrolment token, where one
// tab would land in a confusing "error: primary refused the enrolment"
// state even though the other tab's join actually succeeded. Since there
// is only ever one outbound attempt per till, serializing the rare
// network round-trip behind this lock costs nothing in practice.
type replicaPairing struct {
	mu     sync.Mutex
	active *pendingJoinState
	links  *pendingLinkRunner
}

// set makes s the active attempt and stops the previous one's link.
func (p *replicaPairing) set(s *pendingJoinState) {
	p.mu.Lock()
	old := p.active
	p.active = s
	p.mu.Unlock()
	if old != nil {
		old.link.stop()
	}
}

// finish records next as the active attempt's final (or error) state and
// stops its link. Called with mu held; stop is bounded (a cancel).
func (p *replicaPairing) finish(next *pendingJoinState) {
	p.active = next
	next.link.stop()
}

// pairWaitView renders the waiting/terminal partial for a given state. Only
// the "waiting" status carries the self-polling htmx attributes (see
// pairing_wait.html's "polling" flag) — every other status is a terminal
// render with no further hx-trigger, so the browser naturally stops
// polling once one of them is swapped in. statusURL is the pair-status
// route the waiting fragment polls: the manager flavour must poll the
// manager-gated route and the first-boot flavour the middleware-exempt
// setup route — a first-boot till polling /api/sync/pair-status would only
// ever collect 401s and hang on "waiting" forever.
func pairWaitView(w http.ResponseWriter, r *http.Request, statusURL, status, code, shopName, errMsg string) {
	pairWaitViewPolling(w, r, statusURL, status, code, shopName, errMsg, status == "waiting")
}

// pairWaitViewPolling is pairWaitView with the self-poll decided by the
// CALLER rather than inferred from status (ut-docs#1540 review).
//
// Whether an "error" render may keep polling depends entirely on whether
// there is an active attempt behind it, which only the caller knows:
//
//   - pairStartHandler's error branches return BEFORE rp.set(), so there is
//     no active attempt. A poll from there renders the "idle" view — it
//     would silently replace the just-rendered, field-specific message
//     ("This till's name is required…", "cannot reach that primary: …")
//     with "No pairing attempt in progress." 15 seconds later, or, if an
//     EARLIER attempt is still in flight, resurrect that older attempt's
//     "waiting" screen and its stale verification code. Those renders stay
//     terminal, and the retry re-renders this same div anyway: the
//     "Request to pair" button posts with hx-target on the status host and
//     hx-swap="innerHTML".
//   - pairStatusHandler's error branches DO have active state, so the poll
//     re-renders the same stored errMsg (nothing is lost) and can pick up a
//     new "waiting"/"joined" state started from another tab or device
//     against this till's single replicaPairing.
func pairWaitViewPolling(w http.ResponseWriter, r *http.Request, statusURL, status, code, shopName, errMsg string, polling bool) {
	pairWaitRender(w, r, statusURL, status, code, shopName, errMsg, polling, pairPollSlow, "", false)
}

// pairWaitWaiting renders a state's waiting screen with its poll interval.
// fromPoll: a pair-status poll whose "have" key still matches gets 204 (no
// swap, so a screen reader hears nothing) — never from pair-start.
func pairWaitWaiting(w http.ResponseWriter, r *http.Request, statusURL string, s *pendingJoinState, fromPoll bool) {
	key := s.renderKey()
	if fromPoll && r.URL.Query().Get("have") == key {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	pairWaitRender(w, r, statusURL, "waiting", s.code(), "", "", true, s.pollEvery(), key, !s.codeV2)
}

// pairWaitRender: pollEvery is only ever pairPollFast or pairPollSlow, never
// input; have is the render key echoed back by the poll ("" = none).
func pairWaitRender(w http.ResponseWriter, r *http.Request, statusURL, status, code, shopName, errMsg string, polling bool, pollEvery, have string, legacy bool) {
	httpx.RenderPartial("ui/partials/pairing_wait.html", map[string]any{
		"pollEvery": pollEvery,
		"have":      have,
		"statusURL": statusURL,
		"status":    status,
		"code":      code,
		"shopName":  shopName,
		"errMsg":    errMsg,
		"polling":   polling,
		"legacy":    legacy, // ut-docs#7345: the original, less protected code
		// ut-docs#1550: the "joined" branch either restarts the till itself
		// (restartURL, where an in-place re-exec is possible) or tells the
		// operator to close and reopen the app (Windows — ut-docs#1614).
		"restartSupported": pairingRestartSupported(),
		"restartURL":       pairingRestartURLFor(statusURL),
		// autoRestart (review finding, ut-docs#1550): only the first-boot
		// wizard fires the restart automatically on render — a Pi kiosk has
		// no shell to press a button from. The manager-driven /tills flow
		// restarts an already-configured, possibly-in-use till, so it stays
		// an explicit click; statusURL is the one thing that already tells
		// the two flavours apart (see pairingRestartURLFor).
		"autoRestart": statusURL == "/api/setup/pair-status",
	})(w, r)
}

// validPrimaryBaseURL rejects anything that isn't a plain http(s) URL with a
// host — base_url originates from an untrusted LAN mDNS responder (any host
// can advertise), so it's external input per CLAUDE.md's "validate all
// external input" rule, not just a value this codebase produced itself.
func validPrimaryBaseURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// registerPairingJoinAPI wires the outbound pairing flow in its two
// authorization flavours (ut-docs#289): manager-gated on the Tills page
// (/api/sync/pair-start|pair-status) and first-boot-gated on the setup
// wizard (/api/setup/pair-start|pair-status, middleware-exempt). All four
// routes share ONE replicaPairing: a till only ever has one outbound
// attempt in flight (see replicaPairing's doc comment), and first boot is
// monotonic, so in practice only one route group is reachable at a time
// anyway — two disconnected states would be the bug, not the fix.
//
// bgCtx/wg are Init's: pending-link watches run on bgCtx and are joined on wg
// (app.Run cancels only bgCtx before wg.Wait).
func registerPairingJoinAPI(mux *http.ServeMux, d *common.Deps, bgCtx context.Context, wg *sync.WaitGroup) {
	rp := &replicaPairing{links: newPendingLinkRunner(bgCtx, wg)}
	client := netaccess.NewClient(pairJoinHTTPTimeout)

	mux.HandleFunc("POST /api/sync/pair-start", pairStartHandler(d, rp, client, managerGate(d), "/api/sync/pair-status"))
	mux.HandleFunc("GET /api/sync/pair-status", pairStatusHandler(d, rp, client, managerGate(d), "/api/sync/pair-status"))
	// Rate-limited (ut-docs#289 review): unlike its manager-gated sibling
	// above, this flavour needs no session at all — pair-start is an
	// unauthenticated outbound-HTTP primitive to any attacker-chosen host
	// (validPrimaryBaseURL only checks scheme+host), so an unlimited caller
	// during the first-boot window gets a free blind-SSRF port-scan oracle.
	// pair-status stays unlimited, same as its manager-gated sibling: it's
	// the legitimate 15s self-poll, not an attacker-chosen outbound call.
	setupPairStartLimiter := newPairRateLimiter(time.Minute, 5)
	mux.HandleFunc("POST /api/setup/pair-start", pairStartHandler(d, rp, client, rateLimited(setupPairStartLimiter, firstBootGate(d)), "/api/setup/pair-status"))
	mux.HandleFunc("GET /api/setup/pair-status", pairStatusHandler(d, rp, client, firstBootGate(d), "/api/setup/pair-status"))
	// ut-docs#1550: the "joined" screen's restart trigger, in the same two
	// flavours. The setup flavour MUST be listed in internal/auth/
	// middleware.go's exempt paths (next to /api/setup/pair-status) or the
	// wizard's auto-restart only ever collects 401s — exactly the failure
	// mode the pair-status comment above warns about. UNLIKE pair-status,
	// this one DOES need the same rate limit as pair-start above (review
	// finding, ut-docs#1550): pairingRestartHandler itself also refuses
	// unless a restore is actually staged, but that alone doesn't stop an
	// anonymous LAN caller from holding a first-boot till in a restart loop
	// once a real join IS staged and in progress — the limiter bounds that
	// window the same way it already bounds pair-start's SSRF-oracle risk.
	setupPairingRestartLimiter := newPairRateLimiter(time.Minute, 5)
	mux.HandleFunc("POST /api/sync/pairing-restart", pairingRestartHandler(d, managerGate(d)))
	mux.HandleFunc("POST /api/setup/pairing-restart", pairingRestartHandler(d, rateLimited(setupPairingRestartLimiter, firstBootGate(d))))
}

// renderJoinSuccess renders the paste-a-code join's success fragment
// (POST /api/sync/join, POST /api/setup/join in sync_api.go) — the same
// real restart action pairing_wait.html's "joined" branch already gives the
// discovery-list "Request to pair" flow (ut-docs#1550), for the one pair of
// routes that flow never covers: they render their own one-shot fragment
// directly rather than going through pairWaitView (ut-docs#1615).
func renderJoinSuccess(w http.ResponseWriter, r *http.Request, shopName, restartURL string, autoRestart bool) {
	httpx.RenderPartial("ui/partials/pairing_join_success.html", map[string]any{
		"shopName":         shopName,
		"restartSupported": pairingRestartSupported(),
		"restartURL":       restartURL,
		"autoRestart":      autoRestart,
	})(w, r)
}

// pairingRestartHandler schedules an in-place restart of this till so a
// join staged by completeJoin (a restore-pending.db that only
// db.ApplyPendingRestore, run once before db.Open at startup, can apply)
// actually takes effect — the previous "restart this till to finish" text
// with no button was a real dead end on a kiosk with no shell
// (ut-docs#1550). procrestart.Restart only schedules a goroutine (the
// re-exec fires ~1.5s later), so this response flushes long before the
// process image is replaced; the page then polls /healthz until the new
// image is up. Answers the standard { "data": …, "error": null } envelope.
//
// Refuses with 409 unless a restore is actually staged (review finding:
// the first-boot route is otherwise an unauthenticated, unconditional
// process-kill any anonymous device on the shop LAN could fire in a loop,
// with nothing to gain — completeJoin stages the restore, via
// db.StageRestoreFromReader, strictly BEFORE the state flips to "joined",
// so this is true on every legitimate call and false on every abusive
// one). Deliberately NOT gated on pairingRestartSupported() beyond that:
// the template never renders the trigger where it's false, and on such a
// platform Restart itself is a logged no-op, never a crash.
func pairingRestartHandler(d *common.Deps, gate apiGate) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if !pairingRestorePending(d.Cfg.DBPath) {
			locale := httpx.ResolveLocale(w, r)
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": httpx.T(locale, "tills.pairing.nothing_to_restart")})
			return
		}
		// ut-docs#5058 UT-5: a sale rung since the join was staged goes to
		// the new main till before the restart wipes this database. If it
		// cannot, the restart waits (the manager retries); nothing is lost.
		if _, err := replayStagedJoin(r.Context(), d, d.Cfg.DBPath); err != nil {
			logging.L().Errorf("join: send this till's latest sales to the new main till before the restart: %v", err)
			locale := httpx.ResolveLocale(w, r)
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil,
				"error": fmt.Sprintf(httpx.T(locale, "tills.join_error.unsent_not_sent"), strconv.Itoa(countUnsentSales(r.Context(), d)))})
			return
		}
		pairingRestartFn()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]bool{"restarting": true}, "error": nil})
	}
}

// pairStartHandler sends the pair request to the chosen primary and renders
// the first "waiting" fragment. Gate rationale for the manager flavour:
// sending a pair request is already the LAN-open, unauthenticated-by-design
// action on the PRIMARY's side (ADR-0033 §8) — being on the manager-gated
// page (or, for the wizard, in the first-boot window) is enough, no extra
// manager-PIN prompt for this side.
//
// Every branch below renders a 200 with the outcome encoded in the
// body (waiting/error), never a 4xx/5xx status: this response is always
// swapped in by htmx, and htmx (the vendored 1.9.12 here) does not swap
// non-2xx responses by default — a non-200 render is invisible to the
// operator, not just cosmetically wrong.
func pairStartHandler(d *common.Deps, rp *replicaPairing, client *http.Client, gate apiGate, statusURL string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		// ut-docs#1544: resolved once and reused by every error branch below
		// (was previously re-resolved only inside the missing-name branch) —
		// every one of these branches renders a translated message now, not
		// just that one.
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		baseURL := strings.TrimSuffix(strings.TrimSpace(r.Form.Get("base_url")), "/")
		primaryTillID := strings.TrimSpace(r.Form.Get("till_id"))
		name := strings.TrimSpace(r.Form.Get("name"))
		if baseURL == "" || primaryTillID == "" || name == "" {
			// ut-docs#1540: name the field the operator actually sees on
			// screen ("This till's name"), never the raw JSON keys this
			// handler reads its form values into — base_url/till_id are
			// supplied by this page's own JS (from the discovery result),
			// never typed by a person, so a real gap here is always the
			// till-name box (now client-validated above this handler too,
			// so this branch is defense-in-depth, not the normal path).
			msg := httpx.T(locale, "tills.pairing.error.missing_request")
			if name == "" {
				msg = httpx.T(locale, "tills.pairing.error.name_required")
			}
			pairWaitView(w, r, statusURL, "error", "", "", msg)
			return
		}
		// ut-docs#5862, #5898: one line, no hidden formatting characters, at
		// most maxTillNameRunes; refused here, before any request to the
		// main till.
		if key := tillNameRefusalKey(name); key != "" {
			pairWaitView(w, r, statusURL, "error", "", "", httpx.T(locale, key))
			return
		}
		if !validPrimaryBaseURL(baseURL) {
			pairWaitView(w, r, statusURL, "error", "", "", httpx.T(locale, "tills.pairing.error.invalid_address"))
			return
		}
		// ut-docs#2781: the "Join as" choice. Only a hand-made request can
		// send anything but the two radio values, so a plain 400 is enough.
		role, ok := tillRoleFromForm(r.Form.Get("role"))
		if !ok {
			http.Error(w, "role must be additional or satellite", http.StatusBadRequest)
			return
		}
		// ut-docs#4507: joining replaces this till's whole DB, sales
		// included. A till that already holds sales sends nothing to the
		// main till until the form carries the explicit confirm.
		replaceConfirmed := r.Form.Get("replace_local_data") == "1"
		if joinNeedsReplaceConfirm(r, d) {
			pairWaitView(w, r, statusURL, "error", "", "", httpx.T(locale, "tills.discovery.ambient.has_sales_warning"))
			renderReplaceSlot(w, r, false) // ut-docs#4560: bring the tick box
			return
		}

		raw := make([]byte, 32)
		_, _ = rand.Read(raw)
		secret := hex.EncodeToString(raw)
		sum := sha256.Sum256([]byte(secret))
		commitment := hex.EncodeToString(sum[:])

		joinerNonce := newPairNonce()
		reqBody := map[string]string{"device_name": name, "commitment": commitment, "role": role,
			"nonce_commitment": nonceCommitment(joinerNonce)} // ut-docs#7345
		if id := pairRequestDeviceID(); id != "" {
			reqBody["device_id"] = id // ut-docs#7097: one pending request per device
		}
		body, _ := json.Marshal(reqBody)
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost,
			baseURL+"/api/sync/pair-request", bytes.NewReader(body))
		if err != nil {
			// ut-docs#1611: same defect shape ut-docs#1544 fixed for this
			// handler's other branches — a raw Go error string reaching the
			// operator, invisible to guard-i18n.sh's template-only checks.
			// Realistically very hard to reach: baseURL is already validated
			// scheme+host by validPrimaryBaseURL above (empirically, every
			// input that makes url.Parse fail on the concatenated request
			// URL below already fails validPrimaryBaseURL's own url.Parse
			// first), and method/reader are compile-time-safe — this is
			// defense-in-depth, not a reachable path today, same as the
			// missing-name branch above.
			pairWaitView(w, r, statusURL, "error", "", "", httpx.T(locale, "tills.pairing.error.request_build_failed"))
			return
		}
		req.Header.Set("Content-Type", "application/json")
		dialURL, pin, resp, err := sendPairRequest(req, client, baseURL, body)
		if err != nil {
			pairWaitView(w, r, statusURL, "error", "", "", fmt.Sprintf(httpx.T(locale, "tills.pairing.error.unreachable"), err.Error()))
			return
		}
		defer resp.Body.Close()
		if answerIsTillReplaced(resp) {
			// ut-docs#5058: the shop's owner replaced that main till.
			pairWaitView(w, r, statusURL, "error", "", "", httpx.T(locale, "tills.join_error.replaced"))
			return
		}
		if resp.StatusCode != http.StatusOK {
			msg := httpx.T(locale, "tills.pairing.error.refused")
			if pairQueueFull(resp) {
				msg = httpx.T(locale, "tills.pairing.error.queue_full") // ut-docs#7461
			} else if k, ok := plainRefusalKind(resp); ok {
				msg = httpx.T(locale, joinErrLocaleKey[k])
			}
			pairWaitView(w, r, statusURL, "error", "", "", msg)
			return
		}
		var out struct {
			Data struct {
				ID          string `json:"id"`
				PendingLink bool   `json:"pending_link"`
				MainNonce   string `json:"main_nonce"`
			} `json:"data"`
		}
		if json.NewDecoder(resp.Body).Decode(&out) != nil || !validPairRequestID(out.Data.ID) ||
			(out.Data.MainNonce != "" && !validNonceHex(out.Data.MainNonce)) {
			pairWaitView(w, r, statusURL, "error", "", "", httpx.T(locale, "tills.pairing.error.unexpected_response"))
			return
		}

		state := &pendingJoinState{
			id:               out.Data.ID,
			primaryURL:       baseURL,
			dialURL:          dialURL,
			pin:              pin,
			primaryTillID:    primaryTillID,
			deviceName:       name,
			role:             role,
			requestSecret:    secret,
			commitment:       commitment,
			requestedAt:      pairingJoinNow(),
			status:           "waiting",
			replaceLocalData: replaceConfirmed,
			secretHeader:     out.Data.PendingLink,
			joinerNonce:      joinerNonce,
			mainNonce:        out.Data.MainNonce,
			codeV2:           out.Data.MainNonce != "",
		}
		state.lastUpstream = state.requestedAt
		// ut-docs#7345: an answer without main_nonce is an older main till: nothing
		// more is sent to it and the original code shows, labelled.
		if state.codeV2 {
			switch sendReveal(r.Context(), state, client) {
			case revealOK:
				state.revealed = true
			case revealMismatch:
				pairWaitView(w, r, statusURL, "error", "", "", httpx.T(locale, "tills.pairing.error.check_failed"))
				return
			}
		}
		if out.Data.PendingLink && pin != "" {
			state.link = rp.links.start(attemptOf(state)) // nil after shutdown: plain polling
		}
		rp.set(state)
		pairWaitWaiting(w, r, statusURL, state, false)
	}
}

// pairRequestIDRe bounds the main till's request id before it is used as a
// header value and a path segment. The main till issues a UUID
// (data.PairingRepo.CreatePendingRequestForDevice).
var pairRequestIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func validPairRequestID(id string) bool { return pairRequestIDRe.MatchString(id) }

// pairStatusHandler is polled by the waiting fragment itself
// (hx-trigger="every 1s" with a live pending link, else 15s, pointing back at this handler's own statusURL)
// until it renders a terminal state. No request id/params — reads whatever
// the single active attempt is. Holds rp.mu for its whole body — see
// replicaPairing's own doc comment for why.
func pairStatusHandler(d *common.Deps, rp *replicaPairing, client *http.Client, gate apiGate, statusURL string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		locale := httpx.ResolveLocale(w, r)
		rp.mu.Lock()
		defer rp.mu.Unlock()

		state := rp.active
		if state == nil {
			pairWaitView(w, r, statusURL, "idle", "", "", "")
			return
		}
		if state.status != "waiting" {
			// Terminal already — re-render idempotently (a stray extra poll
			// racing the swap that stopped it, or a page reload). An "error"
			// here keeps polling (ut-docs#1540): the stored errMsg is
			// re-rendered every tick, so nothing is lost, and this is the one
			// path by which a fresh attempt started from another tab/device
			// against this till's single replicaPairing reaches a screen still
			// sitting on the old failure. "joined"/"expired" stay terminal.
			pairWaitViewPolling(w, r, statusURL, state.status, "", state.shopName, state.errMsg, state.status == "error")
			return
		}
		now := pairingJoinNow()
		if now.Sub(state.requestedAt) > pairingRequestTTL {
			next := *state
			next.status = "expired"
			rp.finish(&next)
			pairWaitView(w, r, statusURL, "expired", "", "", "")
			return
		}
		// The link reported denied/expired: genuine, it came over the
		// pinned, main-till-authenticated link.
		if state.linkTerminal() {
			next := *state
			next.status = "expired"
			rp.finish(&next)
			pairWaitView(w, r, statusURL, "expired", "", "", "")
			return
		}
		// ut-docs#7345: a reveal the main till has not confirmed yet is asked
		// again on every poll, until it answers or the request's TTL ends it.
		if state.codeV2 && !state.revealed {
			switch sendReveal(r.Context(), state, client) {
			case revealOK:
				state.revealed = true
			case revealMismatch:
				next := *state
				next.status, next.errMsg = "error", httpx.T(locale, "tills.pairing.error.check_failed")
				rp.finish(&next)
				pairWaitViewPolling(w, r, statusURL, "error", "", "", next.errMsg, true)
				return
			}
		}
		if !state.upstreamDue(now) {
			pairWaitWaiting(w, r, statusURL, state, true)
			return
		}
		state.lastUpstream = now
		if state.link != nil && state.link.approved.Load() {
			state.lastApprovedTry = now
		}

		// A pinned attempt sends the secret only to the certificate it
		// pinned: any other fails the handshake before a byte of the request
		// is sent (ut-docs#4091). Once the main till answered pending_link
		// the secret rides only in a header, never a URL (ADR-0114
		// amendment); an older main till gets today's query form.
		reqURL := state.dialURL + "/api/sync/pair-requests/" + url.PathEscape(state.id)
		if !state.secretHeader {
			reqURL += "?request_secret=" + state.requestSecret
		}
		pollClient := client
		if state.pin != "" {
			pollClient = newPairPinnedClient(state.pin).Client
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, reqURL, nil)
		if err != nil {
			pairWaitWaiting(w, r, statusURL, state, true)
			return
		}
		if state.secretHeader {
			req.Header.Set(fleetlink.HeaderPairRequestSecret, state.requestSecret)
		}
		resp, err := pollClient.Do(req)
		if err != nil {
			// Transient network hiccup — stay waiting, the next tick retries.
			// So does a certificate that isn't the pinned one: no secret
			// was sent, and the manager's codes never matched anyway.
			pairWaitWaiting(w, r, statusURL, state, true)
			return
		}
		defer resp.Body.Close()

		// 404: not yet approved — or denied/expired, indistinguishable from
		// here (ADR-0033 §4's own accepted limitation: "Deny just removes
		// the row; the replica's poll then returns 'not approved'"). 429:
		// the shared pair-request rate limiter (registerPairingAPI) — an
		// expected steady-state outcome at this poll cadence, not fatal.
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusTooManyRequests {
			pairWaitWaiting(w, r, statusURL, state, true)
			return
		}
		if resp.StatusCode != http.StatusOK {
			next := *state
			next.status, next.errMsg = "error", fmt.Sprintf(httpx.T(locale, "tills.pairing.error.unexpected_response_status"), resp.Status)
			if k, ok := plainRefusalKind(resp); ok {
				next.errMsg = httpx.T(locale, joinErrLocaleKey[k])
			}
			rp.finish(&next)
			pairWaitViewPolling(w, r, statusURL, "error", "", "", next.errMsg, true)
			return
		}
		var out struct {
			Data struct {
				Token string `json:"token"`
			} `json:"data"`
		}
		if json.NewDecoder(resp.Body).Decode(&out) != nil || out.Data.Token == "" {
			next := *state
			next.status, next.errMsg = "error", httpx.T(locale, "tills.pairing.error.unexpected_response")
			rp.finish(&next)
			pairWaitViewPolling(w, r, statusURL, "error", "", "", next.errMsg, true)
			return
		}

		// ut-docs#4507: sent without the replace confirm because this till
		// had no sales then; if one has landed since, don't stage a restore
		// over it. The manager starts again and ticks the confirm, which
		// this render brings (ut-docs#4560) — only this one: the stored
		// error's re-polls must not re-swap a box being ticked. A sale rung
		// up during completeJoin's own enrol + snapshot download is caught
		// there and refused the same way (ut-docs#4560).
		if !state.replaceLocalData && hasSalesHistory(r.Context(), d) {
			next := *state
			next.status, next.errMsg = "error", httpx.T(locale, "tills.discovery.ambient.has_sales_warning")
			rp.finish(&next)
			pairWaitViewPolling(w, r, statusURL, "error", "", "", next.errMsg, true)
			renderReplaceSlot(w, r, false)
			return
		}
		shopName, err := completeJoin(r, d, state.primaryURL, out.Data.Token, state.deviceName, state.role, state.pin, state.replaceLocalData)
		if err != nil {
			next := *state
			// friendlyJoinError, not err.Error(): completeJoin's failures are
			// now a *joinError (ut-docs#36) whose raw Error() is a locale
			// key, not English prose — this must go through httpx.T.
			next.status, next.errMsg = "error", friendlyJoinError(locale, err)
			rp.finish(&next)
			pairWaitViewPolling(w, r, statusURL, "error", "", "", next.errMsg, true)
			if isJoinErrKind(err, joinErrHasSales) {
				renderReplaceSlot(w, r, false)
			}
			return
		}
		next := *state
		next.status, next.shopName = "joined", shopName
		rp.finish(&next)
		pairWaitView(w, r, statusURL, "joined", "", shopName, "")
	}
}

// pairQueueFull reports whether the main till refused the pair request because
// its queue of pending requests is full (ut-docs#7461: 429 pair_queue_full).
// An older main till answers its generic 429 and gets the generic text.
func pairQueueFull(resp *http.Response) bool {
	if resp.StatusCode != http.StatusTooManyRequests {
		return false
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	var env struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(raw, &env) == nil && env.Error == "pair_queue_full"
}
