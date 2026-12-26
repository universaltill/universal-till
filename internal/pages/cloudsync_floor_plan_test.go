package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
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
