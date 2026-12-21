package pages

import (
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// --- kitchen stations from my. (ADR-0255 Proposed, class 3b) ---

func kitchenStationsByName(t *testing.T, dp *common.Deps) map[string]data.KitchenStation {
	t.Helper()
	list, err := data.NewPOSRepo(dp.Db).ListKitchenStations(t.Context())
	if err != nil {
		t.Fatalf("list kitchen stations: %v", err)
	}
	out := make(map[string]data.KitchenStation, len(list))
	for _, s := range list {
		out[s.Name] = s
	}
	return out
}

func kitchenAuditCount(t *testing.T, dp *common.Deps, id, action string) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'kitchen_station' AND entity_id = ? AND action = ? AND actor_id = 'system'`,
		id, action).Scan(&n); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	return n
}

// A station that prints has no address yet, so it is created OFF; a
// display-only station is created on. A retried create is a no-op.
func TestCloudSaveKitchenStation_CreateSafeAndIdempotent(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()

	msg, err := cloudSaveKitchenStation(ctx, dp, "", " Grill ", "printer")
	if err != nil {
		t.Fatalf("create printer: %v", err)
	}
	if !strings.Contains(msg, "choose the printer on this till") {
		t.Fatalf("msg = %q", msg)
	}
	grill := kitchenStationsByName(t, dp)["Grill"]
	if grill.ID == "" || grill.Enabled || grill.DestinationType != "printer" || grill.PrinterAddress != "" {
		t.Fatalf("printing station must be created off with no address: %+v", grill)
	}
	if kitchenAuditCount(t, dp, grill.ID, "kitchen_station_create") != 1 {
		t.Fatal("create not audited under system")
	}

	if _, err := cloudSaveKitchenStation(ctx, dp, "", "Pass", "display"); err != nil {
		t.Fatalf("create display: %v", err)
	}
	if pass := kitchenStationsByName(t, dp)["Pass"]; !pass.Enabled || pass.DestinationType != "display" {
		t.Fatalf("display station must be created on: %+v", pass)
	}
	for _, dest := range []string{"both"} {
		if _, err := cloudSaveKitchenStation(ctx, dp, "", "Both", dest); err != nil {
			t.Fatal(err)
		}
		if st := kitchenStationsByName(t, dp)["Both"]; st.Enabled || st.DestinationType != "both" {
			t.Fatalf("both prints, so off: %+v", st)
		}
	}

	// Retry of the display create (enabled, same destination): no second row.
	before := len(kitchenStationsByName(t, dp))
	msg, err = cloudSaveKitchenStation(ctx, dp, "", "pass", "display")
	if err != nil || !strings.Contains(msg, "already exists") {
		t.Fatalf("retry: msg=%q err=%v", msg, err)
	}
	if len(kitchenStationsByName(t, dp)) != before {
		t.Fatal("retry added a row")
	}
}

func TestCloudSaveKitchenStation_RefusalsAndEdit(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	repo := data.NewPOSRepo(dp.Db)

	if _, err := cloudSaveKitchenStation(ctx, dp, "", "  ", "display"); err == nil || !strings.Contains(err.Error(), "Name is required") {
		t.Fatalf("blank name: %v", err)
	}
	if _, err := cloudSaveKitchenStation(ctx, dp, "", "Bad\nname", "display"); err == nil || !strings.Contains(err.Error(), "cannot be used") {
		t.Fatalf("multi-line name: %v", err)
	}
	if _, err := cloudSaveKitchenStation(ctx, dp, "", "Grill", "teapot"); err == nil {
		t.Fatal("bad destination must be refused")
	}
	if len(kitchenStationsByName(t, dp)) != 0 {
		t.Fatal("refusals must not write")
	}

	// A retired station keeps its name: creating it again is refused.
	old, _ := repo.CreateKitchenStation(ctx, "Old", "display", "")
	if err := repo.SetKitchenStationEnabled(ctx, old, false); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSaveKitchenStation(ctx, dp, "", "OLD", "display"); err == nil || !strings.Contains(err.Error(), "already has this name") {
		t.Fatalf("name of a turned-off station: %v", err)
	}
	// Same name, other destination, enabled: also a clash, not a no-op.
	live, _ := repo.CreateKitchenStation(ctx, "Live", "display", "")
	if _, err := cloudSaveKitchenStation(ctx, dp, "", "Live", "printer"); err == nil {
		t.Fatal("same name with another destination must be refused")
	}

	// Edit: unknown id names it; rename onto another station refused.
	if _, err := cloudSaveKitchenStation(ctx, dp, "no-such", "X", "display"); err == nil || !strings.Contains(err.Error(), "no-such") {
		t.Fatalf("unknown id: %v", err)
	}
	if _, err := cloudSaveKitchenStation(ctx, dp, live, "old", "display"); err == nil {
		t.Fatal("rename onto another station must be refused")
	}
	// Unchanged: no-op, no audit.
	if msg, err := cloudSaveKitchenStation(ctx, dp, live, "Live", "display"); err != nil || !strings.Contains(msg, "unchanged") {
		t.Fatalf("unchanged: %q %v", msg, err)
	}
	if kitchenAuditCount(t, dp, live, "kitchen_station_update") != 0 {
		t.Fatal("unchanged edit must not audit")
	}
	// Switching an ENABLED station with no address to print is refused.
	if _, err := cloudSaveKitchenStation(ctx, dp, live, "Live", "both"); err == nil || !strings.Contains(err.Error(), "printer on the till first") {
		t.Fatalf("print without address: %v", err)
	}
	if st, _, _ := repo.GetKitchenStation(ctx, live); st.DestinationType != "display" {
		t.Fatalf("refused edit wrote: %+v", st)
	}
	// With an address on the till it is allowed, and the address is kept.
	if err := repo.SetKitchenStationPrinterAddress(ctx, live, "192.168.1.60:9100"); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSaveKitchenStation(ctx, dp, live, "Live 2", "both"); err != nil {
		t.Fatalf("edit: %v", err)
	}
	st, _, _ := repo.GetKitchenStation(ctx, live)
	if st.Name != "Live 2" || st.DestinationType != "both" || st.PrinterAddress != "192.168.1.60:9100" || !st.Enabled {
		t.Fatalf("after edit: %+v", st)
	}
	if kitchenAuditCount(t, dp, live, "kitchen_station_update") != 1 {
		t.Fatal("edit not audited")
	}
	// A turned-off printing station without address may be renamed.
	if _, err := cloudSaveKitchenStation(ctx, dp, old, "Old 2", "both"); err != nil {
		t.Fatalf("edit of an off station: %v", err)
	}
}

func TestCloudSetKitchenStationEnabled(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	repo := data.NewPOSRepo(dp.Db)
	disp, _ := repo.CreateKitchenStation(ctx, "Screen", "display", "")
	prn, _ := repo.CreateKitchenStation(ctx, "Printer", "printer", "")

	// Turn off is always allowed, twice is a no-op with one audit row.
	if _, err := cloudSetKitchenStationEnabled(ctx, dp, prn, false); err != nil {
		t.Fatalf("off: %v", err)
	}
	if msg, err := cloudSetKitchenStationEnabled(ctx, dp, prn, false); err != nil || !strings.Contains(msg, "already off") {
		t.Fatalf("off again: %q %v", msg, err)
	}
	if kitchenAuditCount(t, dp, prn, "kitchen_station_deactivate") != 1 {
		t.Fatal("deactivate must audit exactly once")
	}
	// Turning a printing station without an address on is refused.
	if _, err := cloudSetKitchenStationEnabled(ctx, dp, prn, true); err == nil || !strings.Contains(err.Error(), "printer on the till first") {
		t.Fatalf("on without address: %v", err)
	}
	if st, _, _ := repo.GetKitchenStation(ctx, prn); st.Enabled {
		t.Fatal("refused turn-on wrote")
	}
	if err := repo.SetKitchenStationPrinterAddress(ctx, prn, "192.168.1.70:9100"); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetKitchenStationEnabled(ctx, dp, prn, true); err != nil {
		t.Fatalf("on with address: %v", err)
	}
	// A display station needs no address; unknown id names the id.
	if _, err := cloudSetKitchenStationEnabled(ctx, dp, disp, false); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetKitchenStationEnabled(ctx, dp, disp, true); err != nil {
		t.Fatalf("display on: %v", err)
	}
	if _, err := cloudSetKitchenStationEnabled(ctx, dp, "ghost", true); err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("unknown id: %v", err)
	}
	// Never a hard delete: routing rows stay when a station is turned off.
	cat, err := data.NewCatalogRepo(dp.Db).CreateCategoryWithColor(ctx, "Food", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCategoryStationRoutes(ctx, cat, []string{disp}); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetKitchenStationEnabled(ctx, dp, disp, false); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := dp.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM category_station_routes WHERE station_id = ?`, disp).Scan(&n); err != nil || n != 1 {
		t.Fatalf("routing rows after turning off = %d (err %v), want 1", n, err)
	}
}

// Every write is refused on a satellite (kitchen_stations syncs primary-wins).
func TestCloudKitchenStationHooks_RefusedOnSatellite(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	id, _ := data.NewPOSRepo(dp.Db).CreateKitchenStation(ctx, "Screen", "display", "")
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSaveKitchenStation(ctx, dp, "", "Shed", "display"); err == nil {
		t.Error("create on a satellite must be refused")
	}
	if _, err := cloudSaveKitchenStation(ctx, dp, id, "Renamed", "display"); err == nil {
		t.Error("edit on a satellite must be refused")
	}
	if _, err := cloudSetKitchenStationEnabled(ctx, dp, id, false); err == nil {
		t.Error("turn off on a satellite must be refused")
	}
	if len(kitchenStationsByName(t, dp)) != 1 {
		t.Fatal("a satellite must not write")
	}
}

func TestBuildCloudHooks_WiresKitchenStations(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	hooks := buildCloudHooks(dp, nil)
	if hooks.SaveKitchenStation == nil || hooks.SetKitchenStationEnabled == nil {
		t.Fatal("kitchen station hooks not wired")
	}
	if _, err := hooks.SaveKitchenStation(t.Context(), "", "Wired", "display"); err != nil {
		t.Fatalf("wired save: %v", err)
	}
	if _, ok := kitchenStationsByName(t, dp)["Wired"]; !ok {
		t.Fatal("wired save wrote nothing")
	}
}
