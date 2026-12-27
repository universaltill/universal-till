package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The floor plan for my. (ut-docs#3386): every table, also the ones turned
// off, with where it stands on the canvas, and never its guest token.
func TestRemoteFloorPlanReport(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	ctx := context.Background()
	repo := data.NewPOSRepo(d.Db)

	// No table yet is an empty list, not a missing key: the cloud then knows
	// this till reports its plan.
	if raw, _ := json.Marshal(remoteFloorPlanReport(ctx, d)); string(raw) != "[]" {
		t.Fatalf("no tables = %s, want []", raw)
	}

	id, err := repo.CreateTable(ctx, "Table 1", "Terrace", 4, "round", 200, 990)
	if err != nil {
		t.Fatal(err)
	}
	off, err := repo.CreateTable(ctx, "Table 2", "", 0, "rect", 500, 500)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetTableEnabled(ctx, off, false); err != nil {
		t.Fatal(err)
	}
	// An order on a table is the till's own business.
	if _, err := repo.ClaimTable(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.GuestTables(ctx, 10); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(remoteFloorPlanReport(ctx, d))
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`[{"id":%q,"label":"Table 2","area_zone":"","seat_count":0,"shape":"rect","pos_x":500,"pos_y":500,"enabled":false},`+
		`{"id":%q,"label":"Table 1","area_zone":"Terrace","seat_count":4,"shape":"round","pos_x":200,"pos_y":935,"enabled":true}]`, off, id)
	if string(raw) != want {
		t.Fatalf("report =\n%s\nwant\n%s", raw, want)
	}
	if strings.Contains(string(raw), "token") {
		t.Fatal("the guest token left the till in the floor plan")
	}
}

// A read error leaves the key out, so the cloud keeps the plan it has.
func TestRemoteFloorPlanReport_ReadErrorKeepsTheCloudsCopy(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	if _, err := d.Db.Exec(`DROP TABLE table_claims`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Db.Exec(`ALTER TABLE tables RENAME TO tables_gone`); err != nil {
		t.Fatal(err)
	}
	if got := remoteFloorPlanReport(context.Background(), d); got != nil {
		t.Fatalf("report on a read error = %v, want nil", got)
	}
}

func seedTable(t *testing.T, d *common.Deps, label string, x, y int) string {
	t.Helper()
	id, err := data.NewPOSRepo(d.Db).CreateTable(context.Background(), label, "Terrace", 4, "round", x, y)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func tableNow(t *testing.T, d *common.Deps, id string) data.Table {
	t.Helper()
	got, ok, err := data.NewPOSRepo(d.Db).GetTable(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("table %s: found %v, %v", id, ok, err)
	}
	return got
}

func guestToken(t *testing.T, d *common.Deps, id string) string {
	t.Helper()
	var tok string
	if err := d.Db.QueryRow(`SELECT COALESCE(guest_token, '') FROM tables WHERE id = ?`, id).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	return tok
}

// wantRefusal checks a refusal's text key and that the message is no bare key.
func wantRefusal(t *testing.T, name string, err error, key string) {
	t.Helper()
	var re *cloudsync.ReasonError
	if !errors.As(err, &re) || re.Key != key || re.Message == "" || strings.Contains(re.Message, "tables.error") {
		t.Errorf("%s: %#v, want key %s", name, err, key)
	}
}

func saveTable(d *common.Deps, over cloudsync.ShopSetupPayload) error {
	p := cloudsync.ShopSetupPayload{
		"label": "Table 1", "area_zone": "Terrace", "seat_count": float64(4), "shape": "round",
		"was_label": "Table 1", "was_area_zone": "Terrace", "was_seat_count": float64(4), "was_shape": "round",
	}
	for k, v := range over {
		if v == nil {
			delete(p, k)
			continue
		}
		p[k] = v
	}
	_, err := cloudSaveTable(context.Background(), d, p)
	return err
}

// A table added in my. has the id the cloud gave it, so the page can work on
// with it before the till has answered, and a message that arrives twice adds
// one table.
func TestCloudSaveTable_AddsOnce(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	const id = "0f8b5a0e-4d63-4a39-9d6b-7a1c2f3e4d5c"
	add := cloudsync.ShopSetupPayload{"table_id": id, "create": true, "label": " Table 9 ", "seat_count": float64(2), "shape": "rect", "pos_x": float64(20), "pos_y": float64(400)}
	for i := range 2 {
		if err := saveTable(d, add); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
	}
	all, err := data.NewPOSRepo(d.Db).ListTables(context.Background())
	if err != nil || len(all) != 1 {
		t.Fatalf("tables = %v, %v", all, err)
	}
	got := all[0]
	if got.ID != id || got.Label != "Table 9" || got.SeatCount != 2 || got.Shape != "rect" || got.PosX != data.TableEdgeInset || got.PosY != 400 || !got.Enabled {
		t.Errorf("table = %+v", got)
	}
	if guestToken(t, d, id) == "" {
		t.Error("a table added from my. has no code for its guests")
	}
	// A redelivered add never undoes what the till changed since.
	if err := data.NewPOSRepo(d.Db).UpdateTable(context.Background(), id, "Corner", "", 2, "rect"); err != nil {
		t.Fatal(err)
	}
	if err := saveTable(d, add); err != nil {
		t.Fatal(err)
	}
	if got := tableNow(t, d, id); got.Label != "Corner" {
		t.Errorf("the redelivered add renamed the table to %q", got.Label)
	}
}

func TestCloudSaveTable_EditKeepsPlaceAndCode(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	id := seedTable(t, d, "Table 1", 200, 300)
	tok := guestToken(t, d, id)
	if err := saveTable(d, cloudsync.ShopSetupPayload{"table_id": id, "label": "Window 1", "area_zone": "", "seat_count": float64(6), "shape": "rect"}); err != nil {
		t.Fatal(err)
	}
	got := tableNow(t, d, id)
	if got.Label != "Window 1" || got.AreaZone != "" || got.SeatCount != 6 || got.Shape != "rect" || got.PosX != 200 || got.PosY != 300 {
		t.Errorf("table = %+v", got)
	}
	if guestToken(t, d, id) != tok {
		t.Error("an edit changed the table's code: every printed card would stop working")
	}
	// The same message again: already done, not a conflict.
	if err := saveTable(d, cloudsync.ShopSetupPayload{"table_id": id, "label": "Window 1", "area_zone": "", "seat_count": float64(6), "shape": "rect"}); err != nil {
		t.Errorf("redelivered: %v", err)
	}
}

// Two people edit: the till's newer value stays, and my. is told.
func TestCloudSaveTable_RefusesOverANewerChange(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	id := seedTable(t, d, "Table 1", 200, 300)
	if err := data.NewPOSRepo(d.Db).UpdateTable(context.Background(), id, "Table 1", "Terrace", 8, "round"); err != nil {
		t.Fatal(err)
	}
	err := saveTable(d, cloudsync.ShopSetupPayload{"table_id": id, "label": "Window 1"})
	wantRefusal(t, "changed", err, "tables.error.changed_since")
	// The cloud reads this start as changed_since (claims.DirectiveReasonCode).
	if err == nil || !strings.HasPrefix(err.Error(), "changed since") {
		t.Errorf("message = %v", err)
	}
	if got := tableNow(t, d, id); got.Label != "Table 1" || got.SeatCount != 8 {
		t.Errorf("the refused edit wrote: %+v", got)
	}
	// Moving it on the till is no reason to refuse a new name.
	if err := data.NewPOSRepo(d.Db).SetTablePosition(context.Background(), id, 700, 700); err != nil {
		t.Fatal(err)
	}
	if err := saveTable(d, cloudsync.ShopSetupPayload{"table_id": id, "label": "Window 1", "was_seat_count": float64(8)}); err != nil {
		t.Error(err)
	}
}

// The cloud drops characters nobody can see from a name; such a name must
// still be editable from there.
func TestCloudSaveTable_InvisibleCharactersAreNoConflict(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	id := seedTable(t, d, "Table\u200b 1", 200, 300)
	if err := saveTable(d, cloudsync.ShopSetupPayload{"table_id": id, "label": "Window 1"}); err != nil {
		t.Fatal(err)
	}
}

func TestCloudSaveTable_RefusesBadValues(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	id := seedTable(t, d, "Table 1", 200, 300)
	for name, c := range map[string]struct {
		over cloudsync.ShopSetupPayload
		key  string
	}{
		"no name":         {cloudsync.ShopSetupPayload{"label": "  "}, "tables.error.required"},
		"name too long":   {cloudsync.ShopSetupPayload{"label": strings.Repeat("ä", 33)}, "tables.error.too_long"},
		"area too long":   {cloudsync.ShopSetupPayload{"area_zone": strings.Repeat("x", 65)}, "tables.error.too_long"},
		"name with break": {cloudsync.ShopSetupPayload{"label": "a\nb"}, "tables.error.characters"},
		"shape":           {cloudsync.ShopSetupPayload{"shape": "star"}, "tables.error.shape"},
		"seats":           {cloudsync.ShopSetupPayload{"seat_count": float64(1000)}, "tables.error.seats"},
		"seats not whole": {cloudsync.ShopSetupPayload{"seat_count": 2.5}, "tables.error.seats"},
		"unknown table":   {cloudsync.ShopSetupPayload{"table_id": "nope"}, "tables.error.not_found"},
		// A missing old value would overwrite blindly.
		"no old name": {cloudsync.ShopSetupPayload{"was_label": nil}, "tables.error.update"},
	} {
		p := cloudsync.ShopSetupPayload{"table_id": id}
		for k, v := range c.over {
			p[k] = v
		}
		wantRefusal(t, name, saveTable(d, p), c.key)
	}
	if got := tableNow(t, d, id); got.Label != "Table 1" {
		t.Errorf("a refused edit wrote: %+v", got)
	}
	if all, _ := data.NewPOSRepo(d.Db).ListTables(context.Background()); len(all) != 1 {
		t.Errorf("tables = %v", all)
	}
}

// The till's own rule: an open order does not stop a table from being turned
// off, moved or renamed, and the order keeps its table.
func TestCloudTables_WithAnOpenOrder(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	ctx := context.Background()
	repo := data.NewPOSRepo(d.Db)
	id := seedTable(t, d, "Table 1", 200, 300)
	if _, err := repo.ClaimTable(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetFloorPlan(ctx, d, cloudsync.ShopSetupPayload{"tables": `[{"id":"` + id + `","x":600,"y":600,"was_x":200,"was_y":300}]`}); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{false, false, true} {
		if _, err := cloudSetTableEnabled(ctx, d, cloudsync.ShopSetupPayload{"table_id": id, "enabled": on}); err != nil {
			t.Fatal(err)
		}
		if got := tableNow(t, d, id); got.Enabled != on || got.PosX != 600 {
			t.Errorf("table = %+v, want enabled %v", got, on)
		}
		if free, err := repo.IsTableFree(ctx, id, ""); err != nil || free {
			t.Errorf("the order lost its table: free %v, %v", free, err)
		}
	}
	_, err := cloudSetTableEnabled(ctx, d, cloudsync.ShopSetupPayload{"table_id": "nope", "enabled": true})
	wantRefusal(t, "unknown", err, "tables.error.not_found")
	if _, err := cloudSetTableEnabled(ctx, d, cloudsync.ShopSetupPayload{"table_id": id}); err == nil {
		t.Error("no enabled was read as off")
	}
}

// Many tables in one message: each one that still stands where my. saw it
// moves; one moved on the till meanwhile stays, and the answer names it.
func TestCloudSetFloorPlan(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	ctx := context.Background()
	a, b, c := seedTable(t, d, "Table 1", 200, 300), seedTable(t, d, "Table 2", 500, 500), seedTable(t, d, "Table 3", 800, 800)
	tok := guestToken(t, d, a)
	if err := data.NewPOSRepo(d.Db).SetTablePosition(ctx, b, 510, 500); err != nil {
		t.Fatal(err)
	}
	move := func(list string) error {
		_, err := cloudSetFloorPlan(ctx, d, cloudsync.ShopSetupPayload{"tables": list})
		return err
	}
	list := `[{"id":"` + a + `","x":5,"y":310,"was_x":200,"was_y":300},{"id":"` + b + `","x":100,"y":100,"was_x":500,"was_y":500},{"id":"` + c + `","x":700,"y":700,"was_x":800,"was_y":800}]`
	err := move(list)
	wantRefusal(t, "moved since", err, "tables.error.moved_since")
	if err == nil || !strings.HasPrefix(err.Error(), "changed since") || !strings.Contains(err.Error(), "Table 2") || strings.Contains(err.Error(), "Table 1") {
		t.Errorf("message = %v", err)
	}
	if got := tableNow(t, d, a); got.PosX != data.TableEdgeInset || got.PosY != 310 {
		t.Errorf("Table 1 = %+v", got)
	}
	if got := tableNow(t, d, b); got.PosX != 510 {
		t.Errorf("the till's newer place was overwritten: %+v", got)
	}
	if got := tableNow(t, d, c); got.PosX != 700 {
		t.Errorf("Table 3 = %+v", got)
	}
	if guestToken(t, d, a) != tok {
		t.Error("a move changed the table's code")
	}
	// Redelivered without the one that changed: already there, no conflict.
	if err := move(`[{"id":"` + a + `","x":5,"y":310,"was_x":200,"was_y":300}]`); err != nil {
		t.Errorf("redelivered: %v", err)
	}
	wantRefusal(t, "unknown table", move(`[{"id":"nope","x":1,"y":1,"was_x":1,"was_y":1}]`), "tables.error.not_found")
	for _, bad := range []string{``, `{}`, `[]`, `[{"id":"` + a + `","x":1}]`, `[{"id":"` + a + `","x":1.5,"y":1,"was_x":1,"was_y":1}]`} {
		if move(bad) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// On a till that follows a main till a local write would be undone by the
// next pull.
func TestCloudTables_OnlyOnTheMainTill(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	id := seedTable(t, d, "Table 1", 200, 300)
	if err := d.Settings.Set(context.Background(), "sync.primary_url", "http://192.0.2.1:8080"); err != nil {
		t.Fatal(err)
	}
	err := saveTable(d, cloudsync.ShopSetupPayload{"table_id": id, "label": "Window 1"})
	if err == nil || !strings.HasPrefix(err.Error(), "this data is primary-wins synced") {
		t.Errorf("err = %v", err)
	}
}
