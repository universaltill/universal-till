package pages

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// TestRederiveSettings_PushesWindowModeOntoShellChannel (review of
// ut-docs#1039, finding 9 — closes ut-docs#1058): the replica drift loop
// and cloud set_setting directives re-derive RuntimeState, WindowMode
// included, but used to leave the live shell channel untouched — a
// directive setting kiosk left the Settings page showing kiosk selected
// with a shell attached and no warning, while the window stayed put until
// the next restart (at which point the finding-7 restart re-seed fired).
// The re-derive must publish the freshly-loaded mode to the channel the
// shell actually polls.
func TestRederiveSettings_PushesWindowModeOntoShellChannel(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	// The kiosk engine drift branch needs the second engine instance too.
	d.KioskEngine = pos.NewServiceWithResolver(pos.Config{}, stubResolver{})
	d.WindowCtl = common.NewShellPollWindowController(d.Shell, nil)

	i18n, err := config.NewI18n("web/locales", "en")
	if err != nil {
		t.Fatal(err)
	}
	rederive := newRederiveSettings(t.Context(), d, true, i18n)

	// A cloud directive / replica drift writes the setting straight into
	// the store — no settings handler, no ApplyMode call.
	if err := d.Settings.Set(t.Context(), common.KeyWindowMode, "kiosk"); err != nil {
		t.Fatal(err)
	}
	rederive(context.Background())

	if got := d.CurrentState().WindowMode; got != "kiosk" {
		t.Fatalf("RuntimeState.WindowMode after rederive = %q, want kiosk", got)
	}
	if mode, _ := d.Shell.Snapshot(); mode != "kiosk" {
		t.Fatalf("shell channel mode after rederive = %q, want kiosk — the drift never reached the channel the shell polls (ut-docs#1058)", mode)
	}

	// And back down again: the directive flips it off, the live window
	// must follow without waiting for a restart.
	if err := d.Settings.Set(t.Context(), common.KeyWindowMode, "normal"); err != nil {
		t.Fatal(err)
	}
	rederive(context.Background())
	if mode, _ := d.Shell.Snapshot(); mode != "normal" {
		t.Fatalf("shell channel mode after second rederive = %q, want normal", mode)
	}
}

// TestRederiveSettings_PublishesDisplayMode (review of ut-docs#2099,
// finding B1): display.mode is deliberately NOT part of RuntimeState (see
// pages.Init's own boot-time InitDisplayMode call), so it got no free
// ride from this function's `*s = st` and was left stale until the next
// process restart after a cloud set_setting directive (ADR-0018) or replica
// drift (it backs the error page's "Back to sale" link, ut-docs#2154). Same
// shape as the WindowMode test above.
func TestRederiveSettings_PublishesDisplayMode(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	d.KioskEngine = pos.NewServiceWithResolver(pos.Config{}, stubResolver{})

	i18n, err := config.NewI18n("web/locales", "en")
	if err != nil {
		t.Fatal(err)
	}
	rederive := newRederiveSettings(t.Context(), d, true, i18n)

	httpx.InitDisplayMode("")
	defer httpx.InitDisplayMode("")
	backToSale := httpx.FuncsFor("en")["backtosaleurl"].(func() string)

	// A cloud directive / replica drift writes display.mode straight into
	// the store — no settings handler, no InitDisplayMode call of its own.
	if err := d.Settings.Set(t.Context(), "display.mode", "self_order"); err != nil {
		t.Fatal(err)
	}
	rederive(context.Background())
	if got := backToSale(); got != "/self-order" {
		t.Fatalf("backtosaleurl = %q after rederive with display.mode=self_order, want /self-order — the display mode went stale", got)
	}

	// And back down again: taken out of kiosk mode, the till must regain
	// its normal destination without waiting for a restart.
	if err := d.Settings.Set(t.Context(), "display.mode", "register"); err != nil {
		t.Fatal(err)
	}
	rederive(context.Background())
	if got := backToSale(); got != "/" {
		t.Fatalf("backtosaleurl = %q after rederive with display.mode=register, want / — the display mode went stale", got)
	}
}
