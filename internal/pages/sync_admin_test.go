package pages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/catalogtypes"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/settings"
)

// registerSyncAdmin's GET /api/sync/admin dumps every adminTable
// (internal/data/sync_admin_repo.go) — some of those tables (related_items,
// shortcut_buttons, translation_overrides) don't exist in the simplified
// seedForPages schema used elsewhere in this package, so these tests use a
// REAL, fully migrated database (like internal/data/sync_admin_repo_test.go
// does) rather than seedForPages.
func newMigratedSyncDeps(t *testing.T, name string) *common.Deps {
	t.Helper()
	chdirRoot(t)
	d := openPagesTestDB(t)
	t.Cleanup(func() { d.Close() })

	cfg := &config.Config{
		Theme:   "default",
		Locales: config.Locales{Currency: "GBP", Locale: "en", TaxRateBP: 2000},
		// CompiledDefaultLocale mirrors Locales.Locale here, same as
		// config.Init() sets them identically at boot (ut-docs#1892) —
		// LoadRuntimeConfig is what diverges them in production by
		// overwriting Locales.Locale with the persisted store.locale; this
		// fixture never calls it, so both fields legitimately still agree.
		CompiledDefaultLocale: "en",
		Marketplace: config.MarketplaceConfig{
			EndpointURL: "http://localhost:8081",
		},
	}
	pm, err := plugins.Init(t.Context(), cfg, d)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	state := common.LoadState(t.Context(), settings.NewStore(d), cfg)
	return &common.Deps{
		Cfg:      cfg,
		Db:       d,
		State:    state,
		Menu:     []common.MenuItem{{Href: "/", Label: "Home"}},
		BaseMenu: []common.MenuItem{{Href: "/", Label: "Home"}},
		Pm:       pm,
		Settings: settings.NewStore(d),
	}
}

// withinLast already has coverage in sync_api_test.go (TestWithinLast).

// --- registerSyncAdmin: GET /api/sync/admin ---

func TestSyncAdminAPI_RejectsUnauthorized(t *testing.T) {
	dp := newMigratedSyncDeps(t, "primary.db")
	mux := http.NewServeMux()
	registerSyncAdmin(mux, dp)

	req := httptest.NewRequest(http.MethodGet, "/api/sync/admin", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with no bearer, got %d", rec.Code)
	}
}

func TestSyncAdminAPI_FullBundleThenUnchangedOnMatchingFingerprint(t *testing.T) {
	dp := newMigratedSyncDeps(t, "primary.db")
	ctx := t.Context()
	if _, err := data.NewTillsRepo(dp.Db).InsertTill(ctx, "Replica 1", hashBearer("token-abc")); err != nil {
		t.Fatalf("enrol till: %v", err)
	}
	if _, err := data.NewCatalogRepo(dp.Db).CreateItem(ctx, catalogtypes.ItemInput{
		Name: "Admin Sync Widget", BasePrice: 500, IsActive: true,
	}); err != nil {
		t.Fatalf("seed item: %v", err)
	}

	mux := http.NewServeMux()
	registerSyncAdmin(mux, dp)

	get := func(query string) (int, adminBundleResponse) {
		req := httptest.NewRequest(http.MethodGet, "/api/sync/admin"+query, nil)
		req.Header.Set("Authorization", "Bearer token-abc")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var out struct {
			Data adminBundleResponse `json:"data"`
		}
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode response: %v (body=%s)", err, rec.Body.String())
			}
		}
		return rec.Code, out.Data
	}

	code, first := get("")
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	if first.Unchanged {
		t.Fatalf("expected a full bundle on first fetch (no ?have=), got Unchanged=true")
	}
	items, ok := first.Bundle.Tables["items"]
	if !ok || len(items) == 0 {
		t.Fatalf("expected the seeded item in the dumped bundle's items table, got %+v", first.Bundle.Tables["items"])
	}

	code, second := get("?have=" + first.Version)
	if code != http.StatusOK {
		t.Fatalf("expected 200 on the matching-fingerprint poll, got %d", code)
	}
	if !second.Unchanged {
		t.Fatalf("expected Unchanged=true when ?have= matches the current fingerprint")
	}
	if len(second.Bundle.Tables) != 0 {
		t.Fatalf("expected no bundle payload on an unchanged poll, got %+v", second.Bundle.Tables)
	}
}

// --- registerSyncAdmin: GET /ui/sync-chip ---

func TestSyncChip_ReplicaMode(t *testing.T) {
	t.Setenv("UT_AUTH", "off") // ut-docs#3079: the chip links only for sync_management; this test is about the manager's chip (cashier: sync_chip_cashier_test.go).
	dp := newMigratedSyncDeps(t, "replica.db")
	initPagesI18n(t)
	ctx := t.Context()
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatalf("set primary_url: %v", err)
	}
	if err := dp.Settings.Set(ctx, "sync.till_name", "Front Till"); err != nil {
		t.Fatalf("set till_name: %v", err)
	}
	// A paired replica holds its bearer and till id (ut-docs#5162: without
	// them the chip says "join again").
	for k, v := range map[string]string{"sync.bearer": "b", "sync.till_id": "t"} {
		if err := dp.Settings.Set(ctx, k, v); err != nil {
			t.Fatalf("set %s: %v", k, err)
		}
	}

	mux := http.NewServeMux()
	registerSyncAdmin(mux, dp)

	req := httptest.NewRequest(http.MethodGet, "/ui/sync-chip", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/sync-chip: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// No sync.last_contact_at ever set -> not fresh -> "warn" class + offline marker.
	if !strings.Contains(body, `sync-chip warn`) {
		t.Fatalf("expected a stale replica (no last_contact_at) to render class=warn, got %q", body)
	}
	if !strings.Contains(body, "Front Till") {
		t.Fatalf("expected the configured till_name label, got %q", body)
	}
	// ut-docs#408: the primary's own URL is cross-device data — it must
	// never leak into the chip's rendered HTML (the #390-class risk this
	// card guards against), regardless of whether a handler still passes
	// it into the template's data map.
	if strings.Contains(body, "http://primary.example") {
		t.Fatalf("replica chip must never render the primary's URL, got %q", body)
	}
	// ut-docs#405: was a bare <span>, not clickable at all.
	// ut-docs#1539: and it is a rail MENU BUTTON now, so the link carries the
	// same nav-toggle dress as every other rail item.
	if !strings.Contains(body, `<a href="/settings#settings-tills-others"`) {
		t.Fatalf("expected the replica chip to be a clickable link to the local /tills page, got %q", body)
	}
	// ut-docs#1539: the ONE rail item ut-docs#1423 missed — was a bare "⇅"
	// emoji, now the same .nav-toggle + inline-SVG-icon pattern as every
	// other rail control, with an offline badge dot instead of a trailing
	// "⚠" glyph appended to the label text.
	if strings.Contains(body, "⇅") || strings.Contains(body, "⚠") {
		t.Fatalf("expected no emoji glyph left in the rail chip, got %q", body)
	}
	if !strings.Contains(body, `class="nav-toggle"`) {
		t.Fatalf("expected the replica chip to render as a rail .nav-toggle, got %q", body)
	}
	if !strings.Contains(body, `class="nav-badge"`) {
		t.Fatalf("expected an offline badge dot on the icon for a stale/offline replica, got %q", body)
	}

	if err := dp.Settings.Set(ctx, "sync.last_contact_at", time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("set last_contact_at: %v", err)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `sync-chip ok`) {
		t.Fatalf("expected a fresh replica to render class=ok, got %q", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `class="nav-badge"`) {
		t.Fatalf("expected NO badge dot once the replica is fresh/online, got %q", rec.Body.String())
	}
}

// ut-docs#5162: a restored copy has no bearer: warn state, a badge, and the
// join-again words instead of "following".
func TestSyncChip_ReplicaWithoutBearerSaysRejoin(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	dp := newMigratedSyncDeps(t, "restored.db")
	initPagesI18n(t)
	ctx := t.Context()
	for k, v := range map[string]string{
		"sync.primary_url":     "http://primary.example",
		"sync.till_name":       "Front Till",
		"sync.last_contact_at": time.Now().UTC().Format(time.RFC3339), // fresh: would read ok if paired
	} {
		if err := dp.Settings.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	registerSyncAdmin(mux, dp)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/sync-chip", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `sync-chip warn`) {
		t.Fatalf("an unpaired replica must render class=warn, got %q", body)
	}
	if !strings.Contains(body, "Join the main till again") {
		t.Fatalf("expected the rejoin title/aria, got %q", body)
	}
	if !strings.Contains(body, `class="nav-badge"`) {
		t.Fatalf("expected the badge dot, got %q", body)
	}
	if !strings.Contains(body, `href="/settings#settings-tills-others"`) {
		t.Fatalf("expected a link to /tills, got %q", body)
	}
}

func TestSyncChip_PrimaryModeNoTills(t *testing.T) {
	dp := newMigratedSyncDeps(t, "primary.db")
	mux := http.NewServeMux()
	registerSyncAdmin(mux, dp)

	req := httptest.NewRequest(http.MethodGet, "/ui/sync-chip", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("expected an empty chip when this till is a primary with no enrolled replicas, got %q", rec.Body.String())
	}
}

func TestSyncChip_PrimaryModeWithTills(t *testing.T) {
	t.Setenv("UT_AUTH", "off") // ut-docs#3079: the chip links only for sync_management; this test is about the manager's chip (cashier: sync_chip_cashier_test.go).
	dp := newMigratedSyncDeps(t, "primary.db")
	initPagesI18n(t)
	ctx := t.Context()
	if err := dp.Settings.Set(ctx, "till.name", "Front Counter"); err != nil {
		t.Fatalf("set till.name: %v", err)
	}
	tills := data.NewTillsRepo(dp.Db)
	if _, err := tills.InsertTill(ctx, "Replica 1", hashBearer("token-abc")); err != nil {
		t.Fatalf("enrol till: %v", err)
	}

	mux := http.NewServeMux()
	registerSyncAdmin(mux, dp)

	// Never authenticated yet -> last_seen_at is NULL -> stale -> warn.
	req := httptest.NewRequest(http.MethodGet, "/ui/sync-chip", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `sync-chip warn`) {
		t.Fatalf("expected an unseen enrolled till to render class=warn, got %q", rec.Body.String())
	}
	// ut-docs#1729 (was ut-docs#1539): the stale-roster warn path used to
	// reach the badge through `{{ if or .quarantined (eq .class "warn") }}`,
	// and this assertion required it to. That coupling IS the bug — an
	// offline satellite is not a request to approve, and the dot it lit
	// could never be cleared. The badge is now driven by actionable state
	// only (pending pairing / quarantine), and the stale state is stated as
	// TEXT instead — asserted right below, because the independent review
	// established that without it the case has no signal at all (the warn
	// class is an unstyled hook and the old title never mentioned offline).
	if strings.Contains(rec.Body.String(), `class="nav-badge"`) {
		t.Fatalf("expected NO badge dot for a stale (never-seen) enrolled till with nothing to action, got %q", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "1 offline") {
		t.Fatalf("expected the stale till stated as text on the chip, got %q", rec.Body.String())
	}

	// TillByBearerHash bumps last_seen_at as a side effect of authenticating
	// (see syncTill / registerSyncAdmin's admin-bundle endpoint) -- simulate
	// a real replica poll to freshen it.
	if _, ok, err := tills.TillByBearerHashAt(ctx, hashBearer("token-abc"), time.Now()); err != nil || !ok {
		t.Fatalf("authenticate till: ok=%v err=%v", ok, err)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `sync-chip ok`) {
		t.Fatalf("expected a just-seen enrolled till to render class=ok, got %q", rec.Body.String())
	}
	// ut-docs#405: used to render only a bare count ("1 tills"), with no
	// way to read the primary's own name at all.
	if !strings.Contains(rec.Body.String(), "Front Counter") {
		t.Fatalf("expected the primary's own name in the chip label, got %q", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `<a href="/settings#settings-tills-others"`) {
		t.Fatalf("expected the primary chip to stay a clickable link to /tills, got %q", rec.Body.String())
	}
	// ut-docs#1539: the ONE rail item ut-docs#1423 missed — was a bare "⇅"
	// emoji, now the same .nav-toggle + inline-SVG-icon pattern as every
	// other rail control.
	if strings.Contains(rec.Body.String(), "⇅") || strings.Contains(rec.Body.String(), "⚠") {
		t.Fatalf("expected no emoji glyph left in the rail chip, got %q", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `class="nav-toggle"`) {
		t.Fatalf("expected the primary chip to render as a rail .nav-toggle, got %q", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `class="nav-badge"`) {
		t.Fatalf("expected NO badge dot once the enrolled till is fresh/online, got %q", rec.Body.String())
	}
	// ut-docs#1539: "1 Kassen"/"1 tills" — a single enrolled till must use
	// the singular form ("1 till<", checked against the closing tag right
	// after so "1 tills" — which also contains "1 till" as a substring —
	// can't false-pass this).
	if !strings.Contains(rec.Body.String(), "1 till<") {
		t.Fatalf("expected the singular form for a count of 1, got %q", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "1 tills") {
		t.Fatalf("expected NOT the plural form for a count of 1, got %q", rec.Body.String())
	}
}

// ut-docs#1729: the badge dot means "something needs a human to action it",
// not "the fleet is not fully healthy". A satellite that is merely stale or
// switched off is status — it is already carried by class=warn, the title and
// the aria-label — and nothing an operator does on /tills can clear it, so a
// dot for that state is a notification that can never be dismissed. The
// product owner reported exactly that: a permanent orange dot with no pending
// request behind it.
//
// This is the DEFAULT shape of a real shop whose satellite is off overnight,
// so it needs its own test rather than riding on the fresh-till assertions in
// TestSyncChip_PrimaryModeWithTills: stale roster, zero pending, zero
// quarantined => class=warn, but NO badge.
func TestSyncChip_PrimaryModeStaleTillAloneShowsNoBadge(t *testing.T) {
	t.Setenv("UT_AUTH", "off") // ut-docs#3079: the chip links only for sync_management; this test is about the manager's chip (cashier: sync_chip_cashier_test.go).
	dp := newMigratedSyncDeps(t, "primary-stale-no-badge.db")
	initPagesI18n(t)
	ctx := t.Context()
	tills := data.NewTillsRepo(dp.Db)
	// Never authenticated -> last_seen_at NULL -> stale, the same state a
	// satellite powered down overnight reaches.
	if _, err := tills.InsertTill(ctx, "Replica 1", hashBearer("token-stale")); err != nil {
		t.Fatalf("enrol till: %v", err)
	}

	mux := http.NewServeMux()
	registerSyncAdmin(mux, dp)
	req := httptest.NewRequest(http.MethodGet, "/ui/sync-chip", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	body := rec.Body.String()
	// The state itself is unchanged and still surfaced -- this card narrows
	// the BADGE only, it does not make the chip forget the till is offline.
	if !strings.Contains(body, `sync-chip warn`) {
		t.Fatalf("expected a stale enrolled till to still render class=warn, got %q", body)
	}
	if strings.Contains(body, `class="nav-badge"`) {
		t.Fatalf("expected NO badge dot for a stale till with no pending pairing and no quarantine, got %q", body)
	}
	// ...but the state must not become invisible either. Removing the dot
	// without this would have left an offline satellite with no signal
	// anywhere in the rail: .sync-chip's warn class carries no styling of
	// its own, and sync.chip_tills_title never mentioned offline.
	if !strings.Contains(body, "1 offline") {
		t.Fatalf("expected the offline count stated as text on the chip, got %q", body)
	}
	if !strings.Contains(body, "one or more are offline") {
		t.Fatalf("expected the accessible name/title to name the offline state, got %q", body)
	}
}

// ut-docs#1539: a second enrolled till must use the plural form — the
// literal "1 Kassen"/"1 tills" bug report was about the count=1 case
// reading wrong, but a bare, unconditional plural key was ALSO wrong for
// English ("1 tills"), so the fix (real one/other keys) needs coverage on
// both sides of the boundary, not just the count=1 case.
func TestSyncChip_PrimaryModeWithMultipleTills(t *testing.T) {
	t.Setenv("UT_AUTH", "off") // ut-docs#3079: the chip links only for sync_management; this test is about the manager's chip (cashier: sync_chip_cashier_test.go).
	dp := newMigratedSyncDeps(t, "primary-multi.db")
	initPagesI18n(t)
	ctx := t.Context()
	tills := data.NewTillsRepo(dp.Db)
	if _, err := tills.InsertTill(ctx, "Replica 1", hashBearer("token-1")); err != nil {
		t.Fatalf("enrol till 1: %v", err)
	}
	if _, err := tills.InsertTill(ctx, "Replica 2", hashBearer("token-2")); err != nil {
		t.Fatalf("enrol till 2: %v", err)
	}

	mux := http.NewServeMux()
	registerSyncAdmin(mux, dp)
	req := httptest.NewRequest(http.MethodGet, "/ui/sync-chip", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, "2 tills") {
		t.Fatalf("expected the plural form for a count of 2, got %q", body)
	}
}

// ut-docs#1551: a pending pairing request must render the chip (with a
// badge) even before ANY till has enrolled — the shop's very first pairing
// attempt is exactly the case a manager most needs to see, and the old
// empty-roster early return (TestSyncChip_PrimaryModeNoTills) would
// otherwise hide it completely, the same gap ut-docs#1133 already closed
// for quarantined entries.
func TestSyncChip_PrimaryModeWithPendingPairingAndNoEnrolledTills(t *testing.T) {
	t.Setenv("UT_AUTH", "off") // ut-docs#3079: the chip links only for sync_management; this test is about the manager's chip (cashier: sync_chip_cashier_test.go).
	dp := newMigratedSyncDeps(t, "primary-pending.db")
	initPagesI18n(t)
	ctx := t.Context()
	if err := dp.Settings.Set(ctx, "till.name", "Front Counter"); err != nil {
		t.Fatalf("set till.name: %v", err)
	}
	pairing := data.NewPairingRepo(dp.Db)
	if _, err := pairing.CreatePendingRequest(ctx, "Kitchen Till", "commitment-1", 10*time.Minute); err != nil {
		t.Fatalf("create pending pairing: %v", err)
	}

	mux := http.NewServeMux()
	registerSyncAdmin(mux, dp)
	req := httptest.NewRequest(http.MethodGet, "/ui/sync-chip", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if body == "" {
		t.Fatalf("expected the chip to render for a pending pairing request even with zero enrolled tills, got empty body")
	}
	if !strings.Contains(body, `sync-chip warn`) {
		t.Fatalf("expected class=warn while a pairing request is pending, got %q", body)
	}
	if !strings.Contains(body, `class="nav-badge"`) {
		t.Fatalf("expected a badge dot on the icon for a pending pairing request, got %q", body)
	}
	if !strings.Contains(body, "1 pairing request<") {
		t.Fatalf("expected the singular pairing-request count rendered, got %q", body)
	}
}

// ut-docs#1133: a quarantined LAN-sync journal entry is otherwise invisible
// to both the replica's own sync chip (which correctly shows fully-synced)
// and the primary's sale counts — the primary-side nav chip is the one
// standing, always-rendered surface this fix adds a signal to. A healthy,
// just-seen till still renders "ok" even with a quarantine present: the
// warn class must come from the quarantine count, not merely coexist with
// the pre-existing staleness check.
func TestSyncChip_PrimaryModeWarnsAndLinksToQuarantineWhenEntriesExist(t *testing.T) {
	t.Setenv("UT_AUTH", "off") // ut-docs#3079: the chip links only for sync_management; this test is about the manager's chip (cashier: sync_chip_cashier_test.go).
	dp := newMigratedSyncDeps(t, "primary-quarantine.db")
	initPagesI18n(t)
	ctx := t.Context()
	if err := dp.Settings.Set(ctx, "till.name", "Front Counter"); err != nil {
		t.Fatalf("set till.name: %v", err)
	}
	tills := data.NewTillsRepo(dp.Db)
	tillID, err := tills.InsertTill(ctx, "Replica 1", hashBearer("token-abc"))
	if err != nil {
		t.Fatalf("enrol till: %v", err)
	}
	// Freshen last_seen_at so staleness alone would render "ok" -- isolating
	// the assertion below to the quarantine-driven warn path.
	if _, ok, err := tills.TillByBearerHashAt(ctx, hashBearer("token-abc"), time.Now()); err != nil || !ok {
		t.Fatalf("authenticate till: ok=%v err=%v", ok, err)
	}
	if err := data.NewPOSRepo(dp.Db).InsertJournalQuarantine(ctx, data.JournalQuarantineEntry{
		TillID: tillID, SaleID: "sale-q1", ReceiptNo: "T2-Q001",
		Reason: "unknown voucher on redemption replay", PayloadJSON: `{}`,
		QuarantinedAt: "2026-08-26T10:00:00Z",
	}); err != nil {
		t.Fatalf("seed quarantine entry: %v", err)
	}

	mux := http.NewServeMux()
	registerSyncAdmin(mux, dp)
	req := httptest.NewRequest(http.MethodGet, "/ui/sync-chip", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, `sync-chip warn`) {
		t.Fatalf("expected a nonzero quarantine count to force class=warn even with a fresh till, got %q", body)
	}
	if !strings.Contains(body, `<a href="/sync-quarantine"`) {
		t.Fatalf("expected the chip to link to /sync-quarantine when quarantined entries exist, got %q", body)
	}
	if !strings.Contains(body, `class="nav-badge"`) {
		t.Fatalf("expected a badge dot on the icon when quarantined entries exist, got %q", body)
	}
}

// StartSyncPull must register its goroutine on the caller's wg (ut-docs#153),
// same join shape as cloudsync.Start, so app.Run's shutdown drain can prove
// it exited before database.Close() runs. This is a pure lifecycle test —
// cancel happens well before the 30s ticker fires, so refresh/syncPullTick
// are never exercised here (that's syncPullTick's own tests' job).
func TestStartSyncPull_JoinsWaitGroupAndExitsOnCtxCancel(t *testing.T) {
	dp := newMigratedSyncDeps(t, "replica-join.db")
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	StartSyncPull(ctx, dp, func(context.Context) {}, &wg)

	// wg.Wait() on a zero counter returns immediately, so without this
	// pre-cancel check the test would pass even if StartSyncPull never
	// called wg.Add at all. Confirm the counter is genuinely non-zero
	// before cancelling.
	registered := make(chan struct{})
	go func() { wg.Wait(); close(registered) }()
	select {
	case <-registered:
		t.Fatal("wg.Wait() returned before ctx was even cancelled — StartSyncPull never called wg.Add, so this test cannot prove the join")
	case <-time.After(100 * time.Millisecond):
	}

	cancel()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("StartSyncPull's goroutine did not call wg.Done() within 2s of ctx cancel — not joined to the shutdown drain")
	}
}

// StartHeldOrderClaimReaffirm (ut-docs#1724) must register its goroutine on
// the caller's wg too — same runSyncLoop primitive as StartSyncPull, so this
// mirrors that test exactly rather than trusting the shared implementation
// by inference.
func TestStartHeldOrderClaimReaffirm_JoinsWaitGroupAndExitsOnCtxCancel(t *testing.T) {
	dp := newMigratedSyncDeps(t, "replica-reaffirm-join.db")
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	StartHeldOrderClaimReaffirm(ctx, dp, &wg)

	registered := make(chan struct{})
	go func() { wg.Wait(); close(registered) }()
	select {
	case <-registered:
		t.Fatal("wg.Wait() returned before ctx was even cancelled — StartHeldOrderClaimReaffirm never called wg.Add, so this test cannot prove the join")
	case <-time.After(100 * time.Millisecond):
	}

	cancel()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("StartHeldOrderClaimReaffirm's goroutine did not call wg.Done() within 2s of ctx cancel — not joined to the shutdown drain")
	}
}

// --- syncPullTick ---

func TestSyncPullTick_NoPrimaryConfigured_NoOp(t *testing.T) {
	dp := newMigratedSyncDeps(t, "replica.db")
	ctx := t.Context()
	// A client pointed at nothing reachable -- if syncPullTick ever tried to
	// dial out despite missing sync.primary_url/sync.bearer, this transport
	// would surface it as a hang/timeout rather than silently "working".
	client := &http.Client{Timeout: 1 * time.Second, Transport: failingTransport{}}
	refreshed := false
	syncPullTick(ctx, dp, client, func(context.Context) { refreshed = true })
	if refreshed {
		t.Fatalf("expected no refresh when no primary is configured")
	}
	if v, _, _ := dp.Settings.Get(ctx, "sync.last_contact_at"); v != "" {
		t.Fatalf("expected sync.last_contact_at untouched, got %q", v)
	}
}

// failingTransport errors on any request -- used to prove a code path never
// attempts an HTTP call at all.
type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errFailingTransport
}

var errFailingTransport = errors.New("failingTransport: no request should have been made")

// --- syncPullTick against a real primary server ---

type pullTestPrimary struct {
	dp      *common.Deps
	server  *httptest.Server
	visited []string
	tillID  string // the enrolled replica's roster id
	// onStock, when set, runs when /api/sync/stock is requested, before it
	// is served (a promote landing while the stock answer is in flight,
	// ut-docs#5903).
	onStock func()
	// onAdmin, when set, runs when /api/sync/admin is requested, before it
	// is served (simulates a promote landing mid-pull, ut-docs#5896).
	onAdmin func()
	// notices, when set, answers GET /api/sync/notices instead of the real
	// handler (a hostile or oversized main, ut-docs#7579); noticeQueries
	// records every notices request's raw query.
	notices       http.HandlerFunc
	noticeQueries []string
}

func newPullTestPrimary(t *testing.T) *pullTestPrimary {
	t.Helper()
	dp := newMigratedSyncDeps(t, "primary.db")
	ctx := t.Context()
	tillID, err := data.NewTillsRepo(dp.Db).InsertTill(ctx, "Replica 1", hashBearer("token-abc"))
	if err != nil {
		t.Fatalf("enrol till: %v", err)
	}
	p := &pullTestPrimary{dp: dp, tillID: tillID}
	mux := http.NewServeMux()
	registerSyncAdmin(mux, dp)
	wrapped := http.NewServeMux()
	wrapped.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p.visited = append(p.visited, r.URL.Path)
		if p.onAdmin != nil && r.URL.Path == "/api/sync/admin" {
			p.onAdmin()
		}
		if p.onStock != nil && r.URL.Path == "/api/sync/stock" {
			p.onStock()
		}
		if r.URL.Path == "/api/sync/notices" {
			p.noticeQueries = append(p.noticeQueries, r.URL.RawQuery)
			if p.notices != nil {
				p.notices(w, r)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
	p.server = httptest.NewServer(wrapped)
	t.Cleanup(p.server.Close)
	return p
}

func (p *pullTestPrimary) hitPath(path string) bool {
	for _, v := range p.visited {
		if v == path {
			return true
		}
	}
	return false
}

// promoteKeepingRole promotes d (ClearReplicaIdentity) and then puts back
// the role the main till reports for it, so the tick's role write is a no-op
// and the first guarded write reached is the one a test targets. A real
// promote wipes sync.till_role, which would otherwise trip the role guard
// first (ut-docs#5903; the role refusal has its own test).
func promoteKeepingRole(t *testing.T, d *common.Deps, role string) {
	t.Helper()
	ctx := t.Context()
	if err := data.NewSettingsRepo(d.Db).ClearReplicaIdentity(ctx); err != nil {
		t.Errorf("promote: %v", err)
	}
	if err := d.Settings.Set(ctx, "sync.till_role", role); err != nil {
		t.Errorf("restore role: %v", err)
	}
}

func (p *pullTestPrimary) hitStock() bool { return p.hitPath("/api/sync/stock") }

func newPullTestReplica(t *testing.T, primaryURL string) *common.Deps {
	t.Helper()
	dp := newMigratedSyncDeps(t, "replica.db")
	ctx := t.Context()
	if err := dp.Settings.Set(ctx, "sync.primary_url", primaryURL); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, "sync.bearer", "token-abc"); err != nil {
		t.Fatal(err)
	}
	return dp
}

func TestSyncPullTick_ChangedBundleAppliesAndUpdatesCursorState(t *testing.T) {
	primary := newPullTestPrimary(t)
	ctx := t.Context()
	if _, err := data.NewCatalogRepo(primary.dp.Db).CreateItem(ctx, catalogtypes.ItemInput{
		Name: "Pulled Widget", BasePrice: 750, IsActive: true,
	}); err != nil {
		t.Fatalf("seed primary item: %v", err)
	}

	replica := newPullTestReplica(t, primary.server.URL)
	client := &http.Client{Timeout: 5 * time.Second}
	refreshCalls := 0

	syncPullTick(ctx, replica, client, func(context.Context) { refreshCalls++ })

	if refreshCalls != 1 {
		t.Fatalf("expected refresh called exactly once after applying a changed bundle, got %d", refreshCalls)
	}
	var count int
	if err := replica.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM items WHERE name = 'Pulled Widget'`).Scan(&count); err != nil {
		t.Fatalf("query replica items: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected the primary's item applied to the replica, got count=%d", count)
	}

	pullVersion, _, _ := replica.Settings.Get(ctx, "sync.pull_version")
	if pullVersion == "" {
		t.Fatalf("expected sync.pull_version set after a changed-bundle pull")
	}
	if v, _, _ := replica.Settings.Get(ctx, "sync.last_pull_at"); v == "" {
		t.Fatalf("expected sync.last_pull_at set")
	}
	if v, _, _ := replica.Settings.Get(ctx, "sync.last_contact_at"); v == "" {
		t.Fatalf("expected sync.last_contact_at set")
	}
	var auditCount int
	if err := replica.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = 'admin_pulled'`).Scan(&auditCount); err != nil {
		t.Fatalf("query audit log: %v", err)
	}
	if auditCount != 1 {
		t.Fatalf("expected one admin_pulled audit row, got %d", auditCount)
	}

	// A second tick with nothing changed on the primary: Unchanged=true, so
	// no re-apply and no second refresh -- only last_contact_at moves.
	syncPullTick(ctx, replica, client, func(context.Context) { refreshCalls++ })
	if refreshCalls != 1 {
		t.Fatalf("expected refresh NOT called again on an unchanged poll, got %d total calls", refreshCalls)
	}
	if v, _, _ := replica.Settings.Get(ctx, "sync.pull_version"); v != pullVersion {
		t.Fatalf("expected sync.pull_version unchanged on an unchanged poll, got %q want %q", v, pullVersion)
	}
}

// TestSyncPullTick_ApplyFailureDoesNotSetLastContactAt confirms ut-docs#807's
// fix: sync.last_contact_at (the sync chip's only freshness signal, see
// GET /ui/sync-chip above) must not be set on a tick whose ApplyAdmin call
// fails, or the chip lies "healthy" while sync.pull_version never advances.
// The failing bundle here (two items sharing a SKU) is deliberately
// unrelated to the plugin_settings dedupe fix (also ut-docs#807, tested in
// internal/data) so this test exercises the ordering fix in isolation, not
// a scenario the dedupe itself would already have prevented.
func TestSyncPullTick_ApplyFailureDoesNotSetLastContactAt(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sync/admin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": adminBundleResponse{
				Version:   "bad-bundle-v1",
				Unchanged: false,
				Bundle: data.AdminBundle{Tables: map[string][]map[string]any{
					"items": {
						{"id": "item-a", "sku": "DUP-SKU", "name": "A", "base_price": 100},
						{"id": "item-b", "sku": "DUP-SKU", "name": "B", "base_price": 200},
					},
				}},
			},
			"error": nil,
		})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	replica := newPullTestReplica(t, server.URL)
	ctx := t.Context()
	client := &http.Client{Timeout: 5 * time.Second}
	refreshed := false

	syncPullTick(ctx, replica, client, func(context.Context) { refreshed = true })

	if refreshed {
		t.Fatal("expected no refresh when ApplyAdmin fails")
	}
	if v, _, _ := replica.Settings.Get(ctx, "sync.last_contact_at"); v != "" {
		t.Fatalf("expected sync.last_contact_at untouched after a failed apply, got %q", v)
	}
	if v, _, _ := replica.Settings.Get(ctx, "sync.pull_version"); v != "" {
		t.Fatalf("expected sync.pull_version untouched after a failed apply, got %q", v)
	}
	var n int
	if err := replica.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM items`).Scan(&n); err != nil {
		t.Fatalf("query replica items: %v", err)
	}
	if n != 0 {
		t.Fatalf("expected the failed apply to leave no items behind (rolled back), got %d", n)
	}
}

func TestSyncPullTick_StockCorrections_SkippedWhilePushQueuePending(t *testing.T) {
	primary := newPullTestPrimary(t)
	ctx := t.Context()
	replica := newPullTestReplica(t, primary.server.URL)
	// A local (till_id='') completed sale past the (empty) push cursor means
	// this till's own journal isn't fully pushed yet -- the stock pull must
	// wait so it doesn't briefly re-add stock the primary hasn't counted.
	if _, err := replica.Db.ExecContext(ctx, `
INSERT INTO sales(id, receipt_no, status, sale_type, till_id, currency, subtotal, discount_total, tax_total, total, created_at, completed_at)
VALUES('local-sale-1', 'R-LOCAL-1', 'completed', 'sale', '', 'GBP', 100, 0, 20, 120, '2026-01-01T10:00:00Z', '2026-01-01T10:00:00Z')`); err != nil {
		t.Fatalf("seed local sale: %v", err)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	syncPullTick(ctx, replica, client, func(context.Context) {})

	if primary.hitStock() {
		t.Fatalf("expected /api/sync/stock NOT to be polled while a local sale is still queued to push")
	}
}

func TestSyncPullTick_StockCorrectionsRunWhenQueueEmpty(t *testing.T) {
	primary := newPullTestPrimary(t)
	ctx := t.Context()
	replica := newPullTestReplica(t, primary.server.URL)
	// No local sales queued -> the push queue is empty -> the stock poll runs.

	client := &http.Client{Timeout: 5 * time.Second}
	syncPullTick(ctx, replica, client, func(context.Context) {})

	if !primary.hitStock() {
		t.Fatalf("expected /api/sync/stock to be polled once the push queue is empty")
	}
	if v, _, _ := replica.Settings.Get(ctx, "sync.stock_version"); v == "" {
		t.Fatalf("expected sync.stock_version set after a stock poll")
	}
}

// ut-docs#5896: a promote (ClearReplicaIdentity) that commits after the pull
// tick read sync.primary_url, but before it applies the bundle, must win. The
// bundle carries the old main's shop-wide lan_discovery.till_id and till.name;
// applying it would write them back onto the new main till.
func TestSyncPullTick_PromotedMidPullIsSkipped_5896(t *testing.T) {
	primary := newPullTestPrimary(t)
	ctx := t.Context()
	if _, err := data.NewCatalogRepo(primary.dp.Db).CreateItem(ctx, catalogtypes.ItemInput{
		Name: "Pulled Widget", BasePrice: 750, IsActive: true,
	}); err != nil {
		t.Fatalf("seed primary item: %v", err)
	}
	if err := primary.dp.Settings.Set(ctx, "lan_discovery.till_id", "OLD-MAIN-ID"); err != nil {
		t.Fatal(err)
	}
	if err := primary.dp.Settings.Set(ctx, "till.name", "Old Main"); err != nil {
		t.Fatal(err)
	}

	replica := newPullTestReplica(t, primary.server.URL)
	for k, v := range map[string]string{
		"sync.till_name":        "Till 2",
		"sync.till_id":          "t2",
		"lan_discovery.till_id": "OLD-MAIN-ID",
	} {
		if err := replica.Settings.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	// Promote while the pull is in flight: the tick has already read
	// primary_url/bearer, and the answer still carries the old main's bundle.
	// The role write is made a no-op so the admin apply's in-tx check is the
	// first guarded write reached (the role refusal has its own test below).
	primary.onAdmin = func() { promoteKeepingRole(t, replica, data.TillRoleAdditional) }

	client := &http.Client{Timeout: 5 * time.Second}
	refreshCalls := 0
	logs := &syncBuffer{}
	restoreLog := logging.CaptureForTest(logs)
	syncPullTick(ctx, replica, client, func(context.Context) { refreshCalls++ })
	restoreLog()

	// The not-replica branch must be the one that returned: its INFO line is
	// logged and the generic apply-error branch ("apply failed", ERROR) is not.
	// Without this, stubbing the branch out still passes via the generic return.
	if out := logs.String(); !strings.Contains(out, "[INFO] sync pull: skipped, this till was promoted to main till during the pull") {
		t.Fatalf("missing not-replica skip INFO line; log:\n%s", out)
	} else if strings.Contains(out, "sync pull: apply failed") {
		t.Fatalf("promote race logged as an apply failure; log:\n%s", out)
	}
	if refreshCalls != 0 {
		t.Fatalf("refresh called %d times, want 0", refreshCalls)
	}
	id, _, _ := replica.Settings.Get(ctx, "lan_discovery.till_id")
	if id == "OLD-MAIN-ID" || strings.TrimSpace(id) == "" {
		t.Fatalf("lan_discovery.till_id = %q, want a freshly minted id (old main's id written back?)", id)
	}
	if v, _, _ := replica.Settings.Get(ctx, "till.name"); v != "Till 2" {
		t.Fatalf("till.name = %q, want Till 2", v)
	}
	for _, k := range []string{"sync.pull_version", "sync.last_pull_at", "sync.last_pull_ok_at", "sync.last_contact_at"} {
		if v, _, _ := replica.Settings.Get(ctx, k); v != "" {
			t.Fatalf("%s re-created after promote: %q", k, v)
		}
	}
	var n int
	if err := replica.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = 'admin_pulled'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("admin_pulled audit rows = %d, want 0", n)
	}
	if err := replica.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM items WHERE name = 'Pulled Widget'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("pulled item present after promote: %d", n)
	}
	if primary.hitStock() {
		t.Fatal("stock pulled from the old main after promote")
	}
}

// ut-docs#5903: an UNCHANGED answer skips the guarded admin apply, so the
// bookkeeping after it (contact stamps, plugin pull, stock pull) must carry
// its own replica check.
func TestSyncPullTick_PromotedMidPullUnchanged_5903(t *testing.T) {
	primary := newPullTestPrimary(t)
	ctx := t.Context()
	replica := newPullTestReplica(t, primary.server.URL)
	client := &http.Client{Timeout: 5 * time.Second}
	syncPullTick(ctx, replica, client, func(context.Context) {}) // tick 1: catches up
	if v, _, _ := replica.Settings.Get(ctx, "sync.last_pull_ok_at"); v == "" {
		t.Fatal("precondition: tick 1 should have recorded last_pull_ok_at")
	}

	// Tick 2 answers Unchanged; promote lands while it is in flight. The role
	// stays set so the first guarded write reached is recordMainContactIfReplica's.
	primary.visited = nil
	primary.onAdmin = func() { promoteKeepingRole(t, replica, data.TillRoleAdditional) }
	logs := &syncBuffer{}
	restoreLog := logging.CaptureForTest(logs)
	syncPullTick(ctx, replica, client, func(context.Context) {})
	restoreLog()

	if out := logs.String(); !strings.Contains(out, "[INFO] sync pull: skipped, this till was promoted to main till during the pull") {
		t.Fatalf("missing not-replica skip INFO line; log:\n%s", out)
	} else if strings.Contains(out, "[ERROR]") {
		t.Fatalf("promote race logged an error; log:\n%s", out)
	}
	for _, k := range []string{"sync.last_contact_at", "sync.last_pull_ok_at", "sync.plugins_version", "sync.plugins_bundle", "sync.stock_version"} {
		if v, _, _ := replica.Settings.Get(ctx, k); v != "" {
			t.Fatalf("%s re-created after promote: %q", k, v)
		}
	}
	if primary.hitPath("/api/sync/plugins") || primary.hitStock() {
		t.Fatalf("plugins/stock pulled from the old main after promote; visited %v", primary.visited)
	}
}

// ut-docs#5903: the role the old main reports must not be remembered by a
// till promoted while the answer was in flight.
func TestSyncPullTick_PromotedMidPullRoleRefused_5903(t *testing.T) {
	primary := newPullTestPrimary(t)
	ctx := t.Context()
	if _, _, err := data.NewTillsRepo(primary.dp.Db).SetRole(ctx, primary.tillID, data.TillRoleSatellite); err != nil {
		t.Fatalf("set role on primary: %v", err)
	}
	replica := newPullTestReplica(t, primary.server.URL)
	primary.onAdmin = func() {
		if err := data.NewSettingsRepo(replica.Db).ClearReplicaIdentity(ctx); err != nil {
			t.Errorf("promote: %v", err)
		}
	}
	logs := &syncBuffer{}
	restoreLog := logging.CaptureForTest(logs)
	syncPullTick(ctx, replica, &http.Client{Timeout: 5 * time.Second}, func(context.Context) {})
	restoreLog()

	if out := logs.String(); !strings.Contains(out, "[INFO] sync pull: skipped, this till was promoted to main till during the pull") {
		t.Fatalf("missing not-replica skip INFO line; log:\n%s", out)
	}
	if v, _, _ := replica.Settings.Get(ctx, "sync.till_role"); v != "" {
		t.Fatalf("sync.till_role re-created after promote: %q", v)
	}
}

// ut-docs#5903: a promote that lands while /api/sync/stock is in flight must
// leave the promoted till's inventory alone.
func TestSyncPullTick_PromotedDuringStockPull_5903(t *testing.T) {
	primary := newPullTestPrimary(t)
	ctx := t.Context()
	itemID, err := data.NewCatalogRepo(primary.dp.Db).CreateItem(ctx, catalogtypes.ItemInput{
		Name: "Stocked Widget", BasePrice: 750, IsActive: true,
	})
	if err != nil {
		t.Fatalf("seed primary item: %v", err)
	}
	pPOS := data.NewPOSRepo(primary.dp.Db)
	pLoc, err := pPOS.EnsureStockLocation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	move := func(repo *data.POSRepo, loc string, qty float64) {
		t.Helper()
		if _, err := repo.RecordStockMovement(ctx, nil, data.StockMovementInput{
			ItemID: itemID, LocationID: loc, Type: "receive", Quantity: qty,
		}); err != nil {
			t.Fatalf("movement: %v", err)
		}
	}
	move(pPOS, pLoc, 5)

	replica := newPullTestReplica(t, primary.server.URL)
	client := &http.Client{Timeout: 5 * time.Second}
	syncPullTick(ctx, replica, client, func(context.Context) {}) // tick 1: item + stock sync
	rPOS := data.NewPOSRepo(replica.Db)
	rLoc, err := rPOS.EnsureStockLocation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Drift the replica, make the primary's stock answer change again.
	move(rPOS, rLoc, -3)
	move(pPOS, pLoc, 1)
	if err := data.NewSettingsRepo(replica.Db).Delete(ctx, "sync.stock_version"); err != nil {
		t.Fatal(err)
	}
	invQty := func() float64 {
		var q float64
		if err := replica.Db.QueryRowContext(ctx, `SELECT COALESCE(SUM(quantity),0) FROM inventory WHERE item_id = ?`, itemID).Scan(&q); err != nil {
			t.Fatal(err)
		}
		return q
	}
	adjusts := func() int {
		var n int
		if err := replica.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM stock_movements WHERE type = 'adjust'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	qtyBefore, adjBefore := invQty(), adjusts()

	primary.onStock = func() {
		if err := data.NewSettingsRepo(replica.Db).ClearReplicaIdentity(ctx); err != nil {
			t.Errorf("promote: %v", err)
		}
	}
	logs := &syncBuffer{}
	restoreLog := logging.CaptureForTest(logs)
	syncPullTick(ctx, replica, client, func(context.Context) {})
	restoreLog()

	if !primary.hitStock() {
		t.Fatal("precondition: stock was never requested")
	}
	if out := logs.String(); !strings.Contains(out, "[INFO] sync pull: skipped, this till was promoted to main till during the pull") {
		t.Fatalf("missing not-replica skip INFO line; log:\n%s", out)
	}
	if got := invQty(); got != qtyBefore {
		t.Fatalf("inventory %v -> %v after promote, want unchanged", qtyBefore, got)
	}
	if got := adjusts(); got != adjBefore {
		t.Fatalf("sync adjust movements %d -> %d after promote", adjBefore, got)
	}
	if v, _, _ := replica.Settings.Get(ctx, "sync.stock_version"); v != "" {
		t.Fatalf("sync.stock_version re-created after promote: %q", v)
	}
}
