package pages

import (
	"context"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/discovery"
)

// Tester (ut-docs#8188): the other pages tests pin the gate's link-chip seam
// (testAskGate). These run the PRODUCTION gate, newOrderNoAskGate, so the real
// replicaLinkView(...).mainTillGone() decides.

// A paired replica whose chip reads polling (not gone) asks the main till.
func TestRemoteOrderNoAsk_RealChip_PairedReplicaAsks(t *testing.T) {
	ctx := context.Background()
	g := newRemoteRig(t)
	if err := g.rdp.Settings.Set(ctx, "sync.till_id", "till-row-test"); err != nil {
		t.Fatal(err)
	}
	if replicaLinkView(ctx, g.rdp).mainTillGone() {
		t.Fatalf("precondition: chip %q must not be gone", replicaLinkView(ctx, g.rdp).State)
	}
	gate := newOrderNoAskGate(g.rdp)
	client, _ := countingClient(2 * time.Second)
	if mode, no := remoteOrderNoAsk(ctx, g.rdp, client, gate, "s1", ""); mode != data.OrderNoRemote || no != "1" {
		t.Fatalf("mode %v no %q, want remote 1", mode, no)
	}
	if g.hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", g.hits.Load())
	}
}

// AC8 through the real chip: PrimaryWatch counts the main till unreachable,
// so the production gate sends nothing and does not wait (nil LinkClient:
// the redial poke must not panic).
func TestRemoteOrderNoAsk_RealChip_UnreachableSkips(t *testing.T) {
	ctx := context.Background()
	g := newRemoteRig(t)
	if err := g.rdp.Settings.Set(ctx, "sync.till_id", "till-row-test"); err != nil {
		t.Fatal(err)
	}
	if err := g.rdp.Settings.Set(ctx, orderNoActiveKey, "1"); err != nil {
		t.Fatal(err)
	}
	g.rdp.PrimaryWatch = discovery.NewPrimaryWatch(g.rdp.Settings, func(context.Context, time.Duration) ([]discovery.Candidate, error) {
		return nil, nil
	})
	for range discovery.UnreachableThreshold {
		g.rdp.PrimaryWatch.ContactFailed(ctx)
	}
	if v := replicaLinkView(ctx, g.rdp); v.State != linkUnreachable {
		t.Fatalf("precondition: chip %q, want unreachable", v.State)
	}
	gate := newOrderNoAskGate(g.rdp)
	client, dials := countingClient(2 * time.Second)
	start := time.Now()
	for _, s := range []string{"s1", "s2"} {
		if mode, _ := remoteOrderNoAsk(ctx, g.rdp, client, gate, s, ""); mode != data.OrderNoOffline {
			t.Fatalf("%s: mode %v, want offline letter", s, mode)
		}
	}
	if el := time.Since(start); el > 100*time.Millisecond {
		t.Fatalf("skipped asks took %v, want well under 100ms", el)
	}
	if dials.n.Load() != 0 || g.hits.Load() != 0 {
		t.Fatalf("requests sent while unreachable: client=%d server=%d, want 0", dials.n.Load(), g.hits.Load())
	}
}

// A 5xx answer is "no answer from the main till": the next sale skips, and
// the failure memo is not cleared by the mere passage of time without
// contact.
func TestRemoteOrderNoAsk_5xxIsKnownDownUntilContact(t *testing.T) {
	ctx := context.Background()
	g := newRemoteRig(t)
	gate := testAskGate(g.rdp)
	client, _ := countingClient(2 * time.Second)
	g.down.Store(true)
	remoteOrderNoAsk(ctx, g.rdp, client, gate, "s1", "")
	g.down.Store(false)
	for _, s := range []string{"s2", "s3"} {
		if mode, _ := remoteOrderNoAsk(ctx, g.rdp, client, gate, s, ""); mode == data.OrderNoRemote {
			t.Fatalf("%s asked the main till without any contact since the 5xx", s)
		}
	}
	if g.hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", g.hits.Load())
	}
}
