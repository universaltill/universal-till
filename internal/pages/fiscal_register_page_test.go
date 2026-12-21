package pages

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
)

// seedTaxDeCatalogRow inserts the plugin_catalog row seedActiveTaxDePlugin/
// seedDisabledTaxDePlugin's own plugins row now needs: openPagesTestDB runs
// the real migrated schema (ut-docs#1657/#1676), where plugins has a
// composite FOREIGN KEY (id, version) REFERENCES plugin_catalog (id,
// version) and entrypoint NOT NULL on both tables -- this file's own
// fixture/schema gap note (below) predates that swap and no longer applies.
func seedTaxDeCatalogRow(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO plugin_catalog (id, version, name, description, runtime, entrypoint, package_url, sha256, author, website, tags_json, min_pos_version, api_version, published_at) VALUES ('com.universaltill.tax-de', '1.0.0', 'German Tax', 'desc', 'go', 'entry', 'url', 'sha', 'auth', 'site', '[]', '0.0.0', '1', datetime('now'))`); err != nil {
		t.Fatalf("seed tax-de plugin_catalog: %v", err)
	}
}

// seedActiveTaxDePlugin inserts a minimal com.universaltill.tax-de row into
// `plugins` (used by menu_page_test.go's and admin_page_test.go's tile/
// cluster-gate tests, ut-docs#1084 and ut-docs#2008).
func seedActiveTaxDePlugin(t *testing.T, db *sql.DB) {
	t.Helper()
	seedTaxDeCatalogRow(t, db)
	if _, err := db.Exec(`INSERT INTO plugins (id, name, version, entrypoint, is_active) VALUES ('com.universaltill.tax-de', 'German Tax', '1.0.0', 'entry', 1)`); err != nil {
		t.Fatalf("seed active tax-de plugin: %v", err)
	}
}

// seedDisabledTaxDePlugin is seedActiveTaxDePlugin's installed-but-disabled
// counterpart (ut-docs#531's precedent, import_page_test.go's
// installTaxDePluginDisabled) -- used by admin_page_test.go to prove the
// fiscal_register_de predicate (and so the /admin Fiscal cluster) actually
// checks is_active, not merely row existence.
func seedDisabledTaxDePlugin(t *testing.T, db *sql.DB) {
	t.Helper()
	seedTaxDeCatalogRow(t, db)
	if _, err := db.Exec(`INSERT INTO plugins (id, name, version, entrypoint, is_active) VALUES ('com.universaltill.tax-de', 'German Tax', '1.0.0', 'entry', 0)`); err != nil {
		t.Fatalf("seed disabled tax-de plugin: %v", err)
	}
}

// §146a Abs. 4 AO fiscal register page (ut-docs#665). Data capture only —
// no export, no XML, no filing (that's ut-docs#937). Structural mirror of
// registers_page_test.go's setup.

func newFiscalRegisterTestMux(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)
	// ut-docs#1682: every test in this file acts as manager "m1" via
	// auth.WithUser; audit_log.actor_id has a real FK to users(id) now that
	// openPagesTestDB runs real migrations (ut-docs#1676), so "m1" needs a
	// real seeded row.
	if _, err := db.Exec(`INSERT INTO users(id,username,display_name,pin_hash,role) VALUES('m1','m1','Manager','','manager')`); err != nil {
		t.Fatalf("seed manager m1: %v", err)
	}

	// Settings backs the replica check (SyncPrimaryURL) -- left unset, this
	// till is a primary/standalone, matching every pre-existing test in
	// this file, same convention as registers_page_test.go.
	d := &common.Deps{Db: db, Menu: []common.MenuItem{{Href: "/", Label: "Home"}}, AuthSvc: auth.NewService(db), Settings: settings.NewStore(db)}
	mux := http.NewServeMux()
	registerFiscalRegisterDE(mux, d)
	return mux, d
}

// ut-docs#1670: fiscal_register: rows are §146a Abs. 4 AO shop-wide
// compliance data that now syncs primary->satellite via plugin_storage's
// scoped adminTables entry (sync_admin_repo.go). A write accepted on a
// satellite would either be silently overwritten by the next admin pull, or
// (before this fix, since plugin_storage wasn't synced at all) diverge
// forever -- same #1546 shape as registers_page.go's own replica gate. All
// three mutating routes must refuse on a replica.
func TestFiscalRegisterPage_MutationsRefusedOnReplica(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	regID := createRegisterForFiscalTest(t, d, "Front Till")

	// An entry that existed before this till became a replica (e.g. synced
	// down from the primary) -- used below to check decommission/address,
	// since create itself is refused and can't produce one.
	createForm := url.Values{
		"register_id":          {regID},
		"eas_software":         {"AwesomePOS"},
		"eas_serial":           {"eas-existing"},
		"tse_serial":           {"tse-existing"},
		"tse_certification_id": {"cert-existing"},
		"tse_type":             {"cloud-tse"},
		"acquired_on":          {"2026-01-01"},
	}
	if rec := postForm(mux, "/api/fiscal-register", createForm, &manager); rec.Code != http.StatusSeeOther {
		t.Fatalf("seed entry: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var entryID string
	if err := d.Db.QueryRow(`SELECT json_extract(value, '$.id') FROM plugin_storage WHERE plugin_id = 'com.universaltill.tax-de' AND json_extract(value, '$.eas_serial') = 'eas-existing'`).Scan(&entryID); err != nil {
		t.Fatalf("lookup seeded entry: %v", err)
	}
	var locID string
	if err := d.Db.QueryRow(`SELECT id FROM stock_locations LIMIT 1`).Scan(&locID); err != nil {
		t.Fatalf("lookup any location: %v", err)
	}

	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatalf("set primary_url: %v", err)
	}

	// Create.
	rec := postForm(mux, "/api/fiscal-register", createForm, &manager)
	if rec.Header().Get("Location") != "/fiscal-register?err=fiscalregister.error.replica_use_primary" {
		t.Fatalf("create on replica: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	var count int
	if err := d.Db.QueryRow(`SELECT count(*) FROM plugin_storage WHERE plugin_id = 'com.universaltill.tax-de' AND json_extract(value, '$.eas_serial') = 'eas-existing'`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("a second entry must not be created on a replica, found %d rows", count)
	}

	// Decommission.
	rec = postForm(mux, "/api/fiscal-register/"+entryID+"/decommission", url.Values{}, &manager)
	if rec.Header().Get("Location") != "/fiscal-register?err=fiscalregister.error.replica_use_primary" {
		t.Fatalf("decommission on replica: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	var decommissionedOn *string
	if err := d.Db.QueryRow(`SELECT json_extract(value, '$.decommissioned_on') FROM plugin_storage WHERE plugin_id = 'com.universaltill.tax-de' AND key = 'fiscal_register:' || ?`, entryID).Scan(&decommissionedOn); err != nil {
		t.Fatalf("lookup entry after blocked decommission: %v", err)
	}
	if decommissionedOn != nil {
		t.Fatalf("blocked replica decommission still took effect: decommissioned_on = %q", *decommissionedOn)
	}

	// Address update.
	rec = postForm(mux, "/api/fiscal-register/locations/"+locID+"/address", url.Values{"street": {"Nope"}, "postcode": {"00000"}, "city": {"Nope"}}, &manager)
	if rec.Header().Get("Location") != "/fiscal-register?err=fiscalregister.error.replica_use_primary" {
		t.Fatalf("address update on replica: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	var city string
	if err := d.Db.QueryRow(`SELECT COALESCE(address_city, '') FROM stock_locations WHERE id = ?`, locID).Scan(&city); err != nil {
		t.Fatalf("lookup location after blocked address update: %v", err)
	}
	if city == "Nope" {
		t.Fatalf("blocked replica address update still took effect")
	}
}

// ut-docs#1670 review (N5): requireManager must run BEFORE requirePrimary,
// same order as registers_page.go — a non-manager on a replica must still
// get 403, never the primary-only redirect, or the redirect's presence
// would leak "this till is a replica" to an unauthorized caller. Every
// other test in this file uses a manager actor, so this is the one case
// that actually pins the ordering (swapping the two checks wouldn't fail
// any of them).
func TestFiscalRegisterPage_NonManagerOnReplicaGetsManagerError(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	cashier := auth.User{ID: "c1", Role: "cashier", DisplayName: "Cash"}
	regID := createRegisterForFiscalTest(t, d, "Front Till")

	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatalf("set primary_url: %v", err)
	}

	rec := postForm(mux, "/api/fiscal-register", url.Values{
		"register_id":          {regID},
		"eas_software":         {"AwesomePOS"},
		"eas_serial":           {"eas-cashier-replica"},
		"tse_serial":           {"tse-cashier-replica"},
		"tse_certification_id": {"cert-cashier-replica"},
		"tse_type":             {"cloud-tse"},
		"acquired_on":          {"2026-01-01"},
	}, &cashier)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cashier create on replica: code=%d, want 403 (manager gate must win, not the replica redirect); loc=%q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestFiscalRegisterPage_ReachableUnderAuthOff(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newFiscalRegisterTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/fiscal-register", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /fiscal-register under UT_AUTH=off = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestFiscalRegisterPage_ManagerGate(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	cashier := auth.User{ID: "c1", Role: "cashier", DisplayName: "Cash"}
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/fiscal-register", nil), cashier)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cashier GET /fiscal-register = %d, want 403", rec.Code)
	}
	// ut-docs#1458: GET /fiscal-register must render the full layout on
	// 403 too, not a bare rail-less body (same fix class as #1455).
	if body := rec.Body.String(); !strings.Contains(body, `class="nav"`) {
		t.Fatalf("cashier's 403 on GET /fiscal-register has no nav rail:\n%s", body)
	}

	req = auth.WithUser(httptest.NewRequest(http.MethodGet, "/fiscal-register", nil), manager)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("manager GET /fiscal-register = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// All three mutating routes must gate a cashier too (2026-08-24 review,
	// S1) -- the GET check above proves nothing about them, and this exact
	// gap (a page's GET gated, its POST routes not separately tested) is
	// precisely the class of regression this repo's own review standard
	// exists to catch.
	regID := createRegisterForFiscalTest(t, d, "Gate Test Till")
	createForm := url.Values{
		"register_id":          {regID},
		"eas_software":         {"AwesomePOS"},
		"eas_serial":           {"eas-gate"},
		"tse_serial":           {"tse-gate"},
		"tse_certification_id": {"cert-gate"},
		"tse_type":             {"cloud-tse"},
		"acquired_on":          {"2026-01-01"},
	}
	if rec := postForm(mux, "/api/fiscal-register", createForm, &cashier); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier create = %d, want 403", rec.Code)
	}

	// Seed one real entry (as manager) so the decommission/address routes
	// have a target id to attempt against.
	if rec := postForm(mux, "/api/fiscal-register", createForm, &manager); rec.Code != http.StatusSeeOther {
		t.Fatalf("seed entry: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var entryID string
	if err := d.Db.QueryRow(`SELECT json_extract(value, '$.id') FROM plugin_storage WHERE plugin_id = 'com.universaltill.tax-de' AND json_extract(value, '$.eas_serial') = 'eas-gate'`).Scan(&entryID); err != nil {
		t.Fatalf("lookup seeded entry: %v", err)
	}
	var locID string
	if err := d.Db.QueryRow(`SELECT id FROM stock_locations LIMIT 1`).Scan(&locID); err != nil {
		t.Fatalf("lookup any location: %v", err)
	}

	if rec := postForm(mux, "/api/fiscal-register/"+entryID+"/decommission", url.Values{}, &cashier); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier decommission = %d, want 403", rec.Code)
	}
	addrForm := url.Values{"street": {"Nope"}, "postcode": {"00000"}, "city": {"Nope"}}
	if rec := postForm(mux, "/api/fiscal-register/locations/"+locID+"/address", addrForm, &cashier); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier address update = %d, want 403", rec.Code)
	}

	// The cashier's blocked decommission/address attempts must not have
	// taken effect.
	var decommissionedOn *string
	if err := d.Db.QueryRow(`SELECT json_extract(value, '$.decommissioned_on') FROM plugin_storage WHERE plugin_id = 'com.universaltill.tax-de' AND key = 'fiscal_register:' || ?`, entryID).Scan(&decommissionedOn); err != nil {
		t.Fatalf("lookup entry after blocked decommission: %v", err)
	}
	if decommissionedOn != nil {
		t.Fatalf("blocked cashier decommission still took effect: decommissioned_on = %q", *decommissionedOn)
	}
	var city string
	if err := d.Db.QueryRow(`SELECT COALESCE(address_city, '') FROM stock_locations WHERE id = ?`, locID).Scan(&city); err != nil {
		t.Fatalf("lookup location after blocked address update: %v", err)
	}
	if city == "Nope" {
		t.Fatalf("blocked cashier address update still took effect")
	}
}

// createRegisterForFiscalTest seeds a register the create-entry form can
// target, returning its id.
func createRegisterForFiscalTest(t *testing.T, d *common.Deps, name string) string {
	t.Helper()
	var id string
	if err := d.Db.QueryRow(`SELECT id FROM registers WHERE name = ?`, name).Scan(&id); err == nil {
		return id
	}
	id = "reg-" + name
	if _, err := d.Db.Exec(`INSERT INTO registers (id, name, is_active) VALUES (?, ?, 1)`, id, name); err != nil {
		t.Fatalf("seed register %s: %v", name, err)
	}
	return id
}

func TestFiscalRegisterPageCreate_Success(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	regID := createRegisterForFiscalTest(t, d, "Front Till")

	form := url.Values{
		"register_id":          {regID},
		"eas_software":         {"AwesomePOS"},
		"eas_serial":           {"eas-1"},
		"tse_serial":           {"tse-1"},
		"tse_certification_id": {"cert-1"},
		"tse_type":             {"cloud-tse"},
		"acquired_on":          {"2026-01-15"},
	}
	rec := postForm(mux, "/api/fiscal-register", form, &manager)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/fiscal-register" {
		t.Fatalf("create: code=%d loc=%q body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/fiscal-register", nil), manager)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /fiscal-register = %d", rec.Code)
	}
	if !strings.Contains(body, "eas-1") || !strings.Contains(body, "tse-1") {
		t.Fatalf("expected new entry to render, got: %s", body)
	}
	// eas_type defaults server-side when blank.
	if !strings.Contains(body, "Tablet-/App-Kassen-Systeme") {
		t.Fatalf("expected default eas_type to be applied, got: %s", body)
	}

	// Audit was recorded.
	var action string
	if err := d.Db.QueryRow(`SELECT action FROM audit_log WHERE entity_type = 'fiscal_register_de' ORDER BY created_at DESC LIMIT 1`).Scan(&action); err != nil {
		t.Fatalf("audit lookup: %v", err)
	}
	if action != "fiscal_register_de_create" {
		t.Fatalf("audit action = %q, want fiscal_register_de_create", action)
	}
}

func TestFiscalRegisterPageCreate_RequiredFieldsValidated(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	regID := createRegisterForFiscalTest(t, d, "Front Till")

	// Missing register_id.
	form := url.Values{
		"eas_software":         {"AwesomePOS"},
		"eas_serial":           {"eas-1"},
		"tse_serial":           {"tse-1"},
		"tse_certification_id": {"cert-1"},
		"tse_type":             {"cloud-tse"},
		"acquired_on":          {"2026-01-15"},
	}
	rec := postForm(mux, "/api/fiscal-register", form, &manager)
	if rec.Header().Get("Location") != "/fiscal-register?err=fiscalregister.error.required" {
		t.Fatalf("missing register_id: loc=%q", rec.Header().Get("Location"))
	}

	// Whitespace-only eas_serial.
	form = url.Values{
		"register_id":          {regID},
		"eas_software":         {"AwesomePOS"},
		"eas_serial":           {"   "},
		"tse_serial":           {"tse-1"},
		"tse_certification_id": {"cert-1"},
		"tse_type":             {"cloud-tse"},
		"acquired_on":          {"2026-01-15"},
	}
	rec = postForm(mux, "/api/fiscal-register", form, &manager)
	if rec.Header().Get("Location") != "/fiscal-register?err=fiscalregister.error.required" {
		t.Fatalf("whitespace eas_serial: loc=%q", rec.Header().Get("Location"))
	}
}

func TestFiscalRegisterPageCreate_BadDateValidated(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	regID := createRegisterForFiscalTest(t, d, "Front Till")

	form := url.Values{
		"register_id":          {regID},
		"eas_software":         {"AwesomePOS"},
		"eas_serial":           {"eas-1"},
		"tse_serial":           {"tse-1"},
		"tse_certification_id": {"cert-1"},
		"tse_type":             {"cloud-tse"},
		"acquired_on":          {"15-01-2026"}, // wrong format
	}
	rec := postForm(mux, "/api/fiscal-register", form, &manager)
	if rec.Header().Get("Location") != "/fiscal-register?err=fiscalregister.error.invalid_date" {
		t.Fatalf("bad acquired_on: loc=%q", rec.Header().Get("Location"))
	}

	form = url.Values{
		"register_id":          {regID},
		"eas_software":         {"AwesomePOS"},
		"eas_serial":           {"eas-1"},
		"tse_serial":           {"tse-1"},
		"tse_certification_id": {"cert-1"},
		"tse_type":             {"cloud-tse"},
		"acquired_on":          {"2026-01-15"},
		"commissioned_on":      {"not-a-date"},
	}
	rec = postForm(mux, "/api/fiscal-register", form, &manager)
	if rec.Header().Get("Location") != "/fiscal-register?err=fiscalregister.error.invalid_date" {
		t.Fatalf("bad commissioned_on: loc=%q", rec.Header().Get("Location"))
	}
}

func TestFiscalRegisterPageDecommission(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	regID := createRegisterForFiscalTest(t, d, "Front Till")

	form := url.Values{
		"register_id":          {regID},
		"eas_software":         {"AwesomePOS"},
		"eas_serial":           {"eas-9"},
		"tse_serial":           {"tse-9"},
		"tse_certification_id": {"cert-9"},
		"tse_type":             {"cloud-tse"},
		"acquired_on":          {"2026-01-01"},
	}
	rec := postForm(mux, "/api/fiscal-register", form, &manager)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: code=%d", rec.Code)
	}
	var id string
	if err := d.Db.QueryRow(`SELECT json_extract(value, '$.id') FROM plugin_storage WHERE plugin_id = 'com.universaltill.tax-de' AND json_extract(value, '$.eas_serial') = 'eas-9'`).Scan(&id); err != nil {
		t.Fatalf("lookup: %v", err)
	}

	rec = postForm(mux, "/api/fiscal-register/"+id+"/decommission", url.Values{}, &manager)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/fiscal-register" {
		t.Fatalf("decommission: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// The date is server-stamped to today, not client-supplied.
	var decommissionedOn string
	if err := d.Db.QueryRow(`SELECT json_extract(value, '$.decommissioned_on') FROM plugin_storage WHERE plugin_id = 'com.universaltill.tax-de' AND key = 'fiscal_register:' || ?`, id).Scan(&decommissionedOn); err != nil {
		t.Fatalf("lookup decommissioned_on: %v", err)
	}
	wantToday := time.Now().UTC().Format("2006-01-02")
	if decommissionedOn != wantToday {
		t.Fatalf("decommissioned_on = %q, want %q (today, server-stamped)", decommissionedOn, wantToday)
	}

	// The row stays listed with status flipped, not removed.
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/fiscal-register", nil), manager)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, "eas-9") {
		t.Fatalf("decommissioned entry must stay listed, got: %s", body)
	}

	// Audit was recorded.
	var action string
	if err := d.Db.QueryRow(`SELECT action FROM audit_log WHERE entity_type = 'fiscal_register_de' AND action = 'fiscal_register_de_decommission'`).Scan(&action); err != nil {
		t.Fatalf("audit lookup: %v", err)
	}
}

func TestFiscalRegisterPageAddressUpdate(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}

	var locID string
	if err := d.Db.QueryRow(`SELECT id FROM stock_locations WHERE name = 'Main'`).Scan(&locID); err != nil {
		t.Fatalf("lookup seeded location: %v", err)
	}
	// A location only gets a heading (and so its address form) once it has
	// at least one fiscal register entry -- give it a register + entry
	// first, same as a real shop would have before ever touching this page.
	if _, err := d.Db.Exec(`INSERT INTO registers (id, name, location_id, is_active) VALUES ('reg-main', 'Main Till', ?, 1)`, locID); err != nil {
		t.Fatalf("seed register for loc_main: %v", err)
	}
	createForm := url.Values{
		"register_id":          {"reg-main"},
		"eas_software":         {"AwesomePOS"},
		"eas_serial":           {"eas-addr"},
		"tse_serial":           {"tse-addr"},
		"tse_certification_id": {"cert-addr"},
		"tse_type":             {"cloud-tse"},
		"acquired_on":          {"2026-01-01"},
	}
	if rec := postForm(mux, "/api/fiscal-register", createForm, &manager); rec.Code != http.StatusSeeOther {
		t.Fatalf("seed entry for loc_main: code=%d body=%s", rec.Code, rec.Body.String())
	}

	form := url.Values{"street": {"Hauptstraße 1"}, "postcode": {"10115"}, "city": {"Berlin"}}
	rec := postForm(mux, "/api/fiscal-register/locations/"+locID+"/address", form, &manager)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/fiscal-register" {
		t.Fatalf("address update: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	var street, postcode, city string
	if err := d.Db.QueryRow(`SELECT address_street, address_postcode, address_city FROM stock_locations WHERE id = ?`, locID).
		Scan(&street, &postcode, &city); err != nil {
		t.Fatalf("lookup address: %v", err)
	}
	if street != "Hauptstraße 1" || postcode != "10115" || city != "Berlin" {
		t.Fatalf("address mismatch: street=%q postcode=%q city=%q", street, postcode, city)
	}

	// It renders on the page.
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/fiscal-register", nil), manager)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "Berlin") {
		t.Fatalf("expected updated address to render, got: %s", rec.Body.String())
	}
}

// The list is grouped/joined correctly, including an entry whose register
// has no location assigned (it must still render, under a "no location"
// grouping, not be silently dropped).
func TestFiscalRegisterPage_ListsUnassignedRegisterEntry(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	regID := createRegisterForFiscalTest(t, d, "Unassigned Till")

	form := url.Values{
		"register_id":          {regID},
		"eas_software":         {"AwesomePOS"},
		"eas_serial":           {"eas-unassigned"},
		"tse_serial":           {"tse-unassigned"},
		"tse_certification_id": {"cert-unassigned"},
		"tse_type":             {"cloud-tse"},
		"acquired_on":          {"2026-01-01"},
	}
	rec := postForm(mux, "/api/fiscal-register", form, &manager)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: code=%d", rec.Code)
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/fiscal-register", nil), manager)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /fiscal-register = %d", rec.Code)
	}
	if !strings.Contains(body, "eas-unassigned") {
		t.Fatalf("expected the unassigned register's entry to be listed, got: %s", body)
	}
}

// ut-docs#2116: /fiscal-register is one of the /admin tree's six
// destinations, converted to the same two-pane master-detail shell /items
// uses (ut-docs#1950). An htmx request (from that panel) must get just the
// "content" block, plus an out-of-band refresh of the admin tree with
// /fiscal-register marked is-current — not the full standalone page's
// chrome. Country=DE + the German tax plugin active so the entry actually
// appears in the tree at all (fiscalRegisterPluginActive's gate,
// ut-docs#1084) — without that the OOB tree simply omits the row.
func TestFiscalRegisterPage_HXRequestReturnsContentFragmentWithOOBAdminTree(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	seedActiveTaxDePlugin(t, d.Db)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/fiscal-register", nil), manager)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("htmx GET /fiscal-register: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "<html") || strings.Contains(body, `class="nav"`) {
		t.Errorf("htmx request re-rendered the whole page shell: %s", body)
	}
	railStart := strings.Index(body, `id="admin-tree"`)
	if railStart < 0 || !strings.Contains(body, `hx-swap-oob="true"`) {
		t.Fatalf("fragment missing the OOB admin-tree swap: %s", body)
	}
	rail := body[railStart:]
	idx := strings.Index(rail, `href="/fiscal-register"`)
	if idx < 0 {
		t.Fatalf("OOB admin tree missing the /fiscal-register row: %s", rail)
	}
	tagStart := strings.LastIndex(rail[:idx], "<a ")
	tagEnd := strings.Index(rail[tagStart:], ">") + tagStart
	if !strings.Contains(rail[tagStart:tagEnd], "is-current") {
		t.Errorf("the /fiscal-register row itself is not marked is-current: %s", rail[tagStart:tagEnd])
	}
}

// A plain browser GET (no HX-Request) must still render the exact same full
// standalone page as before this card.
func TestFiscalRegisterPage_NonHXRequestStillRendersFullPage(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	seedActiveTaxDePlugin(t, d.Db)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/fiscal-register", nil), manager)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /fiscal-register: %d %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "<html") || !strings.Contains(body, `class="nav"`) {
		t.Errorf("expected the full standalone page shell, got: %s", body)
	}
}

// ut-docs#2091's Vary requirement, extended to /fiscal-register now that it
// is a dual-mode destination too.
func TestFiscalRegisterPage_VaryHXRequestOnBothBranches(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	seedActiveTaxDePlugin(t, d.Db)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}

	fragReq := auth.WithUser(httptest.NewRequest(http.MethodGet, "/fiscal-register", nil), manager)
	fragReq.Header.Set("HX-Request", "true")
	fragRec := httptest.NewRecorder()
	mux.ServeHTTP(fragRec, fragReq)
	if got := fragRec.Header().Get("Vary"); got != "HX-Request" {
		t.Errorf("fragment branch: Vary header = %q, want %q", got, "HX-Request")
	}

	fullReq := auth.WithUser(httptest.NewRequest(http.MethodGet, "/fiscal-register", nil), manager)
	fullRec := httptest.NewRecorder()
	mux.ServeHTTP(fullRec, fullReq)
	if got := fullRec.Header().Get("Vary"); got != "HX-Request" {
		t.Errorf("full-page branch: Vary header = %q, want %q", got, "HX-Request")
	}
}

// ut-docs#2186: adopts the ut-docs#2010 list/edit dialog standard
// (ut-docs/reference/list-and-dialog-pattern.md), mirroring
// categories_page_test.go's TestCategoriesPage_RendersRecordDialogWithFieldsSlot
// — the slot contract fails at TEMPLATE-EXECUTE time, not parse time, if a
// page using record_dialog forgets to define record_dialog_fields/
// record_dialog_destructive, so every adopting page pins its rendered
// dialog body in a Go test. Fiscal-register entries have no update
// endpoint (create + one-directional decommission only), so a row here
// opens the SAME dialog markup in a read-only "view" mode rather than a
// real edit form — this test only pins that the dialog/slots render at
// all; the view-mode field-disabling itself is client-side (the page's
// own <script>, record-dialog:open) and has no Go-level coverage.
func TestFiscalRegisterPage_RendersRecordDialogWithFieldsSlot(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	// Registered against the seeded "Main" location (not
	// createRegisterForFiscalTest's location-less till), same setup as
	// TestFiscalRegisterPageAddressUpdate -- a group only gets its address
	// form once it has a real location, and this test also asserts that
	// form stays untouched.
	var locID string
	if err := d.Db.QueryRow(`SELECT id FROM stock_locations WHERE name = 'Main'`).Scan(&locID); err != nil {
		t.Fatalf("lookup seeded location: %v", err)
	}
	regID := "reg-slot-main"
	if _, err := d.Db.Exec(`INSERT INTO registers (id, name, location_id, is_active) VALUES (?, 'Front Till', ?, 1)`, regID, locID); err != nil {
		t.Fatalf("seed register: %v", err)
	}

	form := url.Values{
		"register_id":          {regID},
		"eas_software":         {"AwesomePOS"},
		"eas_serial":           {"eas-slot"},
		"tse_serial":           {"tse-slot"},
		"tse_certification_id": {"cert-slot"},
		"tse_type":             {"cloud-tse"},
		"acquired_on":          {"2026-01-15"},
	}
	if rec := postForm(mux, "/api/fiscal-register", form, &manager); rec.Code != http.StatusSeeOther {
		t.Fatalf("seed entry: code=%d body=%s", rec.Code, rec.Body.String())
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/fiscal-register", nil), manager)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /fiscal-register: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	// The list header: a search box wired across every group's rows via the
	// shared entry-row class, and an icon-only New button wired to the
	// dialog, each with an accessible name.
	if !strings.Contains(body, `class="list-header"`) {
		t.Errorf("page has no .list-header")
	}
	if !strings.Contains(body, `data-list-filter="#fiscal-register-groups .entry-row"`) {
		t.Errorf("search box is not wired to the fiscal-register entry rows")
	}
	if !strings.Contains(body, `data-record-dialog-open="fiscal-register-dialog"`) {
		t.Errorf("New button is not wired to the dialog")
	}

	// The dialog itself, and the slot contract: the body holds the form with
	// the fields the create form needs.
	dlgStart := strings.Index(body, `<dialog id="fiscal-register-dialog"`)
	if dlgStart < 0 {
		t.Fatalf("page has no #fiscal-register-dialog:\n%s", body)
	}
	dlgEnd := strings.Index(body[dlgStart:], `</dialog>`)
	if dlgEnd < 0 {
		t.Fatalf("dialog is not closed")
	}
	dlg := body[dlgStart : dlgStart+dlgEnd]
	bodyStart := strings.Index(dlg, `class="record-dialog-body"`)
	if bodyStart < 0 {
		t.Fatalf("dialog has no .record-dialog-body:\n%s", dlg)
	}
	dlgBody := dlg[bodyStart:]
	if !strings.Contains(dlgBody, `id="fiscal-register-form"`) || !strings.Contains(dlgBody, `name="eas_serial"`) ||
		!strings.Contains(dlgBody, `name="tse_certification_id"`) || !strings.Contains(dlgBody, `name="register_id"`) {
		t.Errorf("record_dialog_fields slot did not render the entry fields inside the dialog body:\n%s", dlgBody)
	}
	if !strings.Contains(dlg, `data-record-dialog-destructive`) {
		t.Errorf("record_dialog_destructive slot did not render inside the dialog head:\n%s", dlg)
	}
	// Save reaches the form via the HTML5 form="…" association, not by being
	// inside it.
	if !strings.Contains(dlg, `form="fiscal-register-form"`) {
		t.Errorf("Save button is not associated with #fiscal-register-form")
	}
	for _, attr := range []string{`data-create-action="/api/fiscal-register"`, `data-discard-confirm="`, `data-title-create="`, `data-title-edit="`} {
		if !strings.Contains(dlg, attr) {
			t.Errorf("dialog is missing %s", attr)
		}
	}

	// A row is tap-to-open (read-only view): it carries the prefill
	// attributes and a deliberately unregistered data-record-action so a
	// stray submit 404s instead of mutating the wrong thing, plus a real
	// focusable control as the keyboard path.
	if !strings.Contains(body, `data-record-open="fiscal-register-dialog"`) || !strings.Contains(body, `data-field-eas_serial="eas-slot"`) {
		t.Errorf("fiscal-register row is not a tap-to-open row with prefill data")
	}
	if !strings.Contains(body, `data-record-action="`) || !strings.Contains(body, `/view"`) {
		t.Errorf("fiscal-register row has no data-record-action pointing at the unregistered /view path")
	}
	if !strings.Contains(body, `data-record-edit`) {
		t.Errorf("fiscal-register row has no explicit (keyboard-reachable) open control")
	}
	// ut-docs#2186 review finding B2: the row's control opens a READ-ONLY
	// dialog (no update endpoint exists), so it must not carry the generic
	// "Edit"/pencil label the pattern uses everywhere else -- that mismatch
	// is exactly what a screen reader or a sighted operator would trust.
	if strings.Contains(body, `aria-label="Edit"`) {
		t.Errorf("fiscal-register row's open control is still labelled Edit, not View")
	}
	if !strings.Contains(body, `data-icon="eye"`) {
		t.Errorf("fiscal-register row's open control does not use the eye/View icon")
	}
	// ut-docs#2186 review finding B3: data-field-register_name backs the
	// view dialog's fallback for a register that's since been deactivated
	// (ListRegisters only returns active ones, so the <select> alone can't
	// always show the entry's actual till).
	if !strings.Contains(body, `data-field-register_name="Front Till"`) {
		t.Errorf("fiscal-register row is missing data-field-register_name")
	}
	if !strings.Contains(body, `data-record-destructive-action="/api/fiscal-register/`) || !strings.Contains(body, `/decommission"`) {
		t.Errorf("fiscal-register row is not wired to the decommission endpoint")
	}

	// The old side-by-side create card is gone; the per-location address
	// form stays exactly as-is, outside the dialog (BA/Architect non-goal).
	for _, gone := range []string{`class="users-layout"`, `class="users-form"`} {
		if strings.Contains(body, gone) {
			t.Errorf("page still renders the old %q pattern", gone)
		}
	}
	if !strings.Contains(body, `action="/api/fiscal-register/locations/`) || !strings.Contains(body, `class="users-inline"`) {
		t.Errorf("per-location address form is missing or was converted (it must stay untouched, outside the dialog)")
	}
}

// ut-docs#8212: the register-without-entry reminder. The shop's own Mein
// ELSTER duty is stated as fact; nothing is sent anywhere.
func fiscalReminderGet(t *testing.T, mux *http.ServeMux, path string) string {
	t.Helper()
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, path, nil), manager)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", path, rec.Code)
	}
	return rec.Body.String()
}

func TestFiscalRegisterPage_ReminderListsRegisterWithoutEntryAndClearsOnCreate(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	seedActiveTaxDePlugin(t, d.Db)
	regID := createRegisterForFiscalTest(t, d, "Front Till")

	body := fiscalReminderGet(t, mux, "/fiscal-register")
	if !strings.Contains(body, `data-testid="fiscal-register-reminder"`) || !strings.Contains(body, "Front Till") {
		t.Fatalf("reminder naming the till missing: %s", body)
	}
	if !strings.Contains(body, `data-fiscal-register-prefill="`+regID+`"`) {
		t.Fatalf("prefill button missing on a primary till")
	}

	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	form := url.Values{
		"register_id": {regID}, "eas_software": {"AwesomePOS"}, "eas_serial": {"eas-1"},
		"tse_serial": {"tse-1"}, "tse_certification_id": {"cert-1"}, "tse_type": {"cloud-tse"},
		"acquired_on": {"2026-01-15"},
	}
	if rec := postForm(mux, "/api/fiscal-register", form, &manager); rec.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if body := fiscalReminderGet(t, mux, "/fiscal-register"); strings.Contains(body, `data-testid="fiscal-register-reminder"`) {
		t.Fatalf("reminder must be gone once an entry exists")
	}
}

func TestFiscalRegisterPage_ReminderAbsentWithoutProviderPlugin(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	createRegisterForFiscalTest(t, d, "Front Till")
	if body := fiscalReminderGet(t, mux, "/fiscal-register"); strings.Contains(body, `data-testid="fiscal-register-reminder"`) {
		t.Fatalf("no provider plugin: reminder must be absent")
	}
}

func TestFiscalRegisterPage_ReminderOnReplicaHasNoPrefill(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	seedActiveTaxDePlugin(t, d.Db)
	createRegisterForFiscalTest(t, d, "Front Till")
	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatal(err)
	}
	body := fiscalReminderGet(t, mux, "/fiscal-register")
	if !strings.Contains(body, `data-testid="fiscal-register-reminder"`) {
		t.Fatalf("replica still shows the notice")
	}
	if strings.Contains(body, `<button type="button" class="btn secondary" data-fiscal-register-prefill=`) {
		t.Fatalf("replica must not offer the prefill action")
	}
}
