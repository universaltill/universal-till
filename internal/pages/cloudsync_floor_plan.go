package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Tables and the floor plan from my. (ut-docs#3386, ADR-0054): the main till
// owns them, so an edit made in my. names what its editor saw and is refused
// when the till holds something newer. As on the till's own page an open order
// stops nothing, a table is turned off and never deleted, and no edit touches
// the guest token its printed QR code carries.

// tableRefusal is a refusal my. can say in the reader's language.
func tableRefusal(key string) error {
	return &cloudsync.ReasonError{Key: key, Message: httpx.T("en", key)}
}

// tableChangedRefusal is a refusal over a newer change on the till. The cloud
// reads the "changed since" it starts with (claims.DirectiveReasonCode).
func tableChangedRefusal(key, detail string) error {
	return &cloudsync.ReasonError{Key: key, Message: "changed since my. showed it: " + httpx.T("en", key) + detail}
}

// sameTableText compares two names as a person reads them: spaces around them
// and characters nobody can see are no change.
func sameTableText(a, b string) bool {
	seen := func(s string) string {
		return strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return -1
			}
			return r
		}, s))
	}
	return seen(a) == seen(b)
}

func sameTableDetails(a, b data.Table) bool {
	return sameTableText(a.Label, b.Label) && sameTableText(a.AreaZone, b.AreaZone) && a.SeatCount == b.SeatCount && a.Shape == b.Shape
}

// tableDetails reads label, area, seats and shape under a prefix ("" or
// "was_"); ok is false when one is absent or of the wrong kind.
func tableDetails(p cloudsync.ShopSetupPayload, prefix string) (t data.Table, ok bool) {
	label, ok1 := p.Str(prefix + "label")
	area, ok2 := p.Str(prefix + "area_zone")
	seats, ok3 := p.Int(prefix + "seat_count")
	shape, ok4 := p.Str(prefix + "shape")
	if !ok1 || !ok2 || !ok3 || !ok4 || label == nil || area == nil || seats == nil || shape == nil {
		return data.Table{}, false
	}
	return data.Table{Label: *label, AreaZone: *area, SeatCount: int(*seats), Shape: *shape}, true
}

// checkTableDetails is the till page's own rule for a table's fields. cur is
// the stored row: a name it already has is not judged again.
func checkTableDetails(t, cur data.Table) string {
	key := tableDetailsErrKey(t.Label, t.AreaZone, t.Shape, t.SeatCount)
	if key != "" {
		return key
	}
	for _, f := range [][2]string{{t.Label, cur.Label}, {t.AreaZone, cur.AreaZone}} {
		if f[0] == f[1] {
			continue
		}
		if _, err := data.CheckSingleLineName(f[0]); err != nil {
			return "tables.error.characters"
		}
	}
	return ""
}

// cloudSaveTable adds a table ({table_id, create: true, label, area_zone,
// seat_count, shape, pos_x, pos_y}; the cloud gives the id) or edits one
// ({table_id, label, …, was_label, …}, the was_ fields being what the editor
// saw). Both can arrive twice.
func cloudSaveTable(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	id := p.ID("table_id")
	if id == "" {
		return "", tableRefusal("tables.error.not_found")
	}
	if n, ok := p.Int("seat_count"); !ok || (n != nil && (*n < 0 || *n > tableMaxSeats)) {
		return "", tableRefusal("tables.error.seats")
	}
	next, ok := tableDetails(p, "")
	if !ok {
		return "", tableRefusal("tables.error.update")
	}
	repo := data.NewPOSRepo(d.Db)
	if create, ok := p.Bool("create"); !ok {
		return "", tableRefusal("tables.error.update")
	} else if create != nil && *create {
		if key := checkTableDetails(next, data.Table{}); key != "" {
			return "", tableRefusal(key)
		}
		x, okX := p.Int("pos_x")
		y, okY := p.Int("pos_y")
		if !okX || !okY || x == nil || y == nil {
			return "", tableRefusal("tables.error.create")
		}
		next.ID, next.PosX, next.PosY = id, int(*x), int(*y)
		created, err := repo.CreateTableWithID(ctx, next)
		if err != nil {
			return "", err
		}
		if !created {
			return "table " + next.Label + " is already there", nil
		}
		auditCloudDirective(ctx, d, "table", id, "table_create", nil)
		return "added table " + next.Label, nil
	}

	was, ok := tableDetails(p, "was_")
	if !ok {
		return "", tableRefusal("tables.error.update")
	}
	cur, found, err := repo.GetTable(ctx, id)
	if err != nil {
		return "", err
	}
	if !found {
		return "", tableRefusal("tables.error.not_found")
	}
	if sameTableText(next.Label, cur.Label) {
		next.Label = cur.Label
	}
	if sameTableText(next.AreaZone, cur.AreaZone) {
		next.AreaZone = cur.AreaZone
	}
	if key := checkTableDetails(next, cur); key != "" {
		return "", tableRefusal(key)
	}
	if sameTableDetails(cur, next) {
		return "table " + cur.Label + " already reads so", nil
	}
	if !sameTableDetails(cur, was) {
		return "", tableChangedRefusal("tables.error.changed_since", "")
	}
	written, err := repo.UpdateTableFrom(ctx, cur, next)
	if err != nil {
		return "", err
	}
	if !written {
		return "", tableChangedRefusal("tables.error.changed_since", "")
	}
	auditCloudDirective(ctx, d, "table", id, "table_update", nil)
	return "saved table " + next.Label, nil
}

// cloudSetTableEnabled turns a table off or on again: {table_id, enabled}.
func cloudSetTableEnabled(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	on, ok := p.Bool("enabled")
	if !ok || on == nil {
		return "", tableRefusal("tables.error.update")
	}
	repo := data.NewPOSRepo(d.Db)
	cur, found, err := repo.GetTable(ctx, p.ID("table_id"))
	if err != nil {
		return "", err
	}
	if !found {
		return "", tableRefusal("tables.error.not_found")
	}
	action, said := "table_deactivate", "table "+cur.Label+" is off"
	if *on {
		action, said = "table_activate", "table "+cur.Label+" is on"
	}
	if cur.Enabled == *on {
		return said, nil
	}
	if err := repo.SetTableEnabled(ctx, cur.ID, *on); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "table", cur.ID, action, nil)
	return said, nil
}

// tableMove is one entry of set_floor_plan's list; the was_ pair is where the
// editor saw the table.
type tableMove struct {
	ID   string `json:"id"`
	X    *int   `json:"x"`
	Y    *int   `json:"y"`
	WasX *int   `json:"was_x"`
	WasY *int   `json:"was_y"`
}

// cloudSetFloorPlan places tables: {tables}, a JSON list of tableMove in a
// string. Each table is its own small change: one that was moved on the till
// meanwhile stays there and is named in the refusal, the others move.
func cloudSetFloorPlan(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	var moves []tableMove
	if json.Unmarshal([]byte(p.ID("tables")), &moves) != nil || len(moves) == 0 {
		return "", tableRefusal("tables.error.update")
	}
	for _, m := range moves {
		if m.ID == "" || m.X == nil || m.Y == nil || m.WasX == nil || m.WasY == nil {
			return "", tableRefusal("tables.error.update")
		}
	}
	repo := data.NewPOSRepo(d.Db)
	var newer []string
	missing := false
	for _, m := range moves {
		cur, found, err := repo.GetTable(ctx, m.ID)
		if err != nil {
			return "", err
		}
		if !found {
			missing = true
			continue
		}
		x, y := data.ClampTablePosition(*m.X, *m.Y)
		if cur.PosX == x && cur.PosY == y {
			continue
		}
		moved := false
		if cur.PosX == *m.WasX && cur.PosY == *m.WasY {
			if moved, err = repo.MoveTableFrom(ctx, cur, x, y); err != nil {
				return "", err
			}
		}
		if !moved {
			newer = append(newer, cur.Label)
			continue
		}
		auditCloudDirective(ctx, d, "table", m.ID, "table_move", nil)
	}
	if len(newer) > 0 {
		return "", tableChangedRefusal("tables.error.moved_since", ": "+strings.Join(newer, ", "))
	}
	if missing {
		return "", tableRefusal("tables.error.not_found")
	}
	return fmt.Sprintf("placed %d tables", len(moves)), nil
}

// reportedTable is one table of the check-in's `floor_plan` (ut-docs#3386):
// the drawing only. Its guest token (guest_tables) and whether an order is
// open on it are not part of it.
type reportedTable struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	AreaZone  string `json:"area_zone"`
	SeatCount int    `json:"seat_count"`
	Shape     string `json:"shape"`
	PosX      int    `json:"pos_x"`
	PosY      int    `json:"pos_y"`
	Enabled   bool   `json:"enabled"`
}

// remoteFloorPlanReport is the check-in report of `floor_plan`: every table,
// the ones turned off too, in the editor's order (area, then name). No table
// is an empty list. nil on a read error: the cloud keeps the plan it has.
func remoteFloorPlanReport(ctx context.Context, d *common.Deps) any {
	tables, err := data.NewPOSRepo(d.Db).ListTables(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: floor plan not reported this check-in: %v", err)
		return nil
	}
	out := make([]reportedTable, 0, len(tables))
	for _, t := range tables {
		out = append(out, reportedTable{ID: t.ID, Label: t.Label, AreaZone: t.AreaZone, SeatCount: t.SeatCount,
			Shape: t.Shape, PosX: t.PosX, PosY: t.PosY, Enabled: t.Enabled})
	}
	return out
}
