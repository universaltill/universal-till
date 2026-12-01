package pages

// Table floor plan page (universaltill/ut-docs#814, ADR-0054): manager
// gating, table CRUD + drag position saves via the form endpoints, and a
// real render of web/ui/pages/tables.html plus the live-state SVG partial.
//
// Until ut-docs#820 wires table assignment onto held sales, every table
// renders free — the partial's "occupied" branch is proven by seeding a
// held_sales row with table_id set directly.

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
)

func newTablesTestMux(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	dbase := openPagesTestDB(t)
	t.Cleanup(func() { dbase.Close() })
	d := &common.Deps{Db: dbase, Settings: settings.NewStore(dbase), Menu: []common.MenuItem{{Href: "/", Label: "Home"}}, AuthSvc: auth.NewService(dbase)}
	mux := http.NewServeMux()
	registerTables(mux, d)
	return mux, d
}

// ut-docs#902: GET /tables must be reachable under UT_AUTH=off with no
// session — same fix and rationale as
// country_settings_page_test.go's TestCountrySettingsPage_ReachableUnderAuthOff
// (ut-docs#901's precedent).
func TestTablesPage_ReachableUnderAuthOff(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newTablesTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/tables", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tables under UT_AUTH=off = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// Mutating handlers, not just the GET page, must also pick up canPerform's
// UT_AUTH=off bypass — independent review finding on ut-docs#901, applied
// here too.
func TestTablesPageCreate_ReachableUnderAuthOff(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newTablesTestMux(t)

	rec := postForm(mux, "/api/tables", url.Values{"label": {"Auth-Off Table"}, "shape": {"rect"}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/tables" {
		t.Fatalf("create under UT_AUTH=off: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestTablesPagePermissions(t *testing.T) {
	mux, _ := newTablesTestMux(t)
	cashier := auth.User{ID: "c1", Role: "cashier", DisplayName: "Cash"}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/tables", nil), cashier)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cashier GET /tables = %d, want 403", rec.Code)
	}
	// ut-docs#1455 review finding: the reported incident's own page still
	// answered its 403 with a bare, rail-less common.LocalizedError body —
	// one call away from the fix this file otherwise carries. GET /tables
	// specifically (not the API/fragment routes, which correctly keep a
	// short body) must render the full layout here too.
	if body := rec.Body.String(); !strings.Contains(body, `class="nav"`) {
		t.Fatalf("cashier's 403 on GET /tables has no nav rail — a kiosk hitting this has no way back:\n%s", body)
	}
	if rec := postForm(mux, "/api/tables", url.Values{"label": {"T1"}}, &cashier); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier create = %d, want 403", rec.Code)
	}
	if rec := postForm(mux, "/api/tables/x/position", url.Values{"pos_x": {"1"}, "pos_y": {"1"}}, &cashier); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier position = %d, want 403", rec.Code)
	}
}

// ut-docs#1585: tables sync shop-wide as an admin table (adminTables,
// ut-docs#1546) via a one-way primary-wins pull — a write accepted on a
// satellite would silently vanish (a new table deleted, an edit reverted)
// on the very next admin pull, with nothing explaining why. All four
// mutating actions (create/update/position/active) must refuse on a
// replica with a clear, localized signal, same pattern as
// registers_page.go's requirePrimary (ut-docs#1590).
func TestTablesPage_MutationsRefusedOnReplica(t *testing.T) {
	mux, d := newTablesTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}

	// A table that existed before this till became a replica (synced down
	// from the primary) — used below to check update/position/deactivate,
	// since create itself is refused and can't produce one.
	const tableID = "table-existing"
	if _, err := d.Db.Exec(`INSERT INTO tables (id, label, shape, seat_count, enabled, pos_x, pos_y, created_at, updated_at) VALUES (?, 'Existing', 'rect', 4, 1, 500, 500, datetime('now'), datetime('now'))`, tableID); err != nil {
		t.Fatalf("seed table: %v", err)
	}

	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatalf("set primary_url: %v", err)
	}

	rec := postForm(mux, "/api/tables", url.Values{"label": {"Satellite Table"}, "shape": {"rect"}}, &manager)
	if rec.Header().Get("Location") != "/tables?err=tables.error.replica_use_primary" {
		t.Fatalf("create on replica: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	var count int
	if err := d.Db.QueryRow(`SELECT count(*) FROM tables WHERE label = 'Satellite Table'`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("table must not be created on a replica, found %d rows", count)
	}

	rec = postForm(mux, "/api/tables/"+tableID, url.Values{"label": {"Renamed"}, "shape": {"rect"}}, &manager)
	if rec.Header().Get("Location") != "/tables?err=tables.error.replica_use_primary" {
		t.Fatalf("update on replica: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	var label string
	if err := d.Db.QueryRow(`SELECT label FROM tables WHERE id = ?`, tableID).Scan(&label); err != nil || label != "Existing" {
		t.Fatalf("label must not change on a replica: label=%q err=%v", label, err)
	}

	rec = postForm(mux, "/api/tables/"+tableID+"/position", url.Values{"pos_x": {"1"}, "pos_y": {"1"}}, &manager)
	if rec.Code != http.StatusConflict {
		t.Fatalf("position on replica: code=%d, want 409", rec.Code)
	}
	var px, py int
	if err := d.Db.QueryRow(`SELECT pos_x, pos_y FROM tables WHERE id = ?`, tableID).Scan(&px, &py); err != nil || px != 500 || py != 500 {
		t.Fatalf("position must not change on a replica: %d,%d err=%v", px, py, err)
	}

	rec = postForm(mux, "/api/tables/"+tableID+"/active", url.Values{"active": {"0"}}, &manager)
	if rec.Header().Get("Location") != "/tables?err=tables.error.replica_use_primary" {
		t.Fatalf("deactivate on replica: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	var enabled int
	if err := d.Db.QueryRow(`SELECT enabled FROM tables WHERE id = ?`, tableID).Scan(&enabled); err != nil || enabled != 1 {
		t.Fatalf("table must not be deactivated on a replica: enabled=%d err=%v", enabled, err)
	}

	// GET /tables itself is unaffected — a replica still reports, it just
	// never decides (ADR-0036's framing for the same primary/replica split).
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/tables", nil), manager)
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, req)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /tables on replica: code=%d", getRec.Code)
	}
}

func TestTablesPage_CreateEditPositionDeactivateAndRender(t *testing.T) {
	mux, d := newTablesTestMux(t)
	// A real users row: audit_log.actor_id carries a REFERENCES users(id)
	// foreign key, enforced (PRAGMA foreign_keys=ON) — an ad-hoc
	// auth.User{ID: "m1"} with no matching row makes every InsertAudit
	// below fail its FK check, and the audit(...) closure discards that
	// error, so create/update/move/activate/deactivate were never actually
	// proving an audit row lands (ut-docs#1715). Same fixture convention as
	// TestTablesPage_Release.
	mgrID, err := data.NewAuthRepo(d.Db).CreateUser(t.Context(), "table-manager-cru", "Manager", "manager")
	if err != nil {
		t.Fatalf("create manager: %v", err)
	}
	manager := auth.User{ID: mgrID, Role: "manager", DisplayName: "Manager"}

	// Empty floor plan: the page still renders, with the empty-state prompt
	// (soft gate — zero tables configured is a valid state, ADR-0054).
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/tables", nil), manager)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty page render: code=%d", rec.Code)
	}

	// Whitespace-only name rejected.
	rec = postForm(mux, "/api/tables", url.Values{"label": {"   "}, "shape": {"rect"}}, &manager)
	if rec.Header().Get("Location") != "/tables?err=tables.error.required" {
		t.Fatalf("whitespace-only name: loc=%q", rec.Header().Get("Location"))
	}
	// Invalid shape rejected.
	rec = postForm(mux, "/api/tables", url.Values{"label": {"T1"}, "shape": {"hex"}}, &manager)
	if rec.Header().Get("Location") != "/tables?err=tables.error.shape" {
		t.Fatalf("invalid shape: loc=%q", rec.Header().Get("Location"))
	}

	// Create.
	rec = postForm(mux, "/api/tables", url.Values{
		"label": {"T1"}, "area_zone": {"Terrace"}, "seat_count": {"4"}, "shape": {"rect"},
	}, &manager)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/tables" {
		t.Fatalf("create: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	var id string
	if err := d.Db.QueryRow(`SELECT id FROM tables WHERE label = 'T1'`).Scan(&id); err != nil {
		t.Fatalf("lookup: %v", err)
	}
	var createAction string
	if err := d.Db.QueryRow(`SELECT action FROM audit_log WHERE action = 'table_create' AND entity_id = ?`, id).Scan(&createAction); err != nil {
		t.Fatalf("create must write an audit_log row: %v", err)
	}

	// The page renders the table on the plan.
	req = auth.WithUser(httptest.NewRequest(http.MethodGet, "/tables", nil), manager)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "T1") {
		t.Fatalf("page render: code=%d body missing table", rec.Code)
	}
	// ut-docs#815: an enabled table's row offers the self-order QR button.
	if !strings.Contains(body, `hx-get="/api/tables/`+id+`/qr"`) {
		t.Fatalf("page render: missing the self-order QR button for table %s: %s", id, body)
	}

	// Edit name/zone/seats/shape.
	rec = postForm(mux, "/api/tables/"+id, url.Values{
		"label": {"Table 1"}, "area_zone": {"Main"}, "seat_count": {"6"}, "shape": {"round"},
	}, &manager)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("update: code=%d", rec.Code)
	}
	var label, zone, shape string
	var seats int
	if err := d.Db.QueryRow(`SELECT label, area_zone, seat_count, shape FROM tables WHERE id = ?`, id).
		Scan(&label, &zone, &seats, &shape); err != nil || label != "Table 1" || zone != "Main" || seats != 6 || shape != "round" {
		t.Fatalf("update did not take effect: %q %q %d %q err=%v", label, zone, seats, shape, err)
	}

	// Drag-end position save (the JS posts here): 204, no redirect.
	rec = postForm(mux, "/api/tables/"+id+"/position", url.Values{"pos_x": {"640"}, "pos_y": {"480"}}, &manager)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("position save: code=%d", rec.Code)
	}
	var px, py int
	if err := d.Db.QueryRow(`SELECT pos_x, pos_y FROM tables WHERE id = ?`, id).Scan(&px, &py); err != nil || px != 640 || py != 480 {
		t.Fatalf("position not persisted: %d,%d err=%v", px, py, err)
	}
	// Garbage coordinates → 400, position unchanged.
	rec = postForm(mux, "/api/tables/"+id+"/position", url.Values{"pos_x": {"abc"}, "pos_y": {"1"}}, &manager)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad position: code=%d", rec.Code)
	}
	// Unknown id → 404.
	rec = postForm(mux, "/api/tables/nope/position", url.Values{"pos_x": {"1"}, "pos_y": {"1"}}, &manager)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("position on missing table: code=%d", rec.Code)
	}

	// Unknown id on update → not_found error key.
	rec = postForm(mux, "/api/tables/nope", url.Values{"label": {"X"}, "shape": {"rect"}}, &manager)
	if rec.Header().Get("Location") != "/tables?err=tables.error.not_found" {
		t.Fatalf("not-found update: loc=%q", rec.Header().Get("Location"))
	}

	// Deactivate / reactivate (soft toggle, no delete).
	rec = postForm(mux, "/api/tables/"+id+"/active", url.Values{"active": {"0"}}, &manager)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("deactivate: code=%d", rec.Code)
	}
	var enabled int
	if err := d.Db.QueryRow(`SELECT enabled FROM tables WHERE id = ?`, id).Scan(&enabled); err != nil || enabled != 0 {
		t.Fatalf("not deactivated: enabled=%d err=%v", enabled, err)
	}
	rec = postForm(mux, "/api/tables/"+id+"/active", url.Values{"active": {"1"}}, &manager)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("reactivate: code=%d", rec.Code)
	}
}

// The manual "Free table" action (ut-docs#1393): manager-gated, primary-
// gated (same as every other mutation on this page), clears a stuck live
// claim regardless of which till holds it, is audited, is idempotent, and
// — the safety property the whole design turns on — NEVER discards a real
// held order to make the floor plan look free; it reports that case back
// via an err key instead of silently deleting anything.
func TestTablesPage_Release(t *testing.T) {
	mux, d := newTablesTestMux(t)
	// A real users row: audit_log.actor_id carries a REFERENCES users(id)
	// foreign key, enforced (PRAGMA foreign_keys=ON) — an ad-hoc
	// auth.User{ID: "m1"} with no matching row makes InsertAudit fail its
	// FK check, and the audit(...) closure discards that error, so the
	// gap is otherwise silent. Same fixture convention as
	// backup_api_test.go's TestBackupNow_ElevatesOnValidApproverPIN.
	mgrID, err := data.NewAuthRepo(d.Db).CreateUser(t.Context(), "table-manager", "Manager", "manager")
	if err != nil {
		t.Fatalf("create manager: %v", err)
	}
	manager := auth.User{ID: mgrID, Role: "manager", DisplayName: "Manager"}
	cashier := auth.User{ID: "c1", Role: "cashier", DisplayName: "Cash"}
	repo := data.NewPOSRepo(d.Db)

	id, err := repo.CreateTable(t.Context(), "T1", "", 4, "rect", 100, 100)
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}

	// Cashier is refused.
	if rec := postForm(mux, "/api/tables/"+id+"/release", nil, &cashier); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier release: code=%d, want 403", rec.Code)
	}

	// Unknown id -> not_found, same convention as update/position.
	rec := postForm(mux, "/api/tables/nope/release", nil, &manager)
	if rec.Header().Get("Location") != "/tables?err=tables.error.not_found" {
		t.Fatalf("release on missing table: loc=%q", rec.Header().Get("Location"))
	}

	// A stuck claim from a DIFFERENT till (the crash-orphaned case this
	// action exists for) is force-released and the request succeeds with a
	// plain redirect (no err key) — same shape as activate/deactivate.
	if _, err := d.Db.Exec(
		`INSERT INTO table_claims (table_id, claimed_at, till_id) VALUES (?, datetime('now'), 'some-other-till')`, id); err != nil {
		t.Fatalf("seed foreign claim: %v", err)
	}
	rec = postForm(mux, "/api/tables/"+id+"/release", nil, &manager)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/tables" {
		t.Fatalf("release: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	if ok, err := repo.IsTableFree(t.Context(), id, ""); err != nil || !ok {
		t.Fatalf("table must be free after release, got ok=%v err=%v", ok, err)
	}
	var action string
	if err := d.Db.QueryRow(`SELECT action FROM audit_log WHERE action = 'table_release' AND entity_id = ?`, id).Scan(&action); err != nil {
		t.Fatalf("release must write an audit_log row: %v", err)
	}

	// Idempotent: releasing an already-free table still succeeds.
	rec = postForm(mux, "/api/tables/"+id+"/release", nil, &manager)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/tables" {
		t.Fatalf("second release: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// A genuine held order attached to the table is NEVER discarded: the
	// claim clears, but the response says so and the table stays occupied.
	if claimed, err := repo.ClaimTable(t.Context(), id); err != nil || !claimed {
		t.Fatalf("ClaimTable: claimed=%v err=%v", claimed, err)
	}
	if _, err := d.Db.Exec(
		`INSERT INTO held_sales (id, label, total_minor, line_count, payload, table_id) VALUES ('h1','',0,0,'{}',?)`, id); err != nil {
		t.Fatalf("seed held sale: %v", err)
	}
	rec = postForm(mux, "/api/tables/"+id+"/release", nil, &manager)
	if rec.Header().Get("Location") != "/tables?err=tables.error.held_order_attached" {
		t.Fatalf("release with a held order attached: loc=%q", rec.Header().Get("Location"))
	}
	if ok, err := repo.IsTableFree(t.Context(), id, ""); err != nil || ok {
		t.Fatalf("a real held order must still occupy the table, got ok=%v err=%v", ok, err)
	}
	var heldSaleCount int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM held_sales WHERE id = 'h1'`).Scan(&heldSaleCount); err != nil || heldSaleCount != 1 {
		t.Fatalf("the held sale must not be deleted: count=%d err=%v", heldSaleCount, err)
	}

	// A table occupied ONLY by a genuine held order — no stuck claim at
	// all, arguably the more common press of this button — must NOT say
	// "claim cleared": nothing was cleared (independent review finding,
	// ut-docs#1393). The prior block already released this table's claim,
	// so at this point it holds no claim, only the held sale seeded above.
	rec = postForm(mux, "/api/tables/"+id+"/release", nil, &manager)
	if rec.Header().Get("Location") != "/tables?err=tables.error.held_order_only" {
		t.Fatalf("release with a held order and no claim: loc=%q", rec.Header().Get("Location"))
	}
}

// ut-docs#1714 (follow-up from the #1393 review): the occupied row must show
// which till holds a live claim, and whether it looks online, BEFORE a
// manager presses "Free table" — not just after, via the existing
// released_other_till_recent message. The confirm dialog itself also widens
// for a foreign till's claim.
func TestTablesPage_RenderShowsClaimTillIdentity(t *testing.T) {
	mux, d := newTablesTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	repo := data.NewPOSRepo(d.Db)

	heldOnlyID, err := repo.CreateTable(t.Context(), "T1", "", 4, "rect", 100, 100)
	if err != nil {
		t.Fatalf("CreateTable T1: %v", err)
	}
	if _, err := d.Db.Exec(
		`INSERT INTO held_sales (id, label, total_minor, line_count, payload, table_id) VALUES ('h1','',0,0,'{}',?)`, heldOnlyID); err != nil {
		t.Fatalf("seed held sale: %v", err)
	}

	ownClaimID, err := repo.CreateTable(t.Context(), "T2", "", 4, "rect", 300, 100)
	if err != nil {
		t.Fatalf("CreateTable T2: %v", err)
	}
	if claimed, err := repo.ClaimTable(t.Context(), ownClaimID); err != nil || !claimed {
		t.Fatalf("ClaimTable T2: claimed=%v err=%v", claimed, err)
	}

	onlineID, err := repo.CreateTable(t.Context(), "T3", "", 4, "rect", 500, 100)
	if err != nil {
		t.Fatalf("CreateTable T3: %v", err)
	}
	onlineTillID, err := data.NewTillsRepo(d.Db).InsertTill(t.Context(), "Terrace till", "hash-online")
	if err != nil {
		t.Fatalf("InsertTill online: %v", err)
	}
	if _, err := d.Db.Exec(`UPDATE tills SET last_seen_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339), onlineTillID); err != nil {
		t.Fatalf("seed online last_seen_at: %v", err)
	}
	if _, err := d.Db.Exec(
		`INSERT INTO table_claims (table_id, claimed_at, till_id) VALUES (?, datetime('now'), ?)`, onlineID, onlineTillID); err != nil {
		t.Fatalf("seed online-till claim: %v", err)
	}

	staleID, err := repo.CreateTable(t.Context(), "T4", "", 4, "rect", 700, 100)
	if err != nil {
		t.Fatalf("CreateTable T4: %v", err)
	}
	staleTillID, err := data.NewTillsRepo(d.Db).InsertTill(t.Context(), "Kitchen till", "hash-stale")
	if err != nil {
		t.Fatalf("InsertTill stale: %v", err)
	}
	if _, err := d.Db.Exec(`UPDATE tills SET last_seen_at = ? WHERE id = ?`,
		time.Now().UTC().Add(-10*time.Minute).Format(time.RFC3339), staleTillID); err != nil {
		t.Fatalf("seed stale last_seen_at: %v", err)
	}
	if _, err := d.Db.Exec(
		`INSERT INTO table_claims (table_id, claimed_at, till_id) VALUES (?, datetime('now'), ?)`, staleID, staleTillID); err != nil {
		t.Fatalf("seed stale-till claim: %v", err)
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/tables", nil), manager)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("page render: code=%d", rec.Code)
	}
	body := rec.Body.String()

	// Assertions are scoped to each table's OWN <tr> (independent review,
	// ut-docs#1714), not to the whole page: the failure this feature has to
	// rule out is a claim being attributed to the WRONG table, and a
	// page-wide strings.Contains cannot tell "T3 shows Terrace till" from
	// "some row shows Terrace till". Splitting on <tr> is enough here —
	// the label is the row-open button's record-row-name span (ut-docs#7496).
	rowFor := func(label string) string {
		t.Helper()
		for _, row := range strings.Split(body, `<tr class="table-row"`) {
			if strings.Contains(row, `<span class="record-row-name">`+label+"</span>") {
				return row
			}
		}
		t.Fatalf("no table row for %q: body=%s", label, body)
		return ""
	}

	// A raw key anywhere means T() failed to resolve; every assertion below
	// would then be checking English that isn't actually coming from the
	// locale file.
	for _, key := range []string{"tables.claim.this_till", "tables.confirm.release_foreign_till", "status.online", "status.offline"} {
		if strings.Contains(body, key) {
			t.Fatalf("unresolved locale key %q rendered into the page: body=%s", key, body)
		}
	}

	// T1: held order, no claim at all — no till identity on its row, and the
	// SHORT confirm text, since there is no foreign till to warn about.
	t1 := rowFor("T1")
	for _, unwanted := range []string{"This till", "Terrace till", "Kitchen till", "Online", "Offline"} {
		if strings.Contains(t1, unwanted) {
			t.Fatalf("held-order-only row must carry no claim identity, found %q: row=%s", unwanted, t1)
		}
	}
	if !strings.Contains(t1, "Free this table? This clears any occupancy claim") {
		t.Fatalf("held-order-only row must keep the short confirm text: row=%s", t1)
	}

	// T2: this till's own local claim.
	t2 := rowFor("T2")
	if !strings.Contains(t2, "This till") {
		t.Fatalf("own local claim must render \"This till\": row=%s", t2)
	}
	if !strings.Contains(t2, "Free this table? This clears any occupancy claim") {
		t.Fatalf("own local claim must keep the short confirm text: row=%s", t2)
	}

	// T3: a foreign till seen inside the online bound.
	t3 := rowFor("T3")
	if !strings.Contains(t3, "Terrace till") || !strings.Contains(t3, "Online") {
		t.Fatalf("recently-seen foreign till's claim must render its name and Online: row=%s", t3)
	}
	if strings.Contains(t3, "Offline") || strings.Contains(t3, "Kitchen till") {
		t.Fatalf("T3 must not pick up the OTHER till's identity or state: row=%s", t3)
	}
	if !strings.Contains(t3, "Its claim currently belongs to Terrace till") {
		t.Fatalf("foreign-till row's confirm text must name the till: row=%s", t3)
	}

	// T4: a foreign till last seen outside the online bound.
	t4 := rowFor("T4")
	if !strings.Contains(t4, "Kitchen till") || !strings.Contains(t4, "Offline") {
		t.Fatalf("stale foreign till's claim must render its name and Offline: row=%s", t4)
	}
	if strings.Contains(t4, "Terrace till") {
		t.Fatalf("T4 must not pick up the OTHER till's identity: row=%s", t4)
	}
	if !strings.Contains(t4, "Its claim currently belongs to Kitchen till") {
		t.Fatalf("foreign-till row's confirm text must name the till: row=%s", t4)
	}
}

// A claim whose owning till row is gone (independent review, ut-docs#1714):
// migration 008 deliberately gives table_claims NO foreign key to tills so a
// revoked till's claim stays readable and releasable. That claim then has a
// till_id but no name, and the pre-review build rendered the row as a bare
// " — Offline" and the confirm dialog as "Its claim currently belongs to
//
//	— clearing it may desync…" — broken prose in exactly the case a manager
//
// is most likely to be force-releasing.
func TestTablesPage_RenderNamesClaimOfUnenrolledTill(t *testing.T) {
	mux, d := newTablesTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	repo := data.NewPOSRepo(d.Db)

	id, err := repo.CreateTable(t.Context(), "T7", "", 4, "rect", 100, 100)
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	// No matching tills row — the till was revoked while holding the claim.
	if _, err := d.Db.Exec(
		`INSERT INTO table_claims (table_id, claimed_at, till_id) VALUES (?, datetime('now'), 'till-revoked')`, id); err != nil {
		t.Fatalf("seed claim: %v", err)
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/tables", nil), manager)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("page render: code=%d", rec.Code)
	}
	body := rec.Body.String()

	if !strings.Contains(body, "a till that is no longer enrolled — Offline") {
		t.Fatalf("a revoked till's claim must still name something before the dash: body=%s", body)
	}
	if !strings.Contains(body, "Its claim currently belongs to a till that is no longer enrolled") {
		t.Fatalf("the confirm dialog must not leave the placeholder empty: body=%s", body)
	}
}

// ut-docs#1723: a claim owned by a DIFFERENT till this primary has heard
// from within tillClaimTTL gets a distinct, more cautious redirect than the
// plain "/tables" success — the manager can't see held_sales cross-till, so
// this is the strongest honest signal the primary can give.
func TestTablesPage_ReleaseWarnsOnRecentlySeenOtherTill(t *testing.T) {
	mux, d := newTablesTestMux(t)
	mgrID, err := data.NewAuthRepo(d.Db).CreateUser(t.Context(), "table-manager", "Manager", "manager")
	if err != nil {
		t.Fatalf("create manager: %v", err)
	}
	manager := auth.User{ID: mgrID, Role: "manager", DisplayName: "Manager"}
	repo := data.NewPOSRepo(d.Db)

	id, err := repo.CreateTable(t.Context(), "T1", "", 4, "rect", 100, 100)
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}

	tillID, err := data.NewTillsRepo(d.Db).InsertTill(t.Context(), "Kitchen-2", "hash1")
	if err != nil {
		t.Fatalf("InsertTill: %v", err)
	}
	if _, err := d.Db.Exec(`UPDATE tills SET last_seen_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339), tillID); err != nil {
		t.Fatalf("seed last_seen_at: %v", err)
	}
	if _, err := d.Db.Exec(
		`INSERT INTO table_claims (table_id, claimed_at, till_id) VALUES (?, datetime('now'), ?)`, id, tillID); err != nil {
		t.Fatalf("seed recently-seen-till claim: %v", err)
	}

	rec := postForm(mux, "/api/tables/"+id+"/release", nil, &manager)
	if rec.Header().Get("Location") != "/tables?err=tables.error.released_other_till_recent" {
		t.Fatalf("release of a recently-seen other till's claim: loc=%q", rec.Header().Get("Location"))
	}
	if ok, err := repo.IsTableFree(t.Context(), id, ""); err != nil || !ok {
		t.Fatalf("the claim itself is still dropped, table must read free: ok=%v err=%v", ok, err)
	}
	var otherSeen int
	if err := d.Db.QueryRow(`SELECT json_extract(data_json, '$.other_till_recently_seen') FROM audit_log WHERE action = 'table_release' AND entity_id = ?`, id).Scan(&otherSeen); err != nil {
		t.Fatalf("audit_log lookup: %v", err)
	}
	if otherSeen != 1 {
		t.Fatalf("audit_log other_till_recently_seen=%d, want 1", otherSeen)
	}

	// A genuine held order takes precedence in the message over the
	// recently-seen-till signal when both are true — StillHeld is definite
	// local evidence, OtherTillRecentlySeen is only ever a hint.
	if _, err := d.Db.Exec(
		`INSERT INTO table_claims (table_id, claimed_at, till_id) VALUES (?, datetime('now'), ?)`, id, tillID); err != nil {
		t.Fatalf("re-seed recently-seen-till claim: %v", err)
	}
	if _, err := d.Db.Exec(
		`INSERT INTO held_sales (id, label, total_minor, line_count, payload, table_id) VALUES ('h1','',0,0,'{}',?)`, id); err != nil {
		t.Fatalf("seed held sale: %v", err)
	}
	rec = postForm(mux, "/api/tables/"+id+"/release", nil, &manager)
	if rec.Header().Get("Location") != "/tables?err=tables.error.held_order_attached" {
		t.Fatalf("release with both signals present: loc=%q, want held_order_attached to win", rec.Header().Get("Location"))
	}
}

// ut-docs#1585: release must also refuse on a replica, same as the other
// three mutations.
func TestTablesPage_ReleaseRefusedOnReplica(t *testing.T) {
	mux, d := newTablesTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	const tableID = "table-existing"
	if _, err := d.Db.Exec(`INSERT INTO tables (id, label, shape, seat_count, enabled, pos_x, pos_y, created_at, updated_at) VALUES (?, 'Existing', 'rect', 4, 1, 500, 500, datetime('now'), datetime('now'))`, tableID); err != nil {
		t.Fatalf("seed table: %v", err)
	}
	if _, err := d.Db.Exec(`INSERT INTO table_claims (table_id, claimed_at) VALUES (?, datetime('now'))`, tableID); err != nil {
		t.Fatalf("seed claim: %v", err)
	}
	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatalf("set primary_url: %v", err)
	}
	rec := postForm(mux, "/api/tables/"+tableID+"/release", nil, &manager)
	if rec.Header().Get("Location") != "/tables?err=tables.error.replica_use_primary" {
		t.Fatalf("release on replica: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	var n int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM table_claims WHERE table_id = ?`, tableID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("claim must not be released on a replica: n=%d err=%v", n, err)
	}
}

// Tap-to-place (ut-docs#1025): POST /api/tables optionally carries the
// tapped canvas position as pos_x/pos_y. Present-and-valid → the table is
// created there (repo-clamped to the canvas); absent, empty, or garbage →
// the pre-#1025 behaviour, canvas centre — which is exactly what the
// bottom-of-page add form (which never sends these fields) relies on.
func TestTablesPageCreate_TapToPlacePosition(t *testing.T) {
	mux, d := newTablesTestMux(t)
	// Real users row, same reason as TestTablesPage_Release: every create
	// below exercises the table_create audit write, which otherwise fails
	// its actor_id FK check silently (ut-docs#1715).
	mgrID, err := data.NewAuthRepo(d.Db).CreateUser(t.Context(), "table-manager-tap", "Manager", "manager")
	if err != nil {
		t.Fatalf("create manager: %v", err)
	}
	manager := auth.User{ID: mgrID, Role: "manager", DisplayName: "Manager"}

	posOf := func(label string) (x, y int) {
		t.Helper()
		if err := d.Db.QueryRow(`SELECT pos_x, pos_y FROM tables WHERE label = ?`, label).Scan(&x, &y); err != nil {
			t.Fatalf("lookup %q: %v", label, err)
		}
		return x, y
	}
	create := func(form url.Values) {
		t.Helper()
		rec := postForm(mux, "/api/tables", form, &manager)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/tables" {
			t.Fatalf("create %v: code=%d loc=%q", form, rec.Code, rec.Header().Get("Location"))
		}
	}
	centre := data.TableCanvasSize / 2

	// Tapped position is used verbatim (in-canvas, so unclamped).
	create(url.Values{"label": {"Tapped"}, "shape": {"rect"}, "pos_x": {"200"}, "pos_y": {"300"}})
	if x, y := posOf("Tapped"); x != 200 || y != 300 {
		t.Fatalf("tapped position: got %d,%d want 200,300", x, y)
	}

	// Off-plan values are clamped by the repo (clampToCanvas), never trusted.
	create(url.Values{"label": {"Clamped"}, "shape": {"rect"}, "pos_x": {"-50"}, "pos_y": {"5000"}})
	wantX, wantY := data.TableEdgeInset, data.TableCanvasSize-data.TableEdgeInset
	if x, y := posOf("Clamped"); x != wantX || y != wantY {
		t.Fatalf("clamped position: got %d,%d want %d,%d", x, y, wantX, wantY)
	}

	// No pos fields at all (the existing bottom-of-page form) → canvas centre,
	// byte-for-byte the pre-#1025 behaviour.
	create(url.Values{"label": {"Centre"}, "shape": {"rect"}})
	if x, y := posOf("Centre"); x != centre || y != centre {
		t.Fatalf("no pos fields: got %d,%d want %d,%d", x, y, centre, centre)
	}

	// Unparseable values fall back to centre too — never an error, never 0,0.
	create(url.Values{"label": {"Garbage"}, "shape": {"rect"}, "pos_x": {"abc"}, "pos_y": {""}})
	if x, y := posOf("Garbage"); x != centre || y != centre {
		t.Fatalf("garbage pos fields: got %d,%d want %d,%d", x, y, centre, centre)
	}
}

// The live-state SVG partial: today (pre-#820) every table renders in its
// free state; a held sale carrying table_id flips the tile to occupied with
// an elapsed-minutes label.
func TestTablesStatePartial_FreeTodayOccupiedViaTableID(t *testing.T) {
	mux, d := newTablesTestMux(t)
	// Real users row, same reason as TestTablesPage_Release: the create
	// below exercises the table_create audit write (ut-docs#1715).
	mgrID, err := data.NewAuthRepo(d.Db).CreateUser(t.Context(), "table-manager-state", "Manager", "manager")
	if err != nil {
		t.Fatalf("create manager: %v", err)
	}
	manager := auth.User{ID: mgrID, Role: "manager", DisplayName: "Manager"}

	rec := postForm(mux, "/api/tables", url.Values{
		"label": {"T1"}, "seat_count": {"4"}, "shape": {"rect"},
	}, &manager)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: code=%d", rec.Code)
	}

	get := func() string {
		req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/tables/state", nil), manager)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("state partial: code=%d", rec.Code)
		}
		return rec.Body.String()
	}

	body := get()
	if !strings.Contains(body, "<svg") || !strings.Contains(body, "T1") {
		t.Fatalf("state partial must render the SVG plan with the table: %q", body)
	}
	if !strings.Contains(body, "table-free") || strings.Contains(body, "table-occupied") {
		t.Fatalf("pre-#820 every table must render free: %q", body)
	}

	// Occupied branch: an open order assigned to the table (as #820 will
	// write it), opened 30 minutes ago.
	var id string
	if err := d.Db.QueryRow(`SELECT id FROM tables WHERE label = 'T1'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	since := time.Now().UTC().Add(-30 * time.Minute).Format("2006-01-02 15:04:05")
	if _, err := d.Db.Exec(
		`INSERT INTO held_sales (id, label, total_minor, line_count, payload, table_id, created_at)
		 VALUES ('h1','',0,0,'{}',?,?)`, id, since); err != nil {
		t.Fatal(err)
	}
	body = get()
	if !strings.Contains(body, "table-occupied") {
		t.Fatalf("assigned table must render occupied: %q", body)
	}
	if !strings.Contains(body, "30") {
		t.Fatalf("occupied tile must show elapsed minutes: %q", body)
	}
}

// TestTablesPage_RepoFailureRendersErrorPageNotBareText is the regression
// test for the live incident ut-docs#1455 reports (TECLAST tablet,
// 0.9.1-1423b): ListTablesWithState failing used to write a bare, unlogged
// http.Error — on a pinned Android kiosk that replaces the whole screen
// with plain text and no way back. It must now render the full layout
// (rail + Back to sale) with a translated message, log the real error, and
// never leak that raw error into the response.
func TestTablesPage_RepoFailureRendersErrorPageNotBareText(t *testing.T) {
	mux, d := newTablesTestMux(t)

	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatalf("i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")
	logging.ResetRecent()

	// Force ListTablesWithState to fail with a raw driver error, without
	// touching canPerform's own permission check (a different table).
	if _, err := d.Db.Exec(`DROP TABLE tables`); err != nil {
		t.Fatalf("drop tables: %v", err)
	}

	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/tables", nil), manager)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `class="nav"`) {
		t.Fatalf("response has no nav rail — a kiosk hitting this has no way back:\n%s", body)
	}
	if !strings.Contains(body, "Back to sale") {
		t.Fatalf("response has no \"Back to sale\" link:\n%s", body)
	}
	if !strings.Contains(body, "Try again, or use the menu to keep working") {
		t.Fatalf("response missing the translated error message:\n%s", body)
	}
	if strings.Contains(body, "no such table") || strings.Contains(body, "sqlite") {
		t.Fatalf("response leaked the raw driver error:\n%s", body)
	}

	found := false
	for _, p := range logging.Recent() {
		if strings.Contains(p.Msg, "no such table: tables") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("the real repo error was not logged — this is the other half of #1455's bug (a silent failure)")
	}
}

// The live-state HTMX partial hits the exact same failure but must answer
// with a short, translated fragment body — not the full-page RenderError,
// which would embed a whole HTML document into the polling swap target.
func TestTablesLiveState_RepoFailureStaysAFragment(t *testing.T) {
	mux, d := newTablesTestMux(t)

	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatalf("i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")

	if _, err := d.Db.Exec(`DROP TABLE tables`); err != nil {
		t.Fatalf("drop tables: %v", err)
	}

	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/tables/state", nil), manager)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "<!DOCTYPE") || strings.Contains(body, `class="nav"`) {
		t.Fatalf("fragment response must not embed the full page layout:\n%s", body)
	}
	if !strings.Contains(body, httpx.T("en", "tables.error.load_failed")) {
		t.Fatalf("fragment missing the translated error message:\n%s", body)
	}
}

// elapsedMinutes parses both timestamp formats live held_sales rows carry:
// the schema default (datetime('now') → "2006-01-02 15:04:05", UTC) and
// RFC3339 in case a writer ever sets it explicitly.
func TestTablesElapsedMinutes(t *testing.T) {
	now := time.Date(2026, 8, 18, 11, 0, 0, 0, time.UTC)
	if m := elapsedMinutes("2026-08-18 10:30:00", now); m != 30 {
		t.Fatalf("sqlite format: got %d, want 30", m)
	}
	if m := elapsedMinutes("2026-08-18T09:45:00Z", now); m != 75 {
		t.Fatalf("rfc3339: got %d, want 75", m)
	}
	if m := elapsedMinutes("", now); m != 0 {
		t.Fatalf("empty: got %d, want 0", m)
	}
	if m := elapsedMinutes("garbage", now); m != 0 {
		t.Fatalf("garbage: got %d, want 0", m)
	}
	// A clock skew putting the order "in the future" must not render a
	// negative elapsed time.
	if m := elapsedMinutes("2026-08-18 11:30:00", now); m != 0 {
		t.Fatalf("future: got %d, want 0", m)
	}
}

// ut-docs#7496: the tables list follows the list/edit dialog standard. One
// create path (the dialog), edit/deactivate in the dialog, QR and Release
// stay on the row as operational actions.
func TestTablesPage_RendersListHeaderAndRecordDialog(t *testing.T) {
	mux, d := newTablesTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	repo := data.NewPOSRepo(d.Db)
	enabledID, err := repo.CreateTable(t.Context(), "Window", "Front", 4, "round", 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	offID, err := repo.CreateTable(t.Context(), "Off", "", 2, "rect", 200, 200)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetTableEnabled(t.Context(), offID, false); err != nil {
		t.Fatal(err)
	}
	// Occupied via a live claim: only this one offers Free table.
	if _, err := d.Db.Exec(`INSERT INTO table_claims (table_id, claimed_at, till_id) VALUES (?, datetime('now'), 'some-other-till')`, enabledID); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, auth.WithUser(httptest.NewRequest(http.MethodGet, "/tables", nil), manager))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tables: %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`id="tables-search"`, `data-list-filter="#tables-table .table-row"`, `id="tables-new"`,
		`data-record-dialog-open="table-dialog"`, `<dialog id="table-dialog"`, `id="table-form"`,
		`data-record-form="table-form"`, `hx-target="#table-dialog-msg"`, `name="pos_x"`, `name="pos_y"`,
		`name="label"`, `name="area_zone"`, `name="seat_count"`, `name="shape"`,
		`data-record-open="table-dialog"`, `data-record-action="/api/tables/` + enabledID + `"`,
		`data-record-destructive-action="/api/tables/` + enabledID + `/active"`,
		`data-field-label="Window"`, `data-field-area_zone="Front"`, `data-field-seat_count="4"`,
		`data-field-shape="round"`, `data-field-active="1"`, `data-field-active="0"`,
		`id="table-qr-modal"`, `id="tables-no-results"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	for _, gone := range []string{`id="table-add-modal"`, `class="card users-form"`, `class="users-inline"`, `id="table-add-x"`} {
		if strings.Contains(body, gone) {
			t.Errorf("page must not contain %q", gone)
		}
	}
	// QR only for enabled rows, Free table only for occupied ones.
	if n := strings.Count(body, `data-testid="table-qr-open"`); n != 1 {
		t.Errorf("QR buttons = %d, want 1 (enabled table only)", n)
	}
	if n := strings.Count(body, `/release"`); n != 1 {
		t.Errorf("Release forms = %d, want 1 (occupied table only)", n)
	}
	// The floor plan and its poll are untouched.
	if !strings.Contains(body, `id="floorplan-wrap"`) || !strings.Contains(body, `every 15s`) {
		t.Error("floor plan section lost")
	}
}

// HX-Request variants (the dialog's own boosted forms): success navigates
// with HX-Redirect, a refusal is a translated fragment for the dialog's
// message region; the non-htmx answers stay the plain 303s.
func TestTablesPage_DialogRequestsAnswerWithRedirectHeaderOrFragment(t *testing.T) {
	mux, d := newTablesTestMux(t)
	mgrID, err := data.NewAuthRepo(d.Db).CreateUser(t.Context(), "table-manager-dlg", "Manager", "manager")
	if err != nil {
		t.Fatal(err)
	}
	manager := auth.User{ID: mgrID, Role: "manager", DisplayName: "Manager"}
	id, err := data.NewPOSRepo(d.Db).CreateTable(t.Context(), "T1", "", 4, "rect", 100, 100)
	if err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct {
		path string
		form url.Values
	}{
		"create": {"/api/tables", url.Values{"label": {"New"}, "shape": {"rect"}}},
		"update": {"/api/tables/" + id, url.Values{"label": {"Renamed"}, "shape": {"rect"}}},
		"active": {"/api/tables/" + id + "/active", url.Values{"active": {"0"}}},
	} {
		rec := postFormHtmx(mux, c.path, c.form, &manager)
		if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "/tables" {
			t.Errorf("%s ok: code=%d HX-Redirect=%q, want 200 + /tables", name, rec.Code, rec.Header().Get("HX-Redirect"))
		}
	}

	rec := postFormHtmx(mux, "/api/tables", url.Values{"label": {"  "}, "shape": {"rect"}}, &manager)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), httpx.T("en", "tables.error.required")) || rec.Header().Get("Location") != "" {
		t.Errorf("validation refusal: code=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = postFormHtmx(mux, "/api/tables/nope", url.Values{"label": {"X"}, "shape": {"rect"}}, &manager)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), httpx.T("en", "tables.error.not_found")) {
		t.Errorf("not-found refusal: code=%d body=%q", rec.Code, rec.Body.String())
	}

	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/tables", "/api/tables/" + id, "/api/tables/" + id + "/active"} {
		rec = postFormHtmx(mux, path, url.Values{"label": {"X"}, "shape": {"rect"}, "active": {"0"}}, &manager)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), httpx.T("en", "tables.error.replica_use_primary")) {
			t.Errorf("replica %s: code=%d body=%q", path, rec.Code, rec.Body.String())
		}
	}
	// Release posts a plain form: it keeps its 303.
	if rec := postForm(mux, "/api/tables/"+id+"/release", nil, &manager); rec.Header().Get("Location") != "/tables?err=tables.error.replica_use_primary" {
		t.Errorf("release on replica: loc=%q", rec.Header().Get("Location"))
	}
}
