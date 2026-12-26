package data

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// ut-docs#6988 T2 and #7308: write-back state, redaction marker, platform
// expiry, line-note counting, partial refund after collect, the kitchen
// ticket bookkeeping and the write-time refusal of a retention above 72 h.

func applyT2(t *testing.T, repo *ChannelOrdersRepo, ext, status string, rev int64, mut func(*ChannelOrderInput)) string {
	t.Helper()
	in := sampleDeliveryOrder()
	in.ExternalOrderID, in.OrderNumber = ext, "#"+ext
	in.DirectiveID = "dir-" + ext + "-" + status + "-" + time.Now().Format("150405.000000000")
	in.Status, in.Revision = status, rev
	if mut != nil {
		mut(&in)
	}
	res, err := repo.Apply(context.Background(), in)
	if err != nil {
		t.Fatalf("apply %s %s: %v", ext, status, err)
	}
	return res.OrderID
}

func TestApply_NoteCountsIncludeLineNotes(t *testing.T) {
	d, repo := openChannelOrders(t)
	lineOnly := applyT2(t, repo, "t2-ln", "new", 1, func(in *ChannelOrderInput) { in.Note = "" })
	both := applyT2(t, repo, "t2-both", "new", 1, nil)
	none := applyT2(t, repo, "t2-none", "new", 1, func(in *ChannelOrderInput) { in.Note, in.Lines[0].Note = "", "" })
	for _, c := range []struct {
		id      string
		present int
		chars   int
	}{
		{lineOnly, 1, len("extra napkins")},
		{both, 1, len("No nuts please") + len("extra napkins")},
		{none, 0, 0},
	} {
		var p, n int
		if err := d.QueryRow(`SELECT note_present, note_chars FROM channel_orders WHERE id=?`, c.id).Scan(&p, &n); err != nil {
			t.Fatal(err)
		}
		if p != c.present || n != c.chars {
			t.Errorf("order %s: note_present %d note_chars %d, want %d %d", c.id, p, n, c.present, c.chars)
		}
	}
	// A line-only note is "viewed" like an order note (review nit 4).
	if err := repo.MarkDeliveryNoteViewed(context.Background(), lineOnly, time.Now()); err != nil {
		t.Fatal(err)
	}
	var v string
	_ = d.QueryRow(`SELECT note_viewed_at FROM channel_orders WHERE id=?`, lineOnly).Scan(&v)
	if v == "" {
		t.Fatal("viewing a line-only note was not recorded")
	}
}

func TestApply_RedactedBlanksAtOnceAndSaysRedact(t *testing.T) {
	d, repo := openChannelOrders(t)
	ctx := context.Background()
	id := applyT2(t, repo, "t2-red", "accepted", 1, nil)
	// The erasure request's revision: terminal, redacted, and (wrongly) still
	// carrying text: the till must not keep it.
	applyT2(t, repo, "t2-red", "cancelled", 2, func(in *ChannelOrderInput) { in.Redacted = true })
	if o, l := noteState(t, d, id); o != "" || l != "" {
		t.Fatalf("redacted order kept notes: %q %q", o, l)
	}
	o, _, err := repo.Get(ctx, id)
	if err != nil || !o.Redacted {
		t.Fatalf("redacted flag not stored: %+v %v", o.Redacted, err)
	}
	var by string
	_ = d.QueryRow(`SELECT note_erased_by FROM channel_orders WHERE id=?`, id).Scan(&by)
	if by != NoteErasedByRedact {
		t.Fatalf("erased_by = %q, want %q", by, NoteErasedByRedact)
	}
	// A first sight that is already redacted stores no note at all.
	id2 := applyT2(t, repo, "t2-red2", "cancelled", 1, func(in *ChannelOrderInput) { in.Redacted = true })
	if o, l := noteState(t, d, id2); o != "" || l != "" {
		t.Fatalf("first-sight redacted order stored notes: %q %q", o, l)
	}
}

func TestApply_ExpiredByPlatformEndsTheNoteClock(t *testing.T) {
	d, repo := openChannelOrders(t)
	ctx := context.Background()
	id := applyT2(t, repo, "t2-exp", "new", 1, nil)
	applyT2(t, repo, "t2-exp", "new", 2, func(in *ChannelOrderInput) {
		in.Delivery.ExpiredByPlatform = true
		in.Note, in.Lines[0].Note = "", ""
	})
	var term string
	var exp int
	if err := d.QueryRow(`SELECT terminal_at, expired_by_platform FROM channel_orders WHERE id=?`, id).Scan(&term, &exp); err != nil {
		t.Fatal(err)
	}
	if term == "" || exp != 1 {
		t.Fatalf("expired order: terminal_at %q expired_by_platform %d", term, exp)
	}
	// The note-free revision of an order that ended is not "kept for the kitchen".
	if o, l := noteState(t, d, id); o != "" || l != "" {
		t.Fatalf("notes kept on an expired order: %q %q", o, l)
	}
	// Sticky: a later revision without the key does not revive the order.
	applyT2(t, repo, "t2-exp", "new", 3, nil)
	got, _, _ := repo.Get(ctx, id)
	if !got.ExpiredByPlatform {
		t.Fatal("expired_by_platform was cleared by a later revision")
	}
	if !DeliveryOrderEnded(got.Status, got.FulfilmentRank, got.ExpiredByPlatform) {
		t.Fatal("an expired order must count as ended")
	}
}

func TestApply_PartialRefundAfterCollectIsEnded(t *testing.T) {
	d, repo := openChannelOrders(t)
	ctx := context.Background()
	id := applyT2(t, repo, "t2-pr", "collected", 1, nil)
	applyT2(t, repo, "t2-pr", "partially_refunded", 2, nil)
	var term string
	_ = d.QueryRow(`SELECT terminal_at FROM channel_orders WHERE id=?`, id).Scan(&term)
	tAt, err := time.Parse(time.RFC3339, term)
	if err != nil {
		t.Fatalf("terminal_at %q", term)
	}
	if n, err := repo.EraseExpiredDeliveryNotes(ctx, tAt.Add(25*time.Hour), 24*time.Hour); err != nil || n != 1 {
		t.Fatalf("collected-then-partially-refunded order not erased at the cap: n=%d err=%v", n, err)
	}
	if !DeliveryOrderEnded("partially_refunded", 4, false) {
		t.Fatal("partially_refunded after collected must count as ended")
	}
	if DeliveryOrderEnded("partially_refunded", 2, false) {
		t.Fatal("a partial refund while still preparing is not the end of the order")
	}
}

func TestApply_StoresWritebackAndOrigin(t *testing.T) {
	_, repo := openChannelOrders(t)
	ctx := context.Background()
	id := applyT2(t, repo, "t2-wb", "accepted", 1, func(in *ChannelOrderInput) {
		in.Delivery.Writeback, in.Delivery.OriginChannel, in.Delivery.Aggregator = DeliveryWritebackPending, "deliveroo", "deliverect"
	})
	o, _, _ := repo.Get(ctx, id)
	if o.Writeback != DeliveryWritebackPending || o.OriginChannel != "deliveroo" || o.Aggregator != "deliverect" {
		t.Fatalf("order = %q %q %q", o.Writeback, o.OriginChannel, o.Aggregator)
	}
	applyT2(t, repo, "t2-wb", "accepted", 2, func(in *ChannelOrderInput) { in.Delivery.Writeback = DeliveryWritebackConfirmed })
	o, _, _ = repo.Get(ctx, id)
	if o.Writeback != DeliveryWritebackConfirmed {
		t.Fatalf("writeback = %q", o.Writeback)
	}
}

func TestDueDeliveryTickets_Rules(t *testing.T) {
	_, repo := openChannelOrders(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	acc := applyT2(t, repo, "tk-acc", "accepted", 1, nil)
	applyT2(t, repo, "tk-new", "new", 1, nil)
	applyT2(t, repo, "tk-pend", "accepted", 1, func(in *ChannelOrderInput) { in.Delivery.Writeback = DeliveryWritebackPending })
	conf := applyT2(t, repo, "tk-conf", "accepted", 1, func(in *ChannelOrderInput) { in.Delivery.Writeback = DeliveryWritebackConfirmed })
	applyT2(t, repo, "tk-fail", "accepted", 1, func(in *ChannelOrderInput) { in.Delivery.Writeback = DeliveryWritebackFailed })
	sched := applyT2(t, repo, "tk-sched", "accepted", 1, func(in *ChannelOrderInput) {
		in.Delivery.ScheduledStartAt = now.Add(time.Hour).Format(time.RFC3339)
	})
	applyT2(t, repo, "tk-coll", "collected", 1, nil)

	ids := func(at time.Time) map[string]bool {
		t.Helper()
		due, err := repo.DueDeliveryTickets(ctx, at)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, o := range due {
			m[o.ID] = true
		}
		return m
	}
	got := ids(now)
	if len(got) != 2 || !got[acc] || !got[conf] {
		t.Fatalf("due now = %v, want accepted (no writeback) and confirmed only", got)
	}
	if later := ids(now.Add(61 * time.Minute)); !later[sched] {
		t.Fatalf("scheduled order not due at its start: %v", later)
	}
	// Claim once: a second claim (another goroutine, a restart) gets nothing.
	ok, err := repo.ClaimDeliveryTicket(ctx, acc, now)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if ok, _ := repo.ClaimDeliveryTicket(ctx, acc, now); ok {
		t.Fatal("a ticket was claimed twice")
	}
	if ids(now)[acc] {
		t.Fatal("a claimed ticket is still due")
	}
	if err := repo.SetDeliveryTicketFailed(ctx, acc, now.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	o, _, _ := repo.Get(ctx, acc)
	if o.TicketPrintedAt == "" || o.TicketPrintFailedAt == "" {
		t.Fatalf("ticket state = %q %q", o.TicketPrintedAt, o.TicketPrintFailedAt)
	}
	if err := repo.SetDeliveryTicketFailed(ctx, acc, ""); err != nil {
		t.Fatal(err)
	}
	if o, _, _ = repo.Get(ctx, acc); o.TicketPrintFailedAt != "" {
		t.Fatal("a later good print did not clear the failure")
	}
}

func TestDeliveryNoteRetention_WriteTimeRefusalAbove72h(t *testing.T) {
	d, _ := openChannelOrders(t)
	ctx := context.Background()
	s := NewSettingsRepo(d)
	for _, bad := range []string{"73", "999", "0", "-1", "abc", "1.5"} {
		err := s.Set(ctx, DeliveryNoteRetentionKey, bad)
		if !errors.Is(err, ErrSettingValueRefused) {
			t.Errorf("Set(%q) err = %v, want ErrSettingValueRefused", bad, err)
		}
		if err := s.SetMany(ctx, map[string]string{DeliveryNoteRetentionKey: bad}); !errors.Is(err, ErrSettingValueRefused) {
			t.Errorf("SetMany(%q) err = %v", bad, err)
		}
		if err := s.SetFromCloud(ctx, DeliveryNoteRetentionKey, bad, nil, nil, ""); !errors.Is(err, ErrSettingValueRefused) {
			t.Errorf("SetFromCloud(%q) err = %v", bad, err)
		}
		if err != nil && strings.Contains(err.Error(), "nuts") {
			t.Error("unexpected text")
		}
	}
	if v, ok, _ := s.Get(ctx, DeliveryNoteRetentionKey); ok {
		t.Fatalf("a refused value was stored: %q", v)
	}
	for _, good := range []string{"1", "24", "72", " 48 ", ""} {
		if err := s.Set(ctx, DeliveryNoteRetentionKey, good); err != nil {
			t.Errorf("Set(%q) = %v", good, err)
		}
	}
	// The read side still clamps whatever is stored (a value that predates
	// this check, or one written by hand).
	if _, err := d.Exec(`UPDATE settings SET value='500' WHERE key=?`, DeliveryNoteRetentionKey); err != nil {
		t.Fatal(err)
	}
	invalidateCachedSetting(d, DeliveryNoteRetentionKey)
	raw, _, _ := s.Get(ctx, DeliveryNoteRetentionKey)
	if DeliveryNoteRetention(raw) != DeliveryNoteMaxRetention {
		t.Fatal("read-side 72 h clamp lost")
	}
}
