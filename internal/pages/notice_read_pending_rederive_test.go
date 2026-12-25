package pages

import (
	"context"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/noticeread"
)

// F6 (review 2026-12-04): a receipt written on the main till reaches a joined
// till with the settings; the re-derive hook must clear the quiet status-bar
// item there (one receipt stops the reminder shop-wide), and never raise it
// in the public demo.
func TestRederiveSettings_NoticePendingFollowsTheReceipt(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	i18n, err := config.NewI18n("web/locales", "en")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { noticeread.SetPending(false) })
	ctx := context.Background()
	if err := d.Settings.Set(ctx, "setup.completed", "true"); err != nil {
		t.Fatal(err)
	}
	rederive := newRederiveSettings(t.Context(), d, true, i18n)

	noticeread.SetPending(false)
	rederive(ctx)
	if !noticeread.Pending() {
		t.Fatal("set-up till with no receipt: item should be pending")
	}
	for k, v := range noticeread.Receipt(noticeread.Load(ctx, d.Settings), noticeread.ReadInput{
		Now: time.Now(), Surface: noticeread.SurfaceSettings, By: "u1",
	}) {
		if err := d.Settings.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	rederive(ctx) // the receipt arrived from the main till
	if noticeread.Pending() {
		t.Error("receipt present: item still pending after re-derive")
	}

	d.Cfg.Demo = true
	noticeread.SetPending(false)
	for _, k := range []string{noticeread.KeyReadAt} {
		_ = d.Settings.Set(ctx, k, "")
	}
	rederive(ctx)
	if noticeread.Pending() {
		t.Error("demo: item must stay off")
	}
}
