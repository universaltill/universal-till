package data

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/money"
)

// Owner decision 2026-12-20: removing a basket line as comp or waste takes
// the item out of stock; void (an entry mistake) does not.

func seedShrinkStock(t *testing.T, dbx *posTestDB, itemID string, qty float64) {
	t.Helper()
	seedShrinkageItem(t, dbx, itemID, "SKU-"+itemID, "Item "+itemID)
	if _, err := dbx.d.DB.Exec(`INSERT INTO inventory(id,item_id,variant_id,location_id,quantity,updated_at) VALUES(?,?,NULL,'loc1',?,datetime('now'))`, "inv-"+itemID, itemID, qty); err != nil {
		t.Fatalf("seed inventory: %v", err)
	}
}

func shrinkInput(reason, itemID string, qty float64, eventID string) ShrinkageRemoval {
	return ShrinkageRemoval{
		ReasonCategory: reason, ItemID: itemID, ItemName: "Item " + itemID, SKU: "SKU-" + itemID,
		Quantity: qty, UnitPrice: money.FromMinor(100), ExtendedValue: money.FromMinor(int64(qty * 100)),
		ActorID: "user1", RegisterID: "reg1", CreatedAt: time.Now().UTC().Format(time.RFC3339), EventID: eventID,
		LocationID: "loc1", AllowNegative: true,
	}
}

func invQty(t *testing.T, dbx *posTestDB, where string, arg any) float64 {
	t.Helper()
	var q float64
	if err := dbx.d.DB.QueryRow(`SELECT quantity FROM inventory WHERE `+where, arg).Scan(&q); err != nil {
		t.Fatalf("read inventory: %v", err)
	}
	return q
}

func shrinkCount(t *testing.T, dbx *posTestDB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := dbx.d.DB.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", q, err)
	}
	return n
}

func TestRecordShrinkageRemoval_CompAndWasteDecrementStock(t *testing.T) {
	for _, reason := range []string{"comp", "waste"} {
		t.Run(reason, func(t *testing.T) {
			dbx := newPOSLifecycleTestDB(t)
			seedShrinkStock(t, dbx, "itm1", 10)
			if err := dbx.repo.RecordShrinkageRemoval(context.Background(), shrinkInput(reason, "itm1", 3, "evt1")); err != nil {
				t.Fatalf("RecordShrinkageRemoval: %v", err)
			}
			if got := invQty(t, dbx, `item_id = ?`, "itm1"); got != 7 {
				t.Fatalf("stock = %v, want 7", got)
			}
			var typ string
			var q float64
			var link string
			if err := dbx.d.DB.QueryRow(`SELECT type, quantity, shrinkage_event_id FROM stock_movements WHERE item_id='itm1'`).Scan(&typ, &q, &link); err != nil {
				t.Fatalf("movement row: %v", err)
			}
			if typ != reason || q != -3 || link != "evt1" {
				t.Fatalf("movement = %s %v link %s", typ, q, link)
			}
			if n := shrinkCount(t, dbx, `SELECT COUNT(*) FROM shrinkage_events`); n != 1 {
				t.Fatalf("%d events", n)
			}
		})
	}
}

func TestRecordShrinkageRemoval_VoidDoesNotMoveStock(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	seedShrinkStock(t, dbx, "itm1", 10)
	if err := dbx.repo.RecordShrinkageRemoval(context.Background(), shrinkInput("void", "itm1", 3, "evt1")); err != nil {
		t.Fatal(err)
	}
	if got := invQty(t, dbx, `item_id = ?`, "itm1"); got != 10 {
		t.Fatalf("void moved stock: %v", got)
	}
	if n := shrinkCount(t, dbx, `SELECT COUNT(*) FROM stock_movements`); n != 0 {
		t.Fatalf("%d movements for a void", n)
	}
	if n := shrinkCount(t, dbx, `SELECT COUNT(*) FROM shrinkage_events`); n != 1 {
		t.Fatalf("%d events, want 1", n)
	}
}

func TestRecordShrinkageRemoval_UntrackedItemOnlyLogsEvent(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	seedShrinkStock(t, dbx, "itm1", 10)
	if _, err := dbx.d.DB.Exec(`UPDATE items SET stock_untracked = 1 WHERE id='itm1'`); err != nil {
		t.Fatal(err)
	}
	if err := dbx.repo.RecordShrinkageRemoval(context.Background(), shrinkInput("waste", "itm1", 2, "evt1")); err != nil {
		t.Fatal(err)
	}
	if n := shrinkCount(t, dbx, `SELECT COUNT(*) FROM stock_movements`); n != 0 {
		t.Fatalf("%d movements for an untracked item", n)
	}
	if got := invQty(t, dbx, `item_id = ?`, "itm1"); got != 10 {
		t.Fatalf("stock changed: %v", got)
	}
	if n := shrinkCount(t, dbx, `SELECT COUNT(*) FROM shrinkage_events`); n != 1 {
		t.Fatalf("event not logged")
	}
}

func TestRecordShrinkageRemoval_AdHocLineHasNoStock(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	in := shrinkInput("comp", "", 1, "evt1")
	if err := dbx.repo.RecordShrinkageRemoval(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if n := shrinkCount(t, dbx, `SELECT COUNT(*) FROM stock_movements`); n != 0 {
		t.Fatalf("%d movements", n)
	}
}

func TestRecordShrinkageRemoval_VariantLineMovesVariantStockOnly(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	seedShrinkStock(t, dbx, "itm1", 10)
	if _, err := dbx.d.DB.Exec(`INSERT INTO item_variants(id,item_id,sku,name,price) VALUES('var1','itm1','V1','Large',150)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dbx.d.DB.Exec(`INSERT INTO inventory(id,item_id,variant_id,location_id,quantity,updated_at) VALUES('inv-v1',NULL,'var1','loc1',5,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	in := shrinkInput("waste", "itm1", 2, "evt1")
	in.VariantID = "var1" // a variant barcode scan carries both ids; the sale path keeps the variant
	if err := dbx.repo.RecordShrinkageRemoval(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if got := invQty(t, dbx, `variant_id = ?`, "var1"); got != 3 {
		t.Fatalf("variant stock = %v, want 3", got)
	}
	if got := invQty(t, dbx, `item_id = ?`, "itm1"); got != 10 {
		t.Fatalf("parent stock moved: %v", got)
	}
}

func TestRecordShrinkageRemoval_DoubleSubmitMovesStockOnce(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	seedShrinkStock(t, dbx, "itm1", 10)
	in := shrinkInput("comp", "itm1", 3, "evt1")
	for i := 0; i < 2; i++ {
		if err := dbx.repo.RecordShrinkageRemoval(context.Background(), in); err != nil {
			t.Fatalf("submit %d: %v", i, err)
		}
	}
	if got := invQty(t, dbx, `item_id = ?`, "itm1"); got != 7 {
		t.Fatalf("stock = %v, want 7 (one movement)", got)
	}
	if n := shrinkCount(t, dbx, `SELECT COUNT(*) FROM stock_movements WHERE shrinkage_event_id='evt1'`); n != 1 {
		t.Fatalf("%d movements for one event", n)
	}
	if n := shrinkCount(t, dbx, `SELECT COUNT(*) FROM shrinkage_events`); n != 1 {
		t.Fatalf("%d events", n)
	}
}

func TestRecordShrinkageRemoval_MovementUniquePerEvent(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	seedShrinkStock(t, dbx, "itm1", 10)
	ins := func() error {
		_, err := dbx.d.DB.Exec(`INSERT INTO stock_movements(id,item_id,location_id,type,quantity,created_at,shrinkage_event_id) VALUES(lower(hex(randomblob(8))),'itm1','loc1','comp',-1,datetime('now'),'dup')`)
		return err
	}
	if err := ins(); err != nil {
		t.Fatal(err)
	}
	if err := ins(); err == nil {
		t.Fatal("second movement for the same shrinkage event must be refused by a unique key")
	}
}

func TestRecordShrinkageRemoval_RollsBackTogether(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	seedShrinkStock(t, dbx, "itm1", 10)
	if _, err := dbx.d.DB.Exec(`CREATE TRIGGER boom BEFORE INSERT ON stock_movements BEGIN SELECT RAISE(ABORT,'boom'); END`); err != nil {
		t.Fatal(err)
	}
	if err := dbx.repo.RecordShrinkageRemoval(context.Background(), shrinkInput("waste", "itm1", 3, "evt1")); err == nil {
		t.Fatal("expected the failing movement to fail the removal record")
	}
	if n := shrinkCount(t, dbx, `SELECT COUNT(*) FROM shrinkage_events`); n != 0 {
		t.Fatalf("event survived a failed movement: %d", n)
	}
	if got := invQty(t, dbx, `item_id = ?`, "itm1"); got != 10 {
		t.Fatalf("stock = %v", got)
	}
}

func TestRecordShrinkageRemoval_NegativeStockRules(t *testing.T) {
	t.Run("allowed goes negative like a sale", func(t *testing.T) {
		dbx := newPOSLifecycleTestDB(t)
		seedShrinkStock(t, dbx, "itm1", 1)
		if err := dbx.repo.RecordShrinkageRemoval(context.Background(), shrinkInput("waste", "itm1", 3, "evt1")); err != nil {
			t.Fatal(err)
		}
		if got := invQty(t, dbx, `item_id = ?`, "itm1"); got != -2 {
			t.Fatalf("stock = %v, want -2", got)
		}
	})
	t.Run("forbidden clamps at zero and never blocks the removal", func(t *testing.T) {
		dbx := newPOSLifecycleTestDB(t)
		seedShrinkStock(t, dbx, "itm1", 1)
		in := shrinkInput("waste", "itm1", 3, "evt1")
		in.AllowNegative = false
		if err := dbx.repo.RecordShrinkageRemoval(context.Background(), in); err != nil {
			t.Fatalf("must not block: %v", err)
		}
		if got := invQty(t, dbx, `item_id = ?`, "itm1"); got != 0 {
			t.Fatalf("stock = %v, want 0", got)
		}
		if n := shrinkCount(t, dbx, `SELECT COUNT(*) FROM shrinkage_events`); n != 1 {
			t.Fatal("event must still be logged")
		}
	})
}

// Review 2026-12-20 N3: the movement's audit row says why stock moved.
func TestRecordShrinkageRemoval_MovementAuditNamesReason(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	seedShrinkStock(t, dbx, "itm1", 10)
	if err := dbx.repo.RecordShrinkageRemoval(context.Background(), shrinkInput("comp", "itm1", 1, "evt-audit")); err != nil {
		t.Fatal(err)
	}
	var payload string
	if err := dbx.d.DB.QueryRow(`SELECT a.data_json FROM audit_log a JOIN stock_movements sm ON sm.id = a.entity_id WHERE sm.shrinkage_event_id = 'evt-audit'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, `"reason":"basket line removed as comp`) {
		t.Fatalf("audit payload %s names no reason", payload)
	}
}

// Review 2026-12-20 S4: a weighed line takes out exactly its weight.
func TestRecordShrinkageRemoval_WeighedQuantity(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	seedShrinkStock(t, dbx, "itm1", 10)
	if err := dbx.repo.RecordShrinkageRemoval(context.Background(), shrinkInput("waste", "itm1", 0.35, "evt-kg")); err != nil {
		t.Fatal(err)
	}
	if got := invQty(t, dbx, `item_id = ?`, "itm1"); math.Abs(got-9.65) > 1e-9 {
		t.Fatalf("stock = %v, want 9.65", got)
	}
}
