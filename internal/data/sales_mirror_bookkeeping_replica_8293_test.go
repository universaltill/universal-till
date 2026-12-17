package data

import (
	"context"
	"errors"
	"testing"
	"time"
)

// ut-docs#8293: the copy's bookkeeping writes (prune, pause flag, re-sync
// start) re-check sync.primary_url in their own transaction, like the apply
// (ut-docs#5923): after a promote they write nothing.

func TestPruneCopyBefore_RefusedAfterPromote_8293(t *testing.T) {
	for _, mode := range []string{"cleared", "whitespace"} {
		t.Run(mode, func(t *testing.T) {
			sqlDB, r := replicaCopy5923(t)
			ctx := context.Background()
			startCopy(t, r, "e1", 0)
			o := MirrorApplyOpts{SelfTillID: "till-self", Now: time.Now()}
			now := time.Now().UTC()
			z := int64(7)
			if _, err := r.ApplyFeedPage(ctx, MirrorFeedPage{Epoch: "e1", MainTillID: "main", FromSeq: 0, ToSeq: 3,
				Records: []MirrorRecord{
					saleRec(1, sale5923("A", "main", 100)),
					saleRec(2, sale5923("OWN", "till-self", 70)),
					{Seq: 3, Op: MirrorOpClose, Close: &MirrorClose{ID: "c1", OriginTillID: "main", Kind: "eod", Period: "day",
						ZNumber: &z, ContentJSON: "{}", CreatedAt: now.Format("2006-01-02 15:04:05")}},
				}}, o); err != nil {
				t.Fatal(err)
			}
			if mode == "whitespace" {
				ws := "   "
				promoteFor5923(t, sqlDB, &ws)
			} else {
				promoteFor5923(t, sqlDB, nil)
			}
			before := snapshotCopy(t, sqlDB)
			tomorrow := now.AddDate(0, 0, 2).Format("2006-01-02")
			n, err := r.PruneCopyBefore(ctx, tomorrow, tomorrow)
			if !errors.Is(err, ErrNotReplica) || n != 0 {
				t.Fatalf("n=%d err=%v, want 0, ErrNotReplica", n, err)
			}
			if after := snapshotCopy(t, sqlDB); after != before {
				t.Fatalf("copy changed:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

func TestSetPaused_RefusedAfterPromote_8293(t *testing.T) {
	sqlDB, r := replicaCopy5923(t)
	ctx := context.Background()
	startCopy(t, r, "e1", 0)
	if err := r.SetPaused(ctx, "disk"); err != nil {
		t.Fatalf("on a replica: %v", err)
	}
	if st, _ := r.State(ctx); st.PausedReason != "disk" {
		t.Fatalf("paused = %q, want disk", st.PausedReason)
	}
	promoteFor5923(t, sqlDB, nil)
	before := snapshotCopy(t, sqlDB)
	if err := r.SetPaused(ctx, ""); !errors.Is(err, ErrNotReplica) {
		t.Fatalf("err = %v, want ErrNotReplica", err)
	}
	if after := snapshotCopy(t, sqlDB); after != before {
		t.Fatalf("copy changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestStartResync_RefusedAfterPromote_8293(t *testing.T) {
	sqlDB, r := replicaCopy5923(t)
	ctx := context.Background()
	startCopy(t, r, "e1", 3)
	if err := r.StartResync(ctx, "e2"); err != nil {
		t.Fatalf("on a replica: %v", err)
	}
	if st, _ := r.State(ctx); st.ResyncEpoch != "e2" {
		t.Fatalf("resync epoch = %q, want e2", st.ResyncEpoch)
	}
	promoteFor5923(t, sqlDB, nil)
	before := snapshotCopy(t, sqlDB)
	if err := r.StartResync(ctx, "e3"); !errors.Is(err, ErrNotReplica) {
		t.Fatalf("err = %v, want ErrNotReplica", err)
	}
	if after := snapshotCopy(t, sqlDB); after != before {
		t.Fatalf("copy changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}
