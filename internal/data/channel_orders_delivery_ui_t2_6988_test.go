package data

import (
	"context"
	"testing"
)

// ut-docs#6988 T2+T3 wiring: an order the platform expired is no longer
// waiting for an answer, so the strip stops counting it even while its
// status is still "new".
func TestDeliveryStrip_ExcludesExpiredByPlatform(t *testing.T) {
	_, repo := openChannelOrders(t)
	ctx := context.Background()
	applyDeliveryUI(t, repo, "live", "2031-12-01T12:30:00Z", "", "")
	in := sampleDeliveryOrder()
	in.ExternalOrderID, in.OrderNumber, in.DirectiveID = "gone", "#gone", "dir-gone"
	in.Delivery.AcceptBy = "2031-12-01T12:01:00Z" // nearer: would be the head
	in.Delivery.ExpiredByPlatform = true
	if _, err := repo.Apply(ctx, in); err != nil {
		t.Fatal(err)
	}
	n, head, ok, err := repo.DeliveryStripState(ctx)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if n != 1 || head.OrderNumber != "#live" {
		t.Fatalf("waiting = %d head = %+v, want 1 and #live", n, head)
	}
}
