package pages

import (
	"context"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
)

// ut-docs#4947, review 2026-12-24 N4: an order partly refunded before anyone
// accepted it stays pinned. Accepted in my., or shipped at the channel, it
// must leave the strip. The order message carries only the status, which stays
// partly refunded: what tells the till is a newer revision whose refund total
// did not move (a further refund moves it). All data is invented.
func TestOnlineOrderAlert_APartlyRefundedOrderHandledElsewhereLeaves(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	e.alertOn()
	o, _ := decodeFixtureForHook(t)
	in := o.ChannelOrderInput
	in.ExternalOrderID, in.OrderNumber, in.LocationID = "W9", "#W9", "loc_main"
	in.Lines[0].CloudItemID, in.Lines[0].SKU = "co-itm", "CO-1"
	repo := data.NewChannelOrdersRepo(e.d.Db)
	apply := func(rev int64, status string, refunded int64) string {
		t.Helper()
		in.Revision, in.Status, in.RefundTotal = rev, status, money.FromMinor(refunded)
		in.DirectiveID = "dir-W9-" + string(rune('0'+rev))
		res, err := repo.Apply(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		return res.OrderID
	}
	pinned := func() bool { return strings.Contains(e.strip(manager), alertMark) }
	apply(1, "new", 0)
	apply(2, "partially_refunded", 100)
	if !pinned() {
		t.Fatal("setup: the partly refunded order nobody accepted is not pinned")
	}
	apply(3, "partially_refunded", 250) // a second refund: still nobody accepted it
	if !pinned() {
		t.Fatal("a further refund unpinned the order")
	}
	apply(4, "partially_refunded", 250) // accepted in my.: a new revision, the same refund
	if pinned() {
		t.Fatal("accepted in my. (a new revision, the refund unchanged), yet still pinned on the till")
	}
	apply(5, "partially_refunded", 300)
	if pinned() {
		t.Fatal("a refund after the accept pinned the order again")
	}
}

// review 2026-12-24 (low): the till's own accept of a delivery order never
// moves its rank by the web shop rule; delivery has its own steps.
func TestOnlineOrderAlert_AnAnswerLeavesADeliveryOrdersRank(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	id := e.order("D1", "new", 0)
	if _, err := e.d.Db.Exec(`UPDATE channel_orders SET status='partially_refunded', order_kind='delivery' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Db.Exec(`INSERT INTO channel_order_actions (action_id, order_id, connection_id, external_order_id, action, state, created_at, base_revision)
SELECT 'act-d1', id, connection_id, external_order_id, 'accept', 'pending', '2026-12-24T10:00:00Z', revision FROM channel_orders WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if err := data.NewChannelOrderActionsRepo(e.d.Db).AnswerApplied(context.Background(), "act-d1", 2, ""); err != nil {
		t.Fatal(err)
	}
	var rank int
	if err := e.d.Db.QueryRow(`SELECT fulfilment_rank FROM channel_orders WHERE id=?`, id).Scan(&rank); err != nil {
		t.Fatal(err)
	}
	if rank != 0 {
		t.Fatalf("a delivery order's rank moved to %d by the web shop rule", rank)
	}
}
