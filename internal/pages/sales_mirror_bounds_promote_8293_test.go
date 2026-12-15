package pages

import (
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/diskspace"
)

// ut-docs#8293: the copy's bookkeeping writes (bounds prune, pause flag,
// re-sync start) are refused in their own transaction once a promote cleared
// sync.primary_url, and the pull stops quietly. Otherwise a forced bounds
// pass could trim copied sales that the adoption has not yet adopted.

// bulkCopy8293 gives till b an over-budget copy of 1,300 sales over 217 days
// and returns their ids.
func bulkCopy8293(t *testing.T, shop *mirrorShop, b *mirrorTill) []string {
	t.Helper()
	ctx := t.Context()
	repo := data.NewSalesMirrorRepo(b.d.Db)
	st, _ := repo.State(ctx)
	var recs []data.MirrorRecord
	var ids []string
	// Rows the adoption's foreign keys accept: an item and a payment method B has.
	var itemID, methodID string
	if err := b.d.Db.QueryRow(`SELECT id FROM items LIMIT 1`).Scan(&itemID); err != nil {
		t.Fatalf("no item on B: %v", err)
	}
	if err := b.d.Db.QueryRow(`SELECT id FROM payment_methods LIMIT 1`).Scan(&methodID); err != nil {
		t.Fatalf("no payment method on B: %v", err)
	}
	for i := range 1300 {
		id := fmt.Sprintf("bulk-%d", i)
		ids = append(ids, id)
		s := &data.MirrorSale{ID: id, OriginTillID: "x", ReceiptNo: "T9-" + strconv.Itoa(i), Status: "completed",
			SaleType: "sale", TenderType: "cash", Currency: "GBP", CreatedAt: time.Now().UTC().Format(time.RFC3339),
			LocalDate: localDateDaysAgo(time.Now(), i/6),
			Lines:     []data.MirrorSaleLine{{ID: id + "-l", ItemID: &itemID, NameSnapshot: "x", Quantity: 1}},
			Payments:  []data.MirrorPayment{{ID: id + "-p", MethodID: methodID, Currency: "GBP", PaidAt: "x"}}}
		recs = append(recs, data.MirrorRecord{Seq: st.Cursor + 1, Op: data.MirrorOpSale, Sale: s})
	}
	if _, err := repo.ApplyFeedPage(ctx, data.MirrorFeedPage{Epoch: st.Epoch, FromSeq: st.Cursor, ToSeq: st.Cursor + 1, Records: recs},
		data.MirrorApplyOpts{SelfTillID: b.tillID, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestSalesMirrorBoundsAfterPromote_KeepsCopyAdoptable_8293(t *testing.T) {
	for _, mode := range []string{"window", "budget", "low-disk"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			shop := newMirrorShop(t, "B")
			shop.enable()
			b := shop.tills["B"]
			ctx := t.Context()
			shop.pull(b)
			ids := bulkCopy8293(t, shop, b)
			p := shop.puller(b)
			switch mode {
			case "window":
				// Narrower than the ~217-day fixture, so bounds would prune.
				shop.setShop(data.SalesMirrorWindowDaysKey, "30")
			case "budget":
				shop.setShop(data.SalesMirrorWindowDaysKey, strconv.Itoa(data.SalesMirrorMaxWindowDays))
				shop.setShop(data.SalesMirrorMaxMBKey, "1")
			case "low-disk":
				shop.setShop(data.SalesMirrorWindowDaysKey, strconv.Itoa(data.SalesMirrorMaxWindowDays))
				b.d.Cfg.DBPath = "/x"
				p.probe = func(string) (diskspace.Usage, error) { return diskspace.Usage{Total: 100 << 30, Free: 1 << 20}, nil }
			}
			// The promote commit, with the adoption not yet run.
			if err := data.NewSettingsRepo(b.d.Db).ClearReplicaIdentity(ctx); err != nil {
				t.Fatal(err)
			}
			before := dump5923(t, b.d.Db)
			if got := p.bounds(ctx, true); got != salesMirrorStopPromoted {
				t.Fatalf("bounds = %q, want %q", got, salesMirrorStopPromoted)
			}
			if after := dump5923(t, b.d.Db); after != before {
				t.Fatalf("the copy changed after the promote (a prune or pause flag was written)")
			}
			if st, _ := data.NewSalesMirrorRepo(b.d.Db).State(ctx); st.PausedReason != "" {
				t.Fatalf("paused_reason = %q after the promote", st.PausedReason)
			}
			if s := p.Status(ctx); s.State != "off" || s.LastError != "" {
				t.Fatalf("status = %q / %q, want off, no error", s.State, s.LastError)
			}
			res := adoptSalesMirrorOnPromote(ctx, b.d, "t")
			if res.Result.Adopted != len(ids) {
				t.Fatalf("adopted %d of %d copied sales (failed %d, err %v)", res.Result.Adopted, len(ids), res.Result.Failed, res.Err)
			}
			for _, id := range ids {
				if n := harnessCount(t, b.d.Db, `SELECT COUNT(*) FROM sales WHERE id = ?`, id); n != 1 {
					t.Fatalf("copied sale %s was not adopted", id)
				}
			}
		})
	}
}

func TestSalesMirrorPull_ResyncAfterPromoteStopsQuietly_8293(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	shop := newMirrorShop(t, "B")
	shop.enable()
	b := shop.tills["B"]
	ctx := t.Context()
	shop.sell(shop.main, 100)
	shop.pull(b)
	// An epoch the main till does not know: its feed answers 410.
	if _, err := b.d.Db.Exec(`UPDATE mirror_state SET value = 'unknown-epoch' WHERE key = 'epoch'`); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var snap string
	shop.onCopyRequest = func(*http.Request) {
		once.Do(func() {
			promote(t, b)
			snap = dump5923(t, b.d.Db)
		})
	}
	shop.copyRequests.Store(0)
	shop.pull(b)
	if snap == "" {
		t.Fatal("the promote hook never ran")
	}
	if got := dump5923(t, b.d.Db); got != snap {
		t.Fatalf("B changed after the promote:\nbefore:\n%s\nafter:\n%s", snap, got)
	}
	if st, _ := data.NewSalesMirrorRepo(b.d.Db).State(ctx); st.ResyncEpoch != "" {
		t.Fatalf("resync_epoch = %q was written after the promote", st.ResyncEpoch)
	}
	s := shop.puller(b).Status(ctx)
	if s.LastError != "" || s.State != "off" {
		t.Fatalf("status = %q / %q, want off, no error", s.State, s.LastError)
	}
	if n := shop.copyRequests.Load(); n != 1 {
		t.Fatalf("copyRequests = %d, want 1", n)
	}
}

func TestSalesMirrorCheckVersion_AfterPromoteStopsQuietly_8293(t *testing.T) {
	for _, kind := range []string{"newer", "wait-clear"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			shop := newMirrorShop(t, "B")
			shop.enable()
			b := shop.tills["B"]
			ctx := t.Context()
			shop.pull(b)
			repo := data.NewSalesMirrorRepo(b.d.Db)
			if kind == "wait-clear" {
				if err := repo.SetPaused(ctx, salesMirrorPausedVersionWait); err != nil {
					t.Fatal(err)
				}
			}
			if err := data.NewSettingsRepo(b.d.Db).ClearReplicaIdentity(ctx); err != nil {
				t.Fatal(err)
			}
			before := dump5923(t, b.d.Db)
			v := SalesMirrorFeedVersion
			if kind == "newer" {
				v++
			}
			p := shop.puller(b)
			if err := p.checkVersion(ctx, v); err != errSalesMirrorStop {
				t.Fatalf("checkVersion = %v, want errSalesMirrorStop", err)
			}
			if after := dump5923(t, b.d.Db); after != before {
				t.Fatalf("mirror_state changed after the promote")
			}
			if s := p.Status(ctx); s.LastError != "" || s.State != "off" {
				t.Fatalf("status = %q / %q, want off, no error", s.State, s.LastError)
			}
		})
	}
}

func TestSalesMirrorPromoted_ClearsHeadSeqAndLastError_8293(t *testing.T) {
	shop := newMirrorShop(t, "B")
	p := shop.puller(shop.tills["B"])
	p.setStatus(func(s *SalesMirrorStatus) { s.State, s.HeadSeq, s.LastError = "on", 50, "x" })
	p.promoted()
	s := p.Status(t.Context())
	if s.State != "off" || s.HeadSeq != 0 || s.Lag != 0 || s.LastError != "" {
		t.Fatalf("status after promoted() = %+v, want off, head 0, lag 0, no error", s)
	}
}
