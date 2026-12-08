package data

import (
	"context"
	"testing"
)

// ut-docs#7486 (T3): the reads the till's delivery strip and board need on
// top of ListDelivery.

func applyDeliveryUI(t *testing.T, repo *ChannelOrdersRepo, ext, acceptBy, note, lineNote string) string {
	t.Helper()
	in := sampleDeliveryOrder()
	in.ExternalOrderID, in.OrderNumber, in.DirectiveID = ext, "#"+ext, "dir-"+ext
	in.Delivery.AcceptBy = acceptBy
	in.Note = note
	in.Lines[0].Note = lineNote
	res, err := repo.Apply(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return res.OrderID
}

func TestDeliveryStrip_NothingWaiting(t *testing.T) {
	_, repo := openChannelOrders(t)
	n, _, ok, err := repo.DeliveryStripState(context.Background())
	if err != nil || ok || n != 0 {
		t.Fatalf("n=%d ok=%v err=%v", n, ok, err)
	}
	has, err := repo.HasDeliveryOrders(context.Background())
	if err != nil || has {
		t.Fatalf("has=%v err=%v", has, err)
	}
}

func TestDeliveryStrip_NearestDeadlineHeadAndNoteFlag(t *testing.T) {
	d, repo := openChannelOrders(t)
	ctx := context.Background()
	applyDeliveryUI(t, repo, "later", "2031-12-01T12:30:00Z", "", "")
	near := applyDeliveryUI(t, repo, "near", "2031-12-01T12:05:00Z", "", "line only note")
	applyDeliveryUI(t, repo, "none", "", "", "")
	// An order staff already answered (a queued accept) is not waiting.
	answered := applyDeliveryUI(t, repo, "answered", "2031-12-01T12:01:00Z", "", "")
	if _, err := d.Exec(`INSERT INTO channel_order_actions (action_id, order_id, connection_id, external_order_id, action, base_revision, created_at, staff_id)
VALUES ('a1', ?, 'conn', 'answered', 'accept', 1, '2031-12-01T12:00:00Z', 'u')`, answered); err != nil {
		t.Fatal(err)
	}
	n, head, ok, err := repo.DeliveryStripState(ctx)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if n != 3 {
		t.Fatalf("waiting = %d, want 3 (answered one excluded)", n)
	}
	if head.ID != near || head.OrderNumber != "#near" || head.AcceptBy != "2031-12-01T12:05:00Z" || !head.HasNote {
		t.Fatalf("head = %+v", head)
	}
	if has, _ := repo.HasDeliveryOrders(ctx); !has {
		t.Fatal("HasDeliveryOrders = false")
	}
}

func TestDeliveryNoteErasures_OnlyErasedOrders(t *testing.T) {
	d, repo := openChannelOrders(t)
	ctx := context.Background()
	a := applyDeliveryUI(t, repo, "a", "", "No nuts", "")
	b := applyDeliveryUI(t, repo, "b", "", "Ring twice", "")
	if _, err := d.Exec(`UPDATE channel_orders SET note='', note_erased_at='2031-12-02T00:00:00Z', note_erased_by='job_cap' WHERE id=?`, a); err != nil {
		t.Fatal(err)
	}
	got, err := repo.DeliveryNoteErasures(ctx, []string{a, b, "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[a].ErasedBy != NoteErasedByCap || got[a].ErasedAt == "" {
		t.Fatalf("erasures = %+v", got)
	}
	if empty, err := repo.DeliveryNoteErasures(ctx, nil); err != nil || len(empty) != 0 {
		t.Fatalf("nil ids: %v %v", empty, err)
	}
}

// ut-docs#7486 D2: the strip head carries the order's aggregator so the till
// can name the platform when no origin_channel was sent.
func TestDeliveryStrip_HeadCarriesTheAggregator(t *testing.T) {
	_, repo := openChannelOrders(t)
	in := sampleDeliveryOrder()
	in.ExternalOrderID, in.OrderNumber, in.DirectiveID = "agg", "#agg", "dir-agg"
	in.Delivery.OriginChannel, in.Delivery.Aggregator = "", "deliverect"
	if _, err := repo.Apply(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	_, head, ok, err := repo.DeliveryStripState(context.Background())
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if head.Aggregator != "deliverect" {
		t.Fatalf("head.Aggregator = %q", head.Aggregator)
	}
}
