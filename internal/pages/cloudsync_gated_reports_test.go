package pages

import (
	"bytes"
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7617: the config and quick-button gates mark "sent" only when a
// POST really carried the body (ReportPosted), and publish their content
// through StateSalt because cloudsync.GatedReportKeys leave the state hash.

// tickPosted is one tick whose POST carried this beat's body and got a 2xx.
func tickPosted(ctx context.Context, hooks cloudsync.Hooks) {
	hooks.ReportPosted()
	hooks.AfterTick(ctx, true, nil)
}

func hasKey(e map[string]any, k string) bool { _, ok := e[k]; return ok }

// A 304 tick (no ReportPosted) must not commit: the lists stay pending.
func TestConfigGateStaysPendingOn304Tick(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	hooks := buildCloudHooks(dp, nil)
	if !hasKey(hooks.DeviceExtra(ctx), "categories") {
		t.Fatal("first beat must carry categories")
	}
	hooks.AfterTick(ctx, true, nil) // 304: contacted, no POST
	if !hasKey(hooks.DeviceExtra(ctx), "categories") {
		t.Fatal("a 304 tick committed the lists: they must stay attached until a POST carries them")
	}
	tickPosted(ctx, hooks)
	if hasKey(hooks.DeviceExtra(ctx), "categories") {
		t.Fatal("after a carrying POST the unchanged lists must be omitted")
	}
}

// The 30-min refresh attaches the lists without moving the salt, so the
// state hash stays put (no extra POST) and the lists ride the next POST.
func TestConfigGateRefreshRidesNextPost(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	hooks := buildCloudHooks(dp, nil)
	hooks.DeviceExtra(ctx)
	tickPosted(ctx, hooks)
	saltBefore := hooks.StateSalt(ctx)
	if len(saltBefore) == 0 {
		t.Fatal("StateSalt empty after a build")
	}

	prev := configReportRefresh
	configReportRefresh = 0 // 30 min passed
	t.Cleanup(func() { configReportRefresh = prev })
	if !hasKey(hooks.DeviceExtra(ctx), "categories") {
		t.Fatal("refresh due: lists must be attached")
	}
	if !bytes.Equal(hooks.StateSalt(ctx), saltBefore) {
		t.Fatal("a refresh-only attach moved the state salt: it would force an extra POST")
	}
	hooks.AfterTick(ctx, true, nil) // 304 tick: nothing posted
	if !hasKey(hooks.DeviceExtra(ctx), "categories") {
		t.Fatal("refresh lists dropped by a 304 tick: they must ride the next POST")
	}
	tickPosted(ctx, hooks) // the next (floor) POST carries them
	configReportRefresh = prev
	if hasKey(hooks.DeviceExtra(ctx), "categories") {
		t.Fatal("after the carrying POST the refresh is done")
	}
}

// A content change moves the salt (so the check-in POSTs now) and the new
// lists are attached; once posted, the salt is stable again.
func TestConfigGateContentChangeMovesSalt(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	hooks := buildCloudHooks(dp, nil)
	hooks.DeviceExtra(ctx)
	tickPosted(ctx, hooks)
	before := hooks.StateSalt(ctx)
	if _, err := data.NewCatalogRepo(dp.Db).CreateCategoryWithColor(ctx, "Renamed", ""); err != nil {
		t.Fatal(err)
	}
	if !hasKey(hooks.DeviceExtra(ctx), "categories") {
		t.Fatal("changed content must attach the lists")
	}
	after := hooks.StateSalt(ctx)
	if bytes.Equal(before, after) {
		t.Fatal("changed content must move the state salt")
	}
	tickPosted(ctx, hooks)
	hooks.DeviceExtra(ctx)
	if !bytes.Equal(hooks.StateSalt(ctx), after) {
		t.Fatal("salt must be stable while content is unchanged")
	}
}

// Quick buttons: a changed sell screen moves the salt; a failed POST keeps it pending.
func TestQuickButtonsGateContentChangeMovesSaltAndFailedPostStaysPending(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	hooks := buildCloudHooks(dp, nil)
	hooks.DeviceExtra(ctx)
	tickPosted(ctx, hooks)
	before := hooks.StateSalt(ctx)
	qbExec(t, dp, `INSERT INTO items(id,sku,name,base_price,tax_code_id,is_active) VALUES('itmN','NEW','New',100,'tax_std',1)`)
	if !hasKey(hooks.DeviceExtra(ctx), "quick_buttons") {
		t.Fatal("a sell-screen change must attach quick_buttons")
	}
	if bytes.Equal(before, hooks.StateSalt(ctx)) {
		t.Fatal("a sell-screen change must move the state salt")
	}
	hooks.AfterTick(ctx, false, context.DeadlineExceeded) // POST failed
	if !hasKey(hooks.DeviceExtra(ctx), "quick_buttons") {
		t.Fatal("a failed POST must leave quick_buttons pending")
	}
}

// An untracked report version (no marker row) must not force a POST every
// tick when the list is identical: five ticks, wantExtraPosts = 0.
func TestQuickButtonsUntrackedNoForcedPost(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	qbExec(t, dp, `DELETE FROM sell_screen_version`) // no marker row: untracked
	hooks := buildCloudHooks(dp, nil)
	hooks.DeviceExtra(ctx)
	tickPosted(ctx, hooks)
	first := hooks.StateSalt(ctx)
	extraPosts := 0
	for i := 0; i < 5; i++ {
		e := hooks.DeviceExtra(ctx)
		if hasKey(e, "quick_buttons") {
			extraPosts++
		}
		if !bytes.Equal(hooks.StateSalt(ctx), first) {
			extraPosts++ // a moved salt forces a POST
		}
		tickPosted(ctx, hooks)
	}
	if want := 0; extraPosts != want {
		t.Fatalf("untracked identical list forced %d extra POSTs over 5 ticks, want %d", extraPosts, want)
	}
}

// A change only the config gate sees (a kitchen station: not on the sell
// screen, so the quick-button salt stays put) must still move the state salt;
// otherwise the combined salt hides a broken config fingerprint (Tester,
// ut-docs#7617).
func TestConfigGateConfigOnlyChangeMovesSalt(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	hooks := buildCloudHooks(dp, nil)
	hooks.DeviceExtra(ctx)
	tickPosted(ctx, hooks)
	before := hooks.StateSalt(ctx)
	if _, err := data.NewPOSRepo(dp.Db).CreateKitchenStation(ctx, "Grill", "display", ""); err != nil {
		t.Fatal(err)
	}
	if !hasKey(hooks.DeviceExtra(ctx), "kitchen_stations") {
		t.Fatal("a new kitchen station must attach the config lists")
	}
	if bytes.Equal(before, hooks.StateSalt(ctx)) {
		t.Fatal("a config-only change must move the state salt (else no POST until the floor)")
	}
}
