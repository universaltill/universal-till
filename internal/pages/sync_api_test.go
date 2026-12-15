package pages

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	appdb "github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/settings"
)

// --- pure logic ---

func TestEnrolTokens_IssueConsumeIsOneTime(t *testing.T) {
	e := &enrolTokens{tokens: map[string]time.Time{}}
	tok := e.issue()
	if tok == "" {
		t.Fatal("expected a non-empty token")
	}
	if !e.consume(tok) {
		t.Fatal("expected the freshly issued token to be valid")
	}
	// One-time: consuming again must fail.
	if e.consume(tok) {
		t.Fatal("expected a second consume of the same token to fail")
	}
	if e.consume("never-issued") {
		t.Fatal("expected an unknown token to fail")
	}
}

func TestEnrolTokens_ExpiredTokenRejected(t *testing.T) {
	e := &enrolTokens{tokens: map[string]time.Time{}}
	tok := "expired-token"
	e.tokens[tok] = time.Now().Add(-time.Second) // already expired
	if e.consume(tok) {
		t.Fatal("expected an expired token to be rejected")
	}
}

func TestWithinLast(t *testing.T) {
	fresh := time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339)
	stale := time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339)
	if !withinLast(fresh, 90*time.Second) {
		t.Fatal("expected a 30s-old timestamp to be within a 90s window")
	}
	if withinLast(stale, 90*time.Second) {
		t.Fatal("expected a 5-minute-old timestamp to be outside a 90s window")
	}
	if withinLast("", 90*time.Second) {
		t.Fatal("expected an empty/unparseable timestamp to report not-fresh, not panic")
	}
	if withinLast("not-a-timestamp", 90*time.Second) {
		t.Fatal("expected an unparseable timestamp to report not-fresh")
	}
}

// --- HTTP-level: registerSyncAPI ---

func newSyncAPITestDeps(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)

	cfg := &config.Config{
		Theme:   "default",
		Locales: config.Locales{Currency: "GBP", TaxRateBP: 2000},
		Marketplace: config.MarketplaceConfig{
			EndpointURL: "http://localhost:8081",
		},
	}
	pm, err := plugins.Init(t.Context(), cfg, db)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	dp := &common.Deps{
		Cfg:      cfg,
		Db:       db,
		State:    state,
		Menu:     []common.MenuItem{{Href: "/", Label: "Home"}},
		Pm:       pm,
		Settings: settings.NewStore(db),
		AuthSvc:  auth.NewService(db), // the revoke route checks a manager PIN (ut-docs#7173 review)
	}
	seedDataAPIManager(t, db)
	mux := http.NewServeMux()
	registerSyncAPI(mux, dp)
	registerTillsTabs(mux, dp) // ut-docs#7173: the sections the old /tills page rendered
	return mux, dp
}

// ut-docs#1894: the /tills roster's EnrolledAt and LastSeenAt columns now
// render through the locale-aware `datetime` template func instead of the
// raw RFC3339 string (same pattern as journal's #1632 fix).
func TestTillsPage_RendersLocaleFormattedTimestamps(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	orig := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = orig })

	mux, dp := newSyncAPITestDeps(t)
	if _, err := dp.Db.Exec(`INSERT INTO tills (id, name, bearer_hash, enrolled_at, last_seen_at)
		VALUES ('till-1', 'Kitchen till', 'hash-1', '2026-08-15T09:30:00Z', '2026-08-15T10:15:00Z')`); err != nil {
		t.Fatalf("seed till: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/ui/tills/section/others?lang=de-DE", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "2026-08-15T09:30:00Z") || strings.Contains(body, "2026-08-15T10:15:00Z") {
		t.Fatalf("tills page must not show a raw RFC3339 timestamp: %s", body)
	}
	if !strings.Contains(body, "15.08.2026 09:30") {
		t.Fatalf("tills page must show the de-DE-formatted EnrolledAt: %s", body)
	}
	if !strings.Contains(body, "15.08.2026 10:15") {
		t.Fatalf("tills page must show the de-DE-formatted LastSeenAt: %s", body)
	}
}

// Most tests below set UT_AUTH=off: canPerform(d, r, "sync_management")
// (used by several of these handlers, ut-docs#707) checks the session role
// or UT_AUTH=off, so this reaches the manager-gated endpoints without
// standing up a full session, matching how the rest of this package's HTTP
// tests work.

func TestSyncEnrollTokenAndEnroll_FullPairingFlow(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)

	// Issue an enrolment token (manager action on the primary).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll-token", strings.NewReader("url=http://192.168.1.10:8080"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 issuing a token, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// The manual "code" in the <code> element must be the OPAQUE code, not
	// raw JSON leaking {"url":…,"token":…} to whoever reads the screen (#7).
	marker := `<code style="user-select:all">`
	start := strings.Index(body, marker)
	if start == -1 {
		t.Fatalf("expected a <code> element with the enrolment code, got %s", body)
	}
	start += len(marker)
	end := strings.Index(body[start:], "</code>")
	if end == -1 {
		t.Fatalf("expected a closing </code>, got %s", body)
	}
	code := body[start : start+end]
	for _, bad := range []string{"{", "\"token\"", "\"url\""} {
		if strings.Contains(code, bad) {
			t.Fatalf("rendered code still leaks %q: %s", bad, code)
		}
	}
	// It must decode back to the primary URL + a token.
	url, token, err := decodeEnrollCode(code)
	if err != nil || url != "http://192.168.1.10:8080" || token == "" {
		t.Fatalf("rendered code did not decode: url=%q token=%q err=%v", url, token, err)
	}

	// Consume the token to enrol a new replica.
	enrollBody, _ := json.Marshal(map[string]string{"token": token, "name": "Till 2"})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/sync/enroll", strings.NewReader(string(enrollBody)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 enrolling, got %d: %s", rec.Code, rec.Body.String())
	}
	var enrollResp struct {
		Data struct {
			TillID     string `json:"till_id"`
			Bearer     string `json:"bearer"`
			TillNo     int    `json:"till_no"`
			RegisterID string `json:"register_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &enrollResp); err != nil {
		t.Fatal(err)
	}
	if enrollResp.Data.TillID == "" || enrollResp.Data.Bearer == "" {
		t.Fatalf("expected a till id and bearer, got %+v", enrollResp.Data)
	}
	if enrollResp.Data.TillNo != 2 {
		t.Fatalf("expected the first enrolled replica to be till_no 2 (primary is 1), got %d", enrollResp.Data.TillNo)
	}

	// ut-docs#894: enrolment auto-provisions a register for the joining till,
	// server-side, so it's part of the snapshot the till downloads next.
	if enrollResp.Data.RegisterID == "" {
		t.Fatalf("expected register_id in the enroll response, got %+v", enrollResp.Data)
	}
	regs, err := data.NewPOSRepo(dp.Db).ListRegisters(req.Context())
	if err != nil {
		t.Fatalf("ListRegisters: %v", err)
	}
	foundReg := false
	for _, reg := range regs {
		if reg.ID == enrollResp.Data.RegisterID && reg.Name == "Till 2" {
			foundReg = true
		}
	}
	if !foundReg {
		t.Fatalf("expected an auto-provisioned register %q named after the till, got %+v",
			enrollResp.Data.RegisterID, regs)
	}

	// The SAME token cannot be reused (one-time).
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/sync/enroll", strings.NewReader(string(enrollBody)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 reusing an already-consumed token, got %d: %s", rec.Code, rec.Body.String())
	}

	// The new bearer authenticates /api/sync/ping.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/sync/ping", nil)
	req.Header.Set("Authorization", "Bearer "+enrollResp.Data.Bearer)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 pinging with the new bearer, got %d: %s", rec.Code, rec.Body.String())
	}

	// A garbage bearer is rejected.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/sync/ping", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with a wrong bearer, got %d", rec.Code)
	}

	// Revoking removes it — the same bearer stops working.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/sync/tills/"+enrollResp.Data.TillID+"/revoke", strings.NewReader("override_pin="+dataAPITestManagerPIN))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 revoking, got %d: %s", rec.Code, rec.Body.String())
	}
	// ut-docs#2904: tills_roster.html refreshes only #tills-roster — no
	// full-page reload.
	if got := rec.Header().Get("HX-Refresh"); got != "" {
		t.Fatalf("revoke must not force a full page reload (ut-docs#2904), got HX-Refresh %q", got)
	}
	if got := rec.Header().Get("HX-Trigger"); got != "tills-changed" {
		t.Fatalf("expected HX-Trigger: tills-changed so the sync chip re-fetches, got %q", got)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/sync/ping", nil)
	req.Header.Set("Authorization", "Bearer "+enrollResp.Data.Bearer)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 pinging with a revoked bearer, got %d", rec.Code)
	}
}

// ut-docs#894, independent review finding: auto-provisioning a register for
// the joining till gives the PRIMARY a second active register. A fresh shop
// reaches enrolment with exactly one register and NO persisted
// sync.till_register_id (setup calls EnsureRegister only; the pairing QR
// lives on /tills, which never resolves), so without pinning the primary's
// own identity first, the enrolment leaves the primary itself resolving to
// pos.ErrRegisterIdentityAmbiguous — breaking its Pfandrückgabe payout path
// (shifts_api.go), the exact failure this card exists to remove.
func TestSyncEnroll_PinsPrimaryOwnRegisterBeforeProvisioning(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := t.Context()

	// A fresh shop as setup leaves it: one register, nothing persisted.
	if _, err := dp.Db.ExecContext(ctx,
		`INSERT INTO registers(id,name,is_active) VALUES('regA','Front Till',1)`); err != nil {
		t.Fatalf("seed register: %v", err)
	}
	if _, err := dp.Db.ExecContext(ctx,
		`DELETE FROM settings WHERE key='sync.till_register_id'`); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll-token",
		strings.NewReader("url=http://192.168.1.10:8080"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	marker := `<code style="user-select:all">`
	start := strings.Index(body, marker)
	if start == -1 {
		t.Fatalf("expected an enrolment code, got %s", body)
	}
	start += len(marker)
	code := body[start : start+strings.Index(body[start:], "</code>")]
	_, token, err := decodeEnrollCode(code)
	if err != nil {
		t.Fatalf("decode enrolment code: %v", err)
	}

	enrollBody, _ := json.Marshal(map[string]string{"token": token, "name": "Till 2"})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/sync/enroll", strings.NewReader(string(enrollBody)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 enrolling, got %d: %s", rec.Code, rec.Body.String())
	}

	// Two active registers now exist on the primary — but its OWN identity
	// was pinned to the pre-existing one before the second appeared.
	resolved, err := pos.ResolveTillRegisterID(ctx, dp.Db, dp.Settings)
	if err != nil {
		t.Fatalf("primary must still resolve its own register after an enrolment, got %v", err)
	}
	if resolved != "regA" {
		t.Fatalf("primary resolved to %q, want its pre-existing regA", resolved)
	}
}

// ut-docs#894, independent review finding: by the time register
// auto-provisioning runs, InsertTill already committed and the one-time
// enrolment token is already burned — so a provisioning failure must fail
// OPEN (join succeeds with an empty register_id, same as an older primary)
// rather than 500 the whole enrolment over what may be a transient error,
// forcing the manager to mint a fresh pairing code and orphaning the till row.
func TestSyncEnroll_RegisterProvisioningFailureDoesNotFailEnrolment(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := t.Context()

	// Exhaust every name CreateRegisterForEnrolment would try for "Till 2":
	// the base name plus every numbered suffix up to its bound.
	posRepo := data.NewPOSRepo(dp.Db)
	if _, err := posRepo.CreateRegister(ctx, "Till 2", nil); err != nil {
		t.Fatalf("seed base name: %v", err)
	}
	for i := 2; i <= 50; i++ {
		if _, err := posRepo.CreateRegister(ctx, fmt.Sprintf("Till 2 (%d)", i), nil); err != nil {
			t.Fatalf("seed suffix %d: %v", i, err)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll-token",
		strings.NewReader("url=http://192.168.1.10:8080"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	marker := `<code style="user-select:all">`
	start := strings.Index(body, marker)
	if start == -1 {
		t.Fatalf("expected an enrolment code, got %s", body)
	}
	start += len(marker)
	code := body[start : start+strings.Index(body[start:], "</code>")]
	_, token, err := decodeEnrollCode(code)
	if err != nil {
		t.Fatalf("decode enrolment code: %v", err)
	}

	enrollBody, _ := json.Marshal(map[string]string{"token": token, "name": "Till 2"})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/sync/enroll", strings.NewReader(string(enrollBody)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected enrolment to still succeed (fail open) when register "+
			"provisioning can't find a free name, got %d: %s", rec.Code, rec.Body.String())
	}
	var enrollResp struct {
		Data struct {
			TillID     string `json:"till_id"`
			Bearer     string `json:"bearer"`
			RegisterID string `json:"register_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &enrollResp); err != nil {
		t.Fatal(err)
	}
	if enrollResp.Data.TillID == "" || enrollResp.Data.Bearer == "" {
		t.Fatalf("till must still be enrolled despite the provisioning failure, got %+v", enrollResp.Data)
	}
	if enrollResp.Data.RegisterID != "" {
		t.Fatalf("expected an empty register_id on a provisioning failure, got %q", enrollResp.Data.RegisterID)
	}

	// The one-time token was consumed either way — the manager does not get
	// a free retry, but they also aren't forced to mint a fresh code: the
	// till already joined and just needs a register assigned manually.
	tills, err := data.NewTillsRepo(dp.Db).ListTills(ctx)
	if err != nil {
		t.Fatalf("ListTills: %v", err)
	}
	found := false
	for _, till := range tills {
		if till.ID == enrollResp.Data.TillID {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected the till to still be enrolled, got %+v", tills)
	}
}

func TestSyncEnroll_RejectsInvalidOrExpiredToken(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newSyncAPITestDeps(t)

	body, _ := json.Marshal(map[string]string{"token": "never-issued", "name": "Till X"})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for an unknown token, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestSyncEnrollToken_RequiresManager(t *testing.T) {
	// UT_AUTH intentionally left unset/on: getSessionUserID/role checks
	// apply, and no session is present, so this must be forbidden.
	mux, _ := newSyncAPITestDeps(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll-token", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without a manager session, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestSyncPromote_RequiresConfirmationAndActualReplicaState(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newSyncAPITestDeps(t)

	// Missing/wrong confirmation text.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/promote", strings.NewReader("confirm=nope"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without the exact confirmation phrase, got %d: %s", rec.Code, rec.Body.String())
	}

	// Correct confirmation, but this till isn't a replica (no sync.primary_url
	// set) — promoting a primary that's already a primary is nonsensical.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/sync/promote", strings.NewReader("confirm=PROMOTE"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 promoting a till that isn't a replica, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ut-docs#557: a cashier session denied sync_management gets past the gate
// with a valid manager approver PIN, replaying the "confirm" field the
// elevation dialog's hidden input carried — proceeds as the approver, and
// the audit trail records both the approver and the originally-blocked
// cashier (dual attribution).
func TestSyncPromote_ElevatesOnValidApproverPIN(t *testing.T) {
	mux, dp := newSyncAPITestDeps(t)
	dp.AuthSvc = auth.NewService(dp.Db)
	authRepo := data.NewAuthRepo(dp.Db)
	posRepo := data.NewPOSRepo(dp.Db)
	ctx := t.Context()

	mgrID, err := authRepo.CreateUser(ctx, "mgr-promote", "Promote Manager", "manager")
	if err != nil {
		t.Fatalf("create manager: %v", err)
	}
	hash, err := auth.HashPIN("918273")
	if err != nil {
		t.Fatalf("hash pin: %v", err)
	}
	if err := authRepo.SetUserPIN(ctx, mgrID, hash); err != nil {
		t.Fatalf("set pin: %v", err)
	}
	// audit_log.blocked_actor_id has a real FK to users(id); the session
	// injected below via auth.WithUser needs a matching real row. CreateUser
	// assigns its own id (a UUID) independent of the username passed in, so
	// the injected session must use the id it returns, not the username.
	blockedID, err := authRepo.CreateUser(ctx, "blocked-cashier", "Blocked Cashier", "cashier")
	if err != nil {
		t.Fatalf("create blocked cashier: %v", err)
	}
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatalf("seed replica identity: %v", err)
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodPost, "/api/sync/promote",
		strings.NewReader("confirm=PROMOTE&override_pin=918273")), auth.User{ID: blockedID, Role: "cashier"})
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "✓") {
		t.Fatalf("expected a success indicator, got: %s", rec.Body.String())
	}

	entries, err := posRepo.ListAudit(ctx, data.AuditFilters{Action: "till_promoted"})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected exactly one till_promoted entry, got %+v", entries)
	}
	if entries[0].ActorID != mgrID {
		t.Fatalf("ActorID = %q, want the approver %q", entries[0].ActorID, mgrID)
	}
	if entries[0].BlockedActorID != blockedID {
		t.Fatalf("BlockedActorID = %q, want the originally-blocked session user %q", entries[0].BlockedActorID, blockedID)
	}
}

func TestSyncSnapshot_RequiresAuth(t *testing.T) {
	mux, _ := newSyncAPITestDeps(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/sync/snapshot", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without a bearer, got %d", rec.Code)
	}
}

// ut-docs#426: the snapshot handed to a joining replica is a full-DB copy,
// and its tills table used to carry EVERY enrolled till's real bearer_hash
// (the sync-auth secret) — the joining till held every sibling's secret from
// the moment of join. The served snapshot must have bearer_hash NULLed for
// every row, while the primary's live DB keeps the real values.
func TestSyncSnapshot_RedactsOtherTillsBearerHash(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	primary, primaryPath := newSyncDepsWithPath(t, "primary.db")
	pmux := http.NewServeMux()
	registerSyncAPI(pmux, primary)

	// Two enrolled tills with real (non-NULL) bearer hashes: the caller
	// itself plus a sibling whose secret is the one at stake.
	ctx := context.Background()
	tillsRepo := data.NewTillsRepo(primary.Db)
	callerBearer := "tok-caller"
	if _, err := tillsRepo.InsertTill(ctx, "Caller Till", hashBearer(callerBearer)); err != nil {
		t.Fatal(err)
	}
	if _, err := tillsRepo.InsertTill(ctx, "Sibling Till", hashBearer("tok-sibling")); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/sync/snapshot", nil)
	req.Header.Set("Authorization", "Bearer "+callerBearer)
	pmux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 fetching the snapshot, got %d: %s", rec.Code, rec.Body.String())
	}

	// What the replica receives, opened as SQLite.
	served := filepath.Join(t.TempDir(), "served-snapshot.db")
	if err := os.WriteFile(served, rec.Body.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sdb, err := sql.Open("sqlite", served)
	if err != nil {
		t.Fatalf("open served snapshot: %v", err)
	}
	defer sdb.Close()
	var total, withHash int
	if err := sdb.QueryRow(`SELECT COUNT(*) FROM tills`).Scan(&total); err != nil {
		t.Fatalf("count tills in served snapshot: %v", err)
	}
	if err := sdb.QueryRow(`SELECT COUNT(*) FROM tills WHERE bearer_hash IS NOT NULL`).Scan(&withHash); err != nil {
		t.Fatalf("count bearer_hash in served snapshot: %v", err)
	}
	if total != 2 {
		t.Fatalf("expected the till roster (2 rows) in the served snapshot, got %d", total)
	}
	if withHash != 0 {
		t.Errorf("served snapshot leaks %d real bearer_hash value(s) — a joining replica would hold every sibling till's sync secret (ut-docs#426)", withHash)
	}

	// The primary's live DB must be untouched — both real hashes intact.
	var live int
	if err := primary.Db.QueryRow(`SELECT COUNT(*) FROM tills WHERE bearer_hash IS NOT NULL`).Scan(&live); err != nil {
		t.Fatal(err)
	}
	if live != 2 {
		t.Errorf("primary's live tills table mutated: %d rows with bearer_hash, want 2", live)
	}
	_ = primaryPath
}

func TestSyncJoin_RejectsGarbageCode(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newSyncAPITestDeps(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/join", strings.NewReader("code=not-json&name=Till+2"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for an unparseable join code, got %d: %s", rec.Code, rec.Body.String())
	}
}

// --- joinPrimary: the replica-side "join a shop via QR" flow ---

// newSyncDepsWithPath builds a Deps backed by a real on-disk SQLite file
// (so db.Snapshot's VACUUM INTO and the staged restore/identity files have a
// real DBPath to work against) using the simplified seedForPages schema. It
// returns the Deps and the DB path so tests can inspect the staged
// restore-pending.db / replica-identity.json that a join writes.
func newSyncDepsWithPath(t *testing.T, name string) (*common.Deps, string) {
	t.Helper()
	chdirRoot(t)
	path := filepath.Join(t.TempDir(), name)
	// ut-docs#1676: this used to be its own raw sql.Open + hand-rolled
	// schema (via seedForPages, which built the whole schema itself before
	// that card). seedForPages now only inserts fixture rows on top of a
	// REAL migrated schema, so this needs the same appdb.Open path
	// openPagesTestDB uses — same physical on-disk file at path either way,
	// so db.Snapshot's VACUUM INTO and the staged restore/identity files
	// still work against it unchanged.
	// ut-docs#7091: start from the package's migrated template (as
	// openPagesTestDB does) so Open only verifies the ledger instead of
	// replaying every migration (~0.45 s a call, 95 call sites).
	if err := os.WriteFile(path, realDBTemplate(t), 0o600); err != nil {
		t.Fatalf("clone template db: %v", err)
	}
	migrated, err := appdb.Open(path)
	if err != nil {
		t.Fatalf("open+migrate sqlite: %v", err)
	}
	db := migrated.DB
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	// ut-docs#878: same disposable-scratch reasoning as openPagesTestDB —
	// single-connection, t.TempDir()-scoped, nothing durable to lose. Skips
	// the default rollback-journal fsync-on-commit that hung this package's
	// test binary under contended CI-runner I/O.
	if _, err := db.Exec(`PRAGMA journal_mode = MEMORY`); err != nil {
		t.Fatalf("journal_mode: %v", err)
	}
	if _, err := db.Exec(`PRAGMA synchronous = OFF`); err != nil {
		t.Fatalf("synchronous: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)

	cfg := &config.Config{
		Theme:   "default",
		DBPath:  path,
		Locales: config.Locales{Currency: "GBP", TaxRateBP: 2000},
		Marketplace: config.MarketplaceConfig{
			EndpointURL: "http://localhost:8081",
		},
	}
	pm, err := plugins.Init(t.Context(), cfg, db)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	dp := &common.Deps{
		Cfg:      cfg,
		Db:       db,
		State:    state,
		Menu:     []common.MenuItem{{Href: "/", Label: "Home"}},
		Pm:       pm,
		Settings: settings.NewStore(db),
	}
	return dp, path
}

// issueEnrolCode drives the primary's POST /api/sync/enroll-token and pulls
// the embedded QR payload back out — this is exactly the JSON blob a replica
// would scan/paste as its join code, and it carries a live one-time token in
// the primary's in-memory store.
func issueEnrolCode(t *testing.T, mux http.Handler, primaryURL string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll-token",
		strings.NewReader("url="+primaryURL))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("issue enrol token: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	marker := `<code style="user-select:all">`
	start := strings.Index(body, marker)
	if start == -1 {
		t.Fatalf("could not find the enrol code in %q", body)
	}
	start += len(marker)
	end := strings.Index(body[start:], "</code>")
	if end == -1 {
		t.Fatalf("could not find closing </code> in %q", body)
	}
	return body[start : start+end]
}

func TestSyncJoin_FullFlow_StagesRestoreAndIdentity(t *testing.T) {
	t.Setenv("UT_AUTH", "off")

	// Primary: a real till serving the enrol + snapshot surface over HTTP.
	primary, _ := newSyncDepsWithPath(t, "primary.db")
	if err := primary.Settings.Set(t.Context(), "store.name", "Corner Shop"); err != nil {
		t.Fatalf("set store name: %v", err)
	}
	pmux := http.NewServeMux()
	registerSyncAPI(pmux, primary)
	srv := httptest.NewServer(pmux)
	t.Cleanup(srv.Close)

	// The join code the manager would paste on the replica: a live one-time
	// token bound to THIS primary's URL.
	code := issueEnrolCode(t, pmux, srv.URL)

	// Replica: independent DB + DBPath; drive its POST /api/sync/join.
	replica, replicaPath := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerSyncAPI(rmux, replica)

	rec := httptest.NewRecorder()
	form := "code=" + url.QueryEscape(code) + "&name=Till+2"
	req := httptest.NewRequest(http.MethodPost, "/api/sync/join", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rmux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on a successful join, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Corner Shop") {
		t.Fatalf("expected the primary's shop name echoed back on join, got %q", rec.Body.String())
	}

	// The snapshot must have been downloaded and staged as the pending
	// restore that applies on the next restart.
	if !appdb.PendingRestore(replicaPath) {
		t.Fatalf("expected a staged restore-pending.db after a successful join")
	}
	// ut-docs#426: the staged DB the replica will boot from must NOT carry
	// any till's real bearer_hash — the snapshot is redacted before serving.
	stagedPath := filepath.Join(filepath.Dir(replicaPath), "restore-pending.db")
	staged, err := sql.Open("sqlite", stagedPath)
	if err != nil {
		t.Fatalf("open staged restore: %v", err)
	}
	defer staged.Close()
	var leaked int
	if err := staged.QueryRow(`SELECT COUNT(*) FROM tills WHERE bearer_hash IS NOT NULL`).Scan(&leaked); err != nil {
		t.Fatalf("count bearer_hash in staged restore: %v", err)
	}
	if leaked != 0 {
		t.Errorf("staged restore leaks %d real bearer_hash value(s) to the joining replica (ut-docs#426)", leaked)
	}
	// And the replica identity (its own bearer/prefix/name) staged alongside.
	idRaw, err := os.ReadFile(appdb.ReplicaIdentityPath(replicaPath))
	if err != nil {
		t.Fatalf("expected a staged replica-identity.json: %v", err)
	}
	var id appdb.ReplicaIdentity
	if err := json.Unmarshal(idRaw, &id); err != nil {
		t.Fatalf("parse staged identity: %v", err)
	}
	if id.PrimaryURL != srv.URL {
		t.Fatalf("expected staged primary_url %q, got %q", srv.URL, id.PrimaryURL)
	}
	if id.Bearer == "" || id.TillID == "" {
		t.Fatalf("expected a staged bearer + till id, got %+v", id)
	}
	if id.TillName != "Till 2" {
		t.Fatalf("expected the joining till's name staged, got %q", id.TillName)
	}
	// Primary is till 1; the first replica numbers from 2 (receipt prefixes).
	if id.ReceiptPrefix != "2-" {
		t.Fatalf("expected receipt prefix 2- for the first replica, got %q", id.ReceiptPrefix)
	}

	// The join was audited on the replica.
	var n int
	if err := replica.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'joined_primary'`).Scan(&n); err != nil {
		t.Fatalf("query audit: %v", err)
	}
	if n != 1 {
		t.Fatalf("expected one joined_primary audit row, got %d", n)
	}
}

func TestSyncJoin_PrimaryUnreachable(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	replica, replicaPath := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerSyncAPI(rmux, replica)

	// A well-formed code pointing at a port nothing is listening on.
	code := `{"url":"http://127.0.0.1:1","token":"whatever"}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/join",
		strings.NewReader("code="+url.QueryEscape(code)+"&name=Till+2"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rmux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 when the primary is unreachable, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "reach the main till") {
		t.Fatalf("expected a 'cannot reach the primary' message, got %q", rec.Body.String())
	}
	if appdb.PendingRestore(replicaPath) {
		t.Fatalf("a failed join must not stage a restore")
	}
}

func TestSyncJoin_PrimaryRejectsEnrolment(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	primary, _ := newSyncDepsWithPath(t, "primary.db")
	pmux := http.NewServeMux()
	registerSyncAPI(pmux, primary)
	srv := httptest.NewServer(pmux)
	t.Cleanup(srv.Close)

	replica, replicaPath := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerSyncAPI(rmux, replica)

	// A code with a token the primary never issued: enrol returns 403.
	code := `{"url":"` + srv.URL + `","token":"never-issued-token"}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/join",
		strings.NewReader("code="+url.QueryEscape(code)+"&name=Till+2"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rmux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 when the primary rejects the token, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "The main till refused this code") {
		t.Fatalf("expected an enrolment-refused message, got %q", rec.Body.String())
	}
	if appdb.PendingRestore(replicaPath) {
		t.Fatalf("a refused enrolment must not stage a restore")
	}
}

func TestSyncJoin_SnapshotDownloadFails(t *testing.T) {
	t.Setenv("UT_AUTH", "off")

	// A stub primary that enrols fine but 500s on the snapshot fetch — the
	// replica must surface the failure and stage NOTHING (offline-first: no
	// half-applied restore).
	stub := http.NewServeMux()
	stub.HandleFunc("POST /api/sync/enroll", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"till_id":   "till-stub",
				"bearer":    "stub-bearer",
				"shop_name": "Stub Shop",
				"till_no":   2,
			},
			"error": nil,
		})
	})
	stub.HandleFunc("GET /api/sync/snapshot", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "snapshot boom", http.StatusInternalServerError)
	})
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)

	replica, replicaPath := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerSyncAPI(rmux, replica)

	code := `{"url":"` + srv.URL + `","token":"tok"}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/join",
		strings.NewReader("code="+url.QueryEscape(code)+"&name=Till+2"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rmux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 when the snapshot download fails, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "snapshot download failed") {
		t.Fatalf("expected a snapshot-download-failed message, got %q", rec.Body.String())
	}
	if appdb.PendingRestore(replicaPath) {
		t.Fatalf("a failed snapshot download must not leave a staged restore")
	}
	if _, err := os.Stat(appdb.ReplicaIdentityPath(replicaPath)); err == nil {
		t.Fatalf("a failed snapshot download must not stage a replica identity")
	}
}

// TestFriendlyJoinError_TranslatesEachKind pins the ut-docs#36 fix: every
// joinPrimary/completeJoin failure kind renders through httpx.T instead of
// leaking its Go-side locale key or English wording, and a kind carrying a
// dynamic detail (a URL, a wrapped network error) interpolates it into the
// locale string's %s placeholder — the same fmt.Sprintf(httpx.T(...), v)
// convention catalog.error.barcode_conflict already uses.
func TestFriendlyJoinError_TranslatesEachKind(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		key    string
		detail string // "" if the locale string has no placeholder
	}{
		{"bad code", &joinError{kind: joinErrBadCode}, "tills.join_error.bad_code", ""},
		{"request failed", &joinError{kind: joinErrRequestFailed, detail: "boom"}, "tills.join_error.request_failed", "boom"},
		{"unreachable", &joinError{kind: joinErrUnreachable, detail: "dial tcp: connect refused"}, "tills.join_error.unreachable", "dial tcp: connect refused"},
		{"not a till", &joinError{kind: joinErrNotATill, detail: "http://10.0.0.5:8080"}, "tills.join_error.not_a_till", "http://10.0.0.5:8080"},
		{"cloud code", &joinError{kind: joinErrCloudCode}, "tills.join_error.cloud_code", ""},
		{"refused", &joinError{kind: joinErrRefused}, "tills.join_error.refused", ""},
		{"snapshot failed", &joinError{kind: joinErrSnapshotFailed, detail: "500 Internal Server Error"}, "tills.join_error.snapshot_failed", "500 Internal Server Error"},
		{"stage snapshot failed", &joinError{kind: joinErrStageSnapshotFailed, detail: "boom"}, "tills.join_error.stage_snapshot_failed", "boom"},
		{"stage identity failed", &joinError{kind: joinErrStageIdentityFailed, detail: "boom"}, "tills.join_error.stage_identity_failed", "boom"},
		{"need address", &joinError{kind: joinErrNeedAddress}, "tills.join_error.need_address", ""},
		{"bad address", &joinError{kind: joinErrBadAddress}, "tills.join_error.bad_address", ""},
		{"too many attempts", &joinError{kind: joinErrTooManyAttempts}, "tills.join_error.too_many_attempts", ""},
		{"tls only", &joinError{kind: joinErrTLSOnly}, "tills.join_error.tls_only", ""},
		{"satellite tls only", &joinError{kind: joinErrSatelliteTLSOnly}, "tills.join_error.satellite_tls_only", ""},
		{"main no tls", &joinError{kind: joinErrSatelliteNoTLS}, "tills.join_error.main_no_tls", ""},
	}
	for _, locale := range []string{"en", "ar", "fa", "tr"} {
		for _, tt := range tests {
			t.Run(locale+"/"+tt.name, func(t *testing.T) {
				want := httpx.T(locale, tt.key)
				if tt.detail != "" {
					want = fmt.Sprintf(want, tt.detail)
				}
				if want == tt.key {
					t.Fatalf("locale key %q has no translation for %q (httpx.T fell back to the key itself)", tt.key, locale)
				}
				if got := friendlyJoinError(locale, tt.err); got != want {
					t.Errorf("friendlyJoinError(%q, %v) = %q, want %q", locale, tt.err, got, want)
				}
			})
		}
	}
}

// TestFriendlyJoinError_FallsBackForUnclassifiedErrors covers the defensive
// branch: a plain (non-*joinError) error is shown translated, its own
// Error() text substituted into the fallback locale string's %s placeholder
// — not panicking, not an empty string, and (ut-docs#1544) not raw English
// leaking straight through untranslated either, which is what this test
// used to pin before the fix.
func TestFriendlyJoinError_FallsBackForUnclassifiedErrors(t *testing.T) {
	err := fmt.Errorf("some other failure")
	for _, locale := range []string{"en", "ar", "fa", "tr"} {
		t.Run(locale, func(t *testing.T) {
			want := fmt.Sprintf(httpx.T(locale, "tills.join_error.unexpected"), "some other failure")
			if got := friendlyJoinError(locale, err); got != want {
				t.Errorf("friendlyJoinError(%q, %v) = %q, want %q", locale, err, got, want)
			}
		})
	}
}

// TestSyncJoin_ErrorsAreLocalized drives the real HTTP handler end-to-end
// with a non-English locale and proves the ut-docs#36 bug is actually
// fixed: the raw English error must not leak, and the operator's own
// locale's translation must appear instead.
func TestSyncJoin_ErrorsAreLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	replica, replicaPath := newSyncDepsWithPath(t, "replica.db")
	rmux := http.NewServeMux()
	registerSyncAPI(rmux, replica)

	// A well-formed code pointing at a port nothing is listening on —
	// same "unreachable" case as TestSyncJoin_PrimaryUnreachable, but
	// requested in Farsi.
	code := `{"url":"http://127.0.0.1:1","token":"whatever"}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/join?lang=fa",
		strings.NewReader("code="+url.QueryEscape(code)+"&name=Till+2"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rmux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 when the primary is unreachable, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "cannot reach") {
		t.Fatalf("a fa-locale till must not show the English error text, got %q", body)
	}
	wantPrefix := strings.SplitN(httpx.T("fa", "tills.join_error.unreachable"), "%s", 2)[0]
	if !strings.Contains(body, wantPrefix) {
		t.Fatalf("expected the fa translation %q to appear, got %q", wantPrefix, body)
	}
	if appdb.PendingRestore(replicaPath) {
		t.Fatalf("a failed join must not stage a restore")
	}
}

func TestTillsPage_RequiresManager(t *testing.T) {
	mux, _ := newSyncAPITestDeps(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/tills/section/others", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected a 403 for a non-manager on the section fragment, got %d", rec.Code)
	}
	// The old page URL sends a non-manager to Settings, as it always did.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tills", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings" {
		t.Fatalf("GET /tills for a non-manager = %d -> %q, want 303 /settings", rec.Code, rec.Header().Get("Location"))
	}
}

func TestTillsPage_ListsEnrolledTills(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	tillsRepo := data.NewTillsRepo(dp.Db)
	if _, err := tillsRepo.InsertTill(ctx, "Front Till", hashBearer("tok-abc")); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/tills/section/others", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Front Till") {
		t.Fatalf("expected the enrolled till listed, got body without it")
	}
}

// GET /tills shows the primary till itself in the Enrolled list (ut-docs#396)
// when this device IS the primary (SyncPrimaryURL empty) — the common single
// -till-shop case, which previously showed nothing at all in that card.
func TestTillsPage_ShowsPrimaryTillWhenThisDeviceIsThePrimary(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	if err := dp.Settings.Set(context.Background(), "till.name", "Front Counter"); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/tills/section/others", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Front Counter") {
		t.Fatalf("expected the primary's own name in the Enrolled list, got body without it: %s", rec.Body.String())
	}
}

// ut-docs#405: on a replica, till.name is NOT a fabrication — it's synced
// down verbatim from the primary (till.name isn't in
// PerTillSettingPrefixes), so it genuinely IS the primary's own name. The
// row must render, but tagged "(the primary)" rather than "(this till)" —
// the replica is not that till.
func TestTillsPage_ShowsPrimaryRowTaggedAsPrimaryWhenViewingFromAReplica(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	if err := dp.Settings.Set(ctx, "till.name", "Front Counter"); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://192.168.1.10:8080"); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/tills/section/others", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Front Counter") {
		t.Fatalf("expected a replica to show the synced primary name, got body without it: %s", body)
	}
	if !strings.Contains(body, "("+httpx.T("en", "tills.the_primary")+")") {
		t.Fatalf("expected the primary row tagged as \"the main till\" (not \"this till\") on a replica, got: %s", body)
	}
}

// ut-docs#405: the shop's till roster now syncs to every replica
// (adminTables), so a replica's own row appears in .Tills too (the
// primary enrols it there at join time) — it must be tagged "(this
// till)" by matching sync.till_id, same idea TestTillsPage_
// ShowsPrimaryRowTaggedAsPrimaryWhenViewingFromAReplica applies to the
// primary's own row.
func TestTillsPage_TagsThisTillWithinSyncedRosterOnAReplica(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	tillsRepo := data.NewTillsRepo(dp.Db)
	selfID, err := tillsRepo.InsertTill(ctx, "Back Counter", hashBearer("tok-self"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tillsRepo.InsertTill(ctx, "Till 3", hashBearer("tok-sibling")); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://192.168.1.10:8080"); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, "sync.till_id", selfID); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/tills/section/others", nil)
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, "Back Counter") || !strings.Contains(body, "Till 3") {
		t.Fatalf("expected both the shop's tills listed on the replica, got: %s", body)
	}
	if !strings.Contains(body, "Back Counter <span class=\"muted\">(this till)</span>") {
		t.Fatalf("expected the replica's own row tagged (this till), got: %s", body)
	}
	if strings.Contains(body, "Till 3 <span class=\"muted\">(this till)</span>") {
		t.Fatalf("a sibling till must not be tagged (this till): %s", body)
	}
}

// ut-docs#405: revoke is primary-authoritative — a replica's own local
// DELETE would look like it worked (row disappears, HX-Refresh) but
// silently reverts on the next admin-bundle pull, since the shop-wide
// roster only really changes on the primary. The button must not even
// render on a replica.
func TestTillsPage_HidesRevokeButtonOnAReplica(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	tillsRepo := data.NewTillsRepo(dp.Db)
	if _, err := tillsRepo.InsertTill(ctx, "Till 3", hashBearer("tok-sibling")); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://192.168.1.10:8080"); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/tills/section/add?need=join", nil)
	mux.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "/revoke") {
		t.Fatalf("a replica must not offer a revoke action: %s", rec.Body.String())
	}
}

// Backend enforcement independent of the UI hiding the button above —
// never trust the template alone for a primary-authoritative write.
func TestRevokeTill_RejectedOnAReplica(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	tillsRepo := data.NewTillsRepo(dp.Db)
	id, err := tillsRepo.InsertTill(ctx, "Till 3", hashBearer("tok-sibling"))
	if err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://192.168.1.10:8080"); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/tills/"+id+"/revoke", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 rejecting a revoke attempted on a replica, got %d: %s", rec.Code, rec.Body.String())
	}
	list, err := tillsRepo.ListTills(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("expected the till to survive a rejected revoke, got %d rows", len(list))
	}
}

// ut-docs#405 (independent review finding): enrolling is the other half of
// the revoke guard — a code minted on a replica would enrol the new till
// against this replica's own local, non-authoritative tills table instead
// of the shop's real primary, and it would silently lose access on the
// next admin-bundle pull. The QR/code card must not even render there.
func TestTillsPage_HidesAddTillCardOnAReplica(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://192.168.1.10:8080"); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/tills/section/add?need=join", nil)
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if strings.Contains(body, "/api/sync/enroll-token") {
		t.Fatalf("a replica must not offer to enrol a new till against itself: %s", body)
	}
	// The "join another shop" / LAN-discovery cards are a different flow
	// (this device joining someone ELSE, not someone joining this device)
	// and must still render.
	if !strings.Contains(body, "/api/sync/join") {
		t.Fatalf("expected the join-an-existing-shop form to still render on a replica: %s", body)
	}
}

// Backend enforcement independent of the UI hiding the card above.
func TestEnrolTokenAndEnroll_RejectedOnAReplica(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://192.168.1.10:8080"); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll-token", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 rejecting enroll-token issued on a replica, got %d: %s", rec.Code, rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/api/sync/enroll", strings.NewReader(`{"token":"whatever","name":"New Till"}`))
	req2.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("expected 409 rejecting enroll attempted on a replica, got %d: %s", rec2.Code, rec2.Body.String())
	}

	tillsRepo := data.NewTillsRepo(dp.Db)
	list, err := tillsRepo.ListTills(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("expected no till to have been enrolled against the replica, got %d rows", len(list))
	}
}

// --- pairing code is opaque, not raw JSON (issue #7) ---

func TestEnrollCode_RoundTripOpaque(t *testing.T) {
	code := encodeEnrollCode("http://192.168.1.10:8080", "tok-abc123")
	// The manual code the manager reads/pastes must NOT leak the JSON
	// internals a customer/staffer shouldn't see or mistype.
	for _, bad := range []string{"{", "}", "\"", "token", "http", "url"} {
		if strings.Contains(code, bad) {
			t.Fatalf("enroll code leaks %q: %s", bad, code)
		}
	}
	url, tok, err := decodeEnrollCode(code)
	if err != nil || url != "http://192.168.1.10:8080" || tok != "tok-abc123" {
		t.Fatalf("round-trip failed: url=%q tok=%q err=%v", url, tok, err)
	}
}

func TestDecodeEnrollCode_LegacyRawJSON(t *testing.T) {
	// A QR/paste from a not-yet-upgraded primary is raw JSON — still accept it.
	url, tok, err := decodeEnrollCode(`{"url":"http://10.0.0.9:8080","token":"legacy"}`)
	if err != nil || url != "http://10.0.0.9:8080" || tok != "legacy" {
		t.Fatalf("legacy JSON decode failed: url=%q tok=%q err=%v", url, tok, err)
	}
}

func TestDecodeEnrollCode_Rejects(t *testing.T) {
	for _, bad := range []string{"", "   ", "not-a-code", "eyJ4IjoxfQ", `{"url":"","token":""}`, `{"url":"x"}`} {
		if _, _, err := decodeEnrollCode(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

// ut-docs#362. A till's kiosk browser runs against http://127.0.0.1:8080, so
// the pairing code minted from the main till's OWN touchscreen used to embed
// 127.0.0.1 — and the joining till then dialled itself. It failed in about a
// millisecond with "primary refused the enrolment (code used or expired?)",
// which blames the code, so the shop owner regenerates it and fails
// identically, forever. Reported from the field exactly that way.
func TestAdvertisableHostNeverReturnsLoopback(t *testing.T) {
	// Whatever this machine's real LAN address is, it must not be loopback —
	// that is the whole point. Skip only if the box genuinely has no network.
	lan, err := lanIPv4()
	if err != nil {
		t.Skipf("no non-loopback interface available: %v", err)
	}
	if net.ParseIP(lan) == nil || net.ParseIP(lan).IsLoopback() {
		t.Fatalf("lanIPv4() = %q, want a real non-loopback IPv4", lan)
	}

	for _, host := range []string{
		"127.0.0.1:8080", // the kiosk browser's own URL — the reported case
		"localhost:8080",
		"[::1]:8080",
		"127.0.0.1",
	} {
		got, err := advertisableHost(host)
		if err != nil {
			t.Fatalf("advertisableHost(%q): %v", host, err)
		}
		h, _, splitErr := net.SplitHostPort(got)
		if splitErr != nil {
			h = got
		}
		ip := net.ParseIP(h)
		if ip == nil {
			t.Fatalf("advertisableHost(%q) = %q, not an IP", host, got)
		}
		if ip.IsLoopback() {
			t.Errorf("advertisableHost(%q) = %q — a pairing code carrying this "+
				"tells the joining till to dial ITSELF (ut-docs#362)", host, got)
		}
		// The port must survive, or the code points at the wrong port.
		if strings.Contains(host, ":8080") && !strings.HasSuffix(got, ":8080") {
			t.Errorf("advertisableHost(%q) = %q, lost the port", host, got)
		}
	}
}

// A host a peer can already dial must be passed through untouched — rewriting
// it would break the normal case (a manager pairing from their phone/laptop,
// where r.Host is already the till's LAN address or a hostname).
func TestAdvertisableHostLeavesReachableHostsAlone(t *testing.T) {
	for _, host := range []string{"192.168.1.167:8080", "till-1.local:8080", "10.0.0.5"} {
		got, err := advertisableHost(host)
		if err != nil {
			t.Fatalf("advertisableHost(%q): %v", host, err)
		}
		if got != host {
			t.Errorf("advertisableHost(%q) = %q, want it unchanged", host, got)
		}
	}
}

// ut-docs#557 review Fix 4: input validation must run BEFORE the elevation
// check on /api/sync/promote too — a denied session with a bad confirmation
// phrase gets a plain 400 immediately, not the elevation dialog first.
// UT_AUTH left at its default (auth ON) so the cashier session is genuinely
// denied sync_management, exercising the exact ordering this fix pins down.
func TestSyncPromote_ValidatesBeforeElevating(t *testing.T) {
	mux, _ := newSyncAPITestDeps(t)

	req := auth.WithUser(httptest.NewRequest(http.MethodPost, "/api/sync/promote",
		strings.NewReader("confirm=nope")), auth.User{ID: "blocked-cashier", Role: "cashier"})
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a bad confirmation phrase (validated before elevation), got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "elevation-dialog") {
		t.Fatalf("expected NO elevation prompt for a request that fails input validation, got: %s", rec.Body.String())
	}
}

// --- ut-docs#946 (924 increment 4): raw err.Error() leaks now route through
// common.LogAndLocalizedError (the page-route case below, GET /tills, has
// since moved to httpx.RenderError per ut-docs#1663). Each test below
// forces a REAL failure (a dropped table, a read-only connection, a file
// blocking a directory MkdirAll needs, or oversized real input, never a
// mock/stub repo) at one specific call site and asserts the localized
// message appears while the raw SQL/Go error text does not.
//
// Line 261 (advertisableHost's lanIPv4 failure inside POST
// /api/sync/enroll-token) is not covered by a forced-failure test here:
// reaching it requires a machine with NO non-loopback network interface at
// all, which this sandbox (and any normal CI runner with a Docker bridge or
// similar) does not have and cannot be made to have from within a Go unit
// test without mocking net.Interfaces() — the exact kind of fake this
// sweep's TDD bar rules out. Same justified-skip class as increment 2's
// four unreachable buttons_api.go ui.NewRenderer sites. The call site is
// still fixed (routed through common.LogAndLocalizedError with the new
// sync.error.no_lan_address key, preserving its 409 status).

func TestTillsPage_ListFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	if _, err := dp.Db.Exec(`DROP TABLE tills`); err != nil {
		t.Fatalf("drop tills: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/ui/tills/section/add?need=join", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "sync.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "no such table") {
		t.Fatalf("raw SQL error leaked into the response: %q", body)
	}
}

// qrcode.Encode genuinely fails ("content too long to encode") when the
// encoded QR payload exceeds its capacity — a real, operator-reachable
// failure via an oversized "url" override, not a mock.
func TestSyncEnrollToken_QRTooLargeFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newSyncAPITestDeps(t)

	hugeURL := "http://" + strings.Repeat("x", 5000) + ".example:8080"
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll-token",
		strings.NewReader("url="+url.QueryEscape(hugeURL)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "sync.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "content too long to encode") {
		t.Fatalf("raw QR-encode error leaked into the response: %q", body)
	}
}

// Dropping the tills table now fails inside the ut-docs#1264 name-uniqueness
// check, which runs BEFORE InsertTill and reads the same table — so this test
// covers that query's failure path and is named for it. InsertTill's own
// failure path keeps dedicated coverage in the test below (independent review
// finding: without the split, the enrolment write's 500 path would have been
// silently shadowed and no longer tested by anything).
func TestSyncEnroll_NameCheckFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)

	token := issueEnrolCode(t, mux, "http://192.168.1.10:8080")
	_, tok, err := decodeEnrollCode(token)
	if err != nil {
		t.Fatalf("decode enrol code: %v", err)
	}

	if _, err := dp.Db.Exec(`DROP TABLE tills`); err != nil {
		t.Fatalf("drop tills: %v", err)
	}

	enrollBody, _ := json.Marshal(map[string]string{"token": tok, "name": "Till 2"})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll", strings.NewReader(string(enrollBody)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "sync.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "no such table") {
		t.Fatalf("raw SQL error leaked into the response: %q", body)
	}
}

// A BEFORE INSERT trigger fails the enrolment WRITE while leaving the
// name-uniqueness SELECT working, so the request genuinely reaches
// InsertTill — a real database failure, not a mock. Asserts the same
// contract as above: 500, localized text, no raw SQL error in the body.
func TestSyncEnroll_InsertTillFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)

	token := issueEnrolCode(t, mux, "http://192.168.1.10:8080")
	_, tok, err := decodeEnrollCode(token)
	if err != nil {
		t.Fatalf("decode enrol code: %v", err)
	}

	if _, err := dp.Db.Exec(`CREATE TRIGGER tills_block_insert BEFORE INSERT ON tills
BEGIN SELECT RAISE(ABORT, 'tills insert blocked by test trigger'); END`); err != nil {
		t.Fatalf("create blocking trigger: %v", err)
	}

	enrollBody, _ := json.Marshal(map[string]string{"token": tok, "name": "Till 2"})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll", strings.NewReader(string(enrollBody)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when InsertTill fails, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "sync.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "blocked by test trigger") {
		t.Fatalf("raw SQL error leaked into the response: %q", body)
	}
	// The name check must have passed (the table is readable and empty) —
	// otherwise this would be the previous test over again.
	tills, err := data.NewTillsRepo(dp.Db).ListTills(context.Background())
	if err != nil {
		t.Fatalf("list tills: %v", err)
	}
	if len(tills) != 0 {
		t.Fatalf("a failed InsertTill must leave no till row, got %+v", tills)
	}
}

// --- ut-docs#1264: enrolment rejects a duplicate till name ---

// enrollWithName drives POST /api/sync/enroll with a fresh one-time token
// and the given name, returning the recorder for assertions.
func enrollWithName(t *testing.T, mux *http.ServeMux, name string) *httptest.ResponseRecorder {
	t.Helper()
	code := issueEnrolCode(t, mux, "http://192.168.1.10:8080")
	_, tok, err := decodeEnrollCode(code)
	if err != nil {
		t.Fatalf("decode enrol code: %v", err)
	}
	enrollBody, _ := json.Marshal(map[string]string{"token": tok, "name": name})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll", strings.NewReader(string(enrollBody)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	return rec
}

// enrollWithNameApproved enrols with a token a manager approved for approvedFor
// (a pending_pairings row carrying the token), as the approve flow does.
func enrollWithNameApproved(t *testing.T, mux *http.ServeMux, dp *common.Deps, name, approvedFor string) *httptest.ResponseRecorder {
	t.Helper()
	code := issueEnrolCode(t, mux, "http://192.168.1.10:8080")
	_, tok, err := decodeEnrollCode(code)
	if err != nil {
		t.Fatalf("decode enrol code: %v", err)
	}
	pr := data.NewPairingRepo(dp.Db)
	id, err := pr.CreatePendingRequestWithRole(context.Background(), approvedFor, strings.Repeat("a", 64), data.TillRoleAdditional, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := pr.ApproveWithRole(context.Background(), id, tok, "", time.Hour); err != nil {
		t.Fatal(err)
	}
	enrollBody, _ := json.Marshal(map[string]string{"token": tok, "name": name})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll", strings.NewReader(string(enrollBody)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	return rec
}

// enrolApprovedForDevice enrols with a token a manager approved for a request
// that named deviceID (requester_device_id), as the real approve flow does.
func enrolApprovedForDevice(t *testing.T, mux *http.ServeMux, dp *common.Deps, name, deviceID string) *httptest.ResponseRecorder {
	t.Helper()
	code := issueEnrolCode(t, mux, "http://192.168.1.10:8080")
	_, tok, err := decodeEnrollCode(code)
	if err != nil {
		t.Fatalf("decode enrol code: %v", err)
	}
	pr := data.NewPairingRepo(dp.Db)
	id, err := pr.CreatePendingRequestForDevice(context.Background(), name, strings.Repeat("a", 64), data.TillRoleAdditional, "", deviceID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := pr.ApproveWithRole(context.Background(), id, tok, "", time.Hour); err != nil {
		t.Fatal(err)
	}
	return enrolForTest(t, mux, tok, name, deviceID)
}

func TestSyncEnroll_RejectsDuplicateSiblingName(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	tillsRepo := data.NewTillsRepo(dp.Db)
	sibling, err := tillsRepo.InsertTill(ctx, "Till 2", hashBearer("tok-sibling"))
	if err != nil {
		t.Fatalf("seed sibling till: %v", err)
	}
	// ut-docs#7057: only a till seen just now counts as a different LIVE
	// device; a stale one is replaced (TestSyncEnroll_SameNameStaleTillIsReplaced).
	if err := tillsRepo.TouchLastSeen(ctx, sibling); err != nil {
		t.Fatalf("touch sibling: %v", err)
	}

	for _, name := range []string{"Till 2", "till 2"} { // exact + case-insensitive
		rec := enrollWithName(t, mux, name)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("enrolling duplicate name %q: expected 422, got %d: %s", name, rec.Code, rec.Body.String())
		}
		want := httpx.T("en", "sync.error.name_taken")
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("expected the localized message %q, got %q", want, rec.Body.String())
		}
	}

	tills, err := tillsRepo.ListTills(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tills) != 1 {
		t.Fatalf("a rejected enrolment must not insert a row: expected 1 till, got %d (%+v)", len(tills), tills)
	}
}

func TestSyncEnroll_RejectsPrimaryOwnName(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	if err := dp.Settings.Set(ctx, "till.name", "Front Counter"); err != nil {
		t.Fatalf("set till.name: %v", err)
	}

	rec := enrollWithName(t, mux, "front counter") // case-insensitive vs the primary's own name
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("enrolling with the primary's own name: expected 422, got %d: %s", rec.Code, rec.Body.String())
	}
	want := httpx.T("en", "sync.error.name_taken")
	if !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("expected the localized message %q, got %q", want, rec.Body.String())
	}

	tills, err := data.NewTillsRepo(dp.Db).ListTills(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tills) != 0 {
		t.Fatalf("a rejected enrolment must not insert a row, got %+v", tills)
	}
}

// Regression: a genuinely unique name still enrols exactly as before.
func TestSyncEnroll_UniqueNameStillSucceeds(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	tillsRepo := data.NewTillsRepo(dp.Db)
	if _, err := tillsRepo.InsertTill(ctx, "Till 2", hashBearer("tok-sibling-2")); err != nil {
		t.Fatalf("seed sibling till: %v", err)
	}

	rec := enrollWithName(t, mux, "Till 3")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 enrolling a unique name, got %d: %s", rec.Code, rec.Body.String())
	}
	tills, err := tillsRepo.ListTills(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tills) != 2 {
		t.Fatalf("expected 2 tills after a unique-name enrolment, got %d (%+v)", len(tills), tills)
	}
}

// Regression: an empty name still defaults to "till" and succeeds when
// "till" is not already taken.
func TestSyncEnroll_DefaultNameStillSucceeds(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)

	rec := enrollWithName(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 enrolling with the default name, got %d: %s", rec.Code, rec.Body.String())
	}
	tills, err := data.NewTillsRepo(dp.Db).ListTills(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tills) != 1 || tills[0].Name != "till" {
		t.Fatalf("expected one till named %q, got %+v", "till", tills)
	}
}

// db.RedactedJoinSnapshot -> Snapshot -> BackupDir's os.MkdirAll fails when
// a regular FILE already occupies the backups directory's path — same real
// filesystem-collision technique increment 1's backup_api.go tests used.
func TestSyncSnapshot_BackupDirFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	dp, dbPath := newSyncDepsWithPath(t, "primary.db")
	mux := http.NewServeMux()
	registerSyncAPI(mux, dp)

	tillsRepo := data.NewTillsRepo(dp.Db)
	bearer := "tok-snapshot-fail"
	if _, err := tillsRepo.InsertTill(context.Background(), "Snapshot Till", hashBearer(bearer)); err != nil {
		t.Fatalf("seed till: %v", err)
	}

	backupsPath := filepath.Join(filepath.Dir(dbPath), "backups")
	if err := os.WriteFile(backupsPath, []byte("blocking file"), 0o644); err != nil {
		t.Fatalf("create blocking file: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/sync/snapshot", nil)
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "sync.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "backup dir") || strings.Contains(body, "not a directory") {
		t.Fatalf("raw filesystem error leaked into the response: %q", body)
	}
}

func TestRevokeTill_DeleteFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	tillsRepo := data.NewTillsRepo(dp.Db)
	id, err := tillsRepo.InsertTill(context.Background(), "Revoke Fail Till", hashBearer("tok-revoke-fail"))
	if err != nil {
		t.Fatalf("seed till: %v", err)
	}

	if _, err := dp.Db.Exec(`DROP TABLE tills`); err != nil {
		t.Fatalf("drop tills: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/sync/tills/"+id+"/revoke", strings.NewReader("override_pin="+dataAPITestManagerPIN))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "sync.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "no such table") {
		t.Fatalf("raw SQL error leaked into the response: %q", body)
	}
}

// ClearReplicaIdentity's DELETE fails on a read-only connection while the
// earlier sync.primary_url SELECT (both the input-validation check and
// SyncPrimaryURL itself) still succeeds.
func TestSyncPromote_ClearIdentityFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	if err := dp.Settings.Set(context.Background(), "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatalf("seed replica identity: %v", err)
	}

	if _, err := dp.Db.Exec(`PRAGMA query_only = ON`); err != nil {
		t.Fatalf("set query_only: %v", err)
	}
	t.Cleanup(func() { _, _ = dp.Db.Exec(`PRAGMA query_only = OFF`) })

	req := httptest.NewRequest(http.MethodPost, "/api/sync/promote", strings.NewReader("confirm=PROMOTE"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "sync.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "readonly database") {
		t.Fatalf("raw SQL error leaked into the response: %q", body)
	}
}

// TestSyncPromote_KeepsOwnTillName covers ut-docs#3025: promoting a replica
// used to delete sync.till_name outright, leaving till.name (shop-wide,
// data.ShopWideSettingPrefixes) holding the OLD main till's name that had
// synced down. After promotion the till must report its OWN name, not the
// old main till's.
func TestSyncPromote_KeepsOwnTillName(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatalf("seed replica identity: %v", err)
	}
	if err := dp.Settings.Set(ctx, "sync.till_name", "Back Office"); err != nil {
		t.Fatalf("seed sync.till_name: %v", err)
	}
	// The shop-wide till.name still holds the old main till's name, synced
	// down before this replica was promoted.
	if err := dp.Settings.Set(ctx, "till.name", "Front Counter"); err != nil {
		t.Fatalf("seed till.name: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/sync/promote", strings.NewReader("confirm=PROMOTE"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	if val, ok, err := dp.Settings.Get(ctx, "till.name"); err != nil || !ok || val != "Back Office" {
		t.Fatalf("expected till.name = %q after promote, got val=%q ok=%v err=%v", "Back Office", val, ok, err)
	}
	if _, ok, _ := dp.Settings.Get(ctx, "sync.primary_url"); ok {
		t.Fatal("expected sync.primary_url cleared after promote")
	}
	if _, ok, _ := dp.Settings.Get(ctx, "sync.till_name"); ok {
		t.Fatal("expected sync.till_name cleared after promote")
	}
	if name := enroll.DeviceName(ctx, dp.Settings); name != "Back Office" {
		t.Fatalf("expected enroll.DeviceName = %q after promote, got %q", "Back Office", name)
	}
}

// TestSyncPromote_BlankTillNameClearsOldMainName covers ut-docs#3030: with no
// sync.till_name to carry over, the shop-wide till.name (still the OLD main
// till's name, synced down) must be cleared rather than left standing, so
// the newly promoted till falls back to its translated default name instead
// of continuing to report the old main till's name.
func TestSyncPromote_BlankTillNameClearsOldMainName(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatalf("seed replica identity: %v", err)
	}
	// The shop-wide till.name still holds the old main till's name, synced
	// down before this replica was promoted. No sync.till_name is seeded.
	if err := dp.Settings.Set(ctx, "till.name", "Front Counter"); err != nil {
		t.Fatalf("seed till.name: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/sync/promote", strings.NewReader("confirm=PROMOTE"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Blank, not deleted: shop-wide settings reach joined tills only as
	// upserts, so a blank value propagates where a deleted row would not.
	if val, ok, _ := dp.Settings.Get(ctx, "till.name"); !ok || val != "" {
		t.Fatalf("expected till.name set blank after promote, got val=%q ok=%v", val, ok)
	}
	if got, want := tillNameOrDefault(ctx, dp, "en"), httpx.T("en", "setup.till_name.default"); got != want {
		t.Fatalf("expected tillNameOrDefault = %q after promote, got %q", want, got)
	}
	if _, ok, _ := dp.Settings.Get(ctx, "sync.primary_url"); ok {
		t.Fatal("expected sync.primary_url cleared after promote")
	}
	if name := enroll.DeviceName(ctx, dp.Settings); name != "" {
		t.Fatalf("expected enroll.DeviceName = %q after promote, got %q", "", name)
	}
}

// --- ut-docs#1501: the "show pairing code" half of the pairing failure.
//
// The comment above (ut-docs#946) recorded this path as untestable without
// mocking net.Interfaces(). internal/lanip now owns that enumeration and
// exposes a seam, so the case a real Android till hits every single time is
// covered here for real — no fake repo, no fake HTTP, just "this device has
// no LAN address", which is what Android's denied enumeration looks like.

func TestSyncEnrollToken_NoLANAddressRendersAVisibleMessage(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newSyncAPITestDeps(t)

	prev := lanipIPv4
	lanipIPv4 = func() (string, error) {
		return "", errors.New("this till has no network address other than loopback")
	}
	t.Cleanup(func() { lanipIPv4 = prev })

	// The Host an Android WebView always presents: its own loopback.
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll-token", nil)
	req.Host = "127.0.0.1:41234"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	// 200, because htmx does not swap non-2xx: the 409 this used to answer
	// reached the operator as a blank panel and nothing else, which is
	// precisely the bug report ("I press show pair code but it didn't show
	// anything").
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 — htmx discards non-2xx and the operator sees nothing", rec.Code)
	}
	body := rec.Body.String()
	// Escaped, because the message is written into HTML — compare like for
	// like rather than loosening the assertion to a substring of a word.
	if want := html.EscapeString(httpx.T("en", "sync.error.no_lan_address")); !strings.Contains(body, want) {
		t.Fatalf("body %q does not contain the localized reason %q", body, want)
	}
	if strings.Contains(body, "<img") {
		t.Fatal("minted a QR code anyway — a code carrying an undialable address is worse than none")
	}
}

// The other half of the same bug: with a LAN address available, a loopback
// Host must still produce a dialable code rather than an error.
func TestSyncEnrollToken_LoopbackHostStillMintsADialableCode(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newSyncAPITestDeps(t)

	prev := lanipIPv4
	lanipIPv4 = func() (string, error) { return "192.168.1.136", nil }
	t.Cleanup(func() { lanipIPv4 = prev })

	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll-token", nil)
	req.Host = "127.0.0.1:41234"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	code := rec.Body.String()
	if !strings.Contains(code, "<img") {
		t.Fatalf("expected a QR code in the response, got %q", code)
	}
	if strings.Contains(code, "127.0.0.1") {
		t.Fatalf("the rendered code still mentions loopback: %q", code)
	}
}

// TestSyncPromote_PromotedTillAdvertisesOwnDiscoveryID covers ut-docs#5893: a
// joined till holds its main till's lan_discovery.till_id (shop-wide
// setting). After promote, discovery.TillID must be a fresh id (what the
// advertiser, verification codes and primary proof use) while the cloud id
// (discovery.ReportedTillID) is unchanged.
func TestSyncPromote_PromotedTillAdvertisesOwnDiscoveryID(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	const oldID = "old-main-till-id"
	for k, v := range map[string]string{
		"sync.primary_url":                 "http://primary.example",
		"sync.till_id":                     "cloud-till-T",
		data.LANDiscoveryTillIDSettingsKey: oldID,
	} {
		if err := dp.Settings.Set(ctx, k, v); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/api/sync/promote", strings.NewReader("confirm=PROMOTE"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	repo := data.NewSettingsRepo(dp.Db)
	id, err := discovery.TillID(ctx, repo)
	if err != nil {
		t.Fatalf("discovery.TillID: %v", err)
	}
	if id == oldID {
		t.Fatalf("promoted till still uses the old main till's discovery id %q", oldID)
	}
	if _, err := uuid.Parse(id); err != nil {
		t.Fatalf("expected a UUID discovery id, got %q: %v", id, err)
	}
	if rid, err := discovery.ReportedTillID(ctx, repo); err != nil || rid != "cloud-till-T" {
		t.Fatalf("ReportedTillID = %q err=%v, want the kept cloud id cloud-till-T", rid, err)
	}
}

// ut-docs#7057: re-pairing a name that is already enrolled, from a till not
// seen lately, replaces the enrolment (same id, same receipt prefix, no
// rename, no duplicate row) instead of failing name_taken.
func TestSyncEnroll_SameNameStaleTillIsReplaced(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	tillsRepo := data.NewTillsRepo(dp.Db)
	oldID, _, oldPrefix, err := tillsRepo.EnrolTillPrefix(ctx, "Bar tablet", hashBearer("old-bearer"), data.TillRoleAdditional, "")
	if err != nil {
		t.Fatal(err)
	}
	rec := enrollWithNameApproved(t, mux, dp, "bar tablet", "Bar tablet")
	if rec.Code != http.StatusOK {
		t.Fatalf("re-pairing a stale enrolment: status %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Data struct {
			TillID  string `json:"till_id"`
			Bearer  string `json:"bearer"`
			Prefix  string `json:"receipt_prefix"`
			Replace bool   `json:"replaced"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Data.TillID != oldID || out.Data.Prefix != oldPrefix || !out.Data.Replace {
		t.Fatalf("answer = %+v, want till %s, prefix %s, replaced true", out.Data, oldID, oldPrefix)
	}
	list, _ := tillsRepo.ListTills(ctx)
	if len(list) != 1 {
		t.Fatalf("tills = %d (%+v), want exactly 1: a replace never adds a row", len(list), list)
	}
	if _, ok, _ := tillsRepo.TillByBearerHashAt(ctx, hashBearer("old-bearer"), time.Now()); ok {
		t.Fatal("the old device's bearer still works after it was replaced")
	}
	if _, ok, _ := tillsRepo.TillByBearerHashAt(ctx, hashBearer(out.Data.Bearer), time.Now()); !ok {
		t.Fatal("the new bearer does not resolve")
	}
}

// ut-docs#7057 review: a replace needs a manager's approval of THIS name. A
// typed code, or a token approved for another device name, never takes over an
// enrolled till; a satellite's name over plain HTTP is refused outright.
func TestSyncEnroll_ReplaceNeedsApprovalOfThatName(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	tillsRepo := data.NewTillsRepo(dp.Db)
	oldID, _, _, err := tillsRepo.EnrolTillPrefix(ctx, "Bar tablet", hashBearer("old-bearer"), data.TillRoleAdditional, "")
	if err != nil {
		t.Fatal(err)
	}
	if rec := enrollWithName(t, mux, "Bar tablet"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a code with no approval replaced a till: %d %s", rec.Code, rec.Body.String())
	}
	if rec := enrollWithNameApproved(t, mux, dp, "Bar tablet", "Phone 3"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a token approved for another name replaced a till: %d %s", rec.Code, rec.Body.String())
	}
	if _, ok, _ := tillsRepo.TillByBearerHashAt(ctx, hashBearer("old-bearer"), time.Now()); !ok {
		t.Fatal("the enrolled till lost its bearer without an approved replace")
	}
	// A seen-lately till is never replaced, approved or not.
	if err := tillsRepo.TouchLastSeen(ctx, oldID); err != nil {
		t.Fatal(err)
	}
	if rec := enrollWithNameApproved(t, mux, dp, "Bar tablet", "Bar tablet"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a live till was replaced: %d", rec.Code)
	}
}

func TestSyncEnroll_ReplaceOfSatelliteNameOverPlainHTTPIsRefused(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	if _, _, _, err := data.NewTillsRepo(dp.Db).EnrolTillPrefix(ctx, "Kiosk", hashBearer("k"), data.TillRoleSatellite, ""); err != nil {
		t.Fatal(err)
	}
	rec := enrollWithNameApproved(t, mux, dp, "Kiosk", "Kiosk")
	if rec.Code == http.StatusOK {
		t.Fatalf("a satellite's enrolment was replaced over plain HTTP: %s", rec.Body.String())
	}
}

func mintEnrolTokenForTest(t *testing.T, mux *http.ServeMux) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll-token", strings.NewReader("url=http://192.168.1.10:8080"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	marker := `<code style="user-select:all">`
	start := strings.Index(body, marker)
	if start == -1 {
		t.Fatalf("expected an enrolment code, got %s", body)
	}
	start += len(marker)
	_, token, err := decodeEnrollCode(body[start : start+strings.Index(body[start:], "</code>")])
	if err != nil {
		t.Fatalf("decode enrolment code: %v", err)
	}
	return token
}

func enrolForTest(t *testing.T, mux *http.ServeMux, token, name, deviceID string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"token": token, "name": name, "device_id": deviceID})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll", strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	return rec
}

// T7 / AC15 (ut-docs#7097): a till that joins again under a NEW name (same
// device id, not seen lately) keeps its row: one row, new name, same id. A
// different device adds a row and never touches another device's row.
func TestSyncEnroll_RenameKeepsTheRowForTheSameDevice(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	repo := data.NewTillsRepo(dp.Db)
	const dev = "till-77777777-7777-4777-8777-777777777777"
	if rec := enrolForTest(t, mux, mintEnrolTokenForTest(t, mux), "Phone", dev); rec.Code != http.StatusOK {
		t.Fatalf("first enrol: %d %s", rec.Code, rec.Body.String())
	}
	// ut-docs#7654: the body's id is not recorded; the proof (fleet backfill)
	// is what gives the row its device id.
	if _, ok, _ := repo.TillByDeviceID(t.Context(), dev); ok {
		t.Fatal("the self-asserted device id was recorded")
	}
	phone, _, _ := repo.TillByName(t.Context(), "Phone")
	if _, err := repo.BackfillDeviceIDs(t.Context(), map[string]string{phone.ID: dev}); err != nil {
		t.Fatal(err)
	}
	first, ok, err := repo.TillByDeviceID(t.Context(), dev)
	if err != nil || !ok || first.Name != "Phone" {
		t.Fatalf("first row: %+v ok=%v err=%v", first, ok, err)
	}
	// Live (seen a minute ago): a rename join must not take the row over.
	if _, err := dp.Db.Exec(`UPDATE tills SET last_seen_at = ? WHERE id = ?`, time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), first.ID); err != nil {
		t.Fatal(err)
	}
	rec := enrolForTest(t, mux, mintEnrolTokenForTest(t, mux), "Phone live copy", "till-99999999-9999-4999-8999-999999999999")
	if rec.Code != http.StatusOK {
		t.Fatalf("other device: %d %s", rec.Code, rec.Body.String())
	}
	if again, _, _ := repo.TillByDeviceID(t.Context(), dev); again.ID != first.ID || again.Name != "Phone" {
		t.Fatalf("row of the live device changed: %+v", again)
	}
	if list, _ := repo.ListTills(t.Context()); len(list) != 2 {
		t.Fatalf("tills = %+v, want 2 (a different device adds a row)", list)
	}
	var out struct {
		Data struct {
			TillID string `json:"till_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if err := repo.DeleteTill(t.Context(), out.Data.TillID); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`UPDATE tills SET last_seen_at = ? WHERE id = ?`, time.Now().Add(-48*time.Hour).UTC().Format(time.RFC3339), first.ID); err != nil {
		t.Fatal(err)
	}
	// Review 2026-11-27: a self-asserted device id with a typed/QR token (no
	// manager approval that named this device) never takes the quiet row over.
	if rec := enrolForTest(t, mux, mintEnrolTokenForTest(t, mux), "Phone renamed", dev); rec.Code != http.StatusOK {
		t.Fatalf("unapproved enrol: %d %s", rec.Code, rec.Body.String())
	}
	if row, _, _ := repo.TillByDeviceID(t.Context(), dev); row.ID != first.ID || row.Name != "Phone" {
		t.Fatalf("an unapproved enrol took the quiet row: %+v", row)
	}
	// The manager-approved request of THAT device does.
	// Remove the extra row of the unapproved enrol by id, never by list
	// position (the list order of two same-second rows is not defined).
	for _, row := range func() []data.TillRow { l, _ := repo.ListTills(t.Context()); return l }() {
		if row.ID != first.ID {
			if err := repo.DeleteTill(t.Context(), row.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if rec := enrolApprovedForDevice(t, mux, dp, "Phone renamed", dev); rec.Code != http.StatusOK {
		t.Fatalf("rename enrol: %d %s", rec.Code, rec.Body.String())
	}
	list, _ := repo.ListTills(t.Context())
	if len(list) != 1 || list[0].ID != first.ID || list[0].Name != "Phone renamed" {
		t.Fatalf("tills = %+v, want ONE row %s named %q", list, first.ID, "Phone renamed")
	}
}
