package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8091 (done-when): a marketplace install whose cold compile is slow
// must not hold PluginMu while it compiles. ReloadPlugins warms the compile
// cache BEFORE taking the lock, so the menu render (MenuSnapshot, an RLock)
// keeps answering for as long as the compile runs. Only the FIRST compile is
// held; Sync's later load (which also fires the hook) passes.
func TestInstallFromMarketplace_ColdCompileDoesNotHoldPluginMu_8091(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	resetTaxCatalogForTest(t)
	initTestPaths(t)
	mkt := newFakeMarketplace(t, map[string]string{})
	publishGBTaxGuest(t, mkt, buildFiscalGuest(t, "taxdecline_guest")) // cold: not warmed
	mux, d := newStoreAPIMux(t, mkt.config())
	plugins.SharedBus(d.Db).ResetSubscribers()
	registerPluginAPI(mux, d)

	release := make(chan struct{})
	var calls, passed atomic.Int32
	parked := make(chan struct{})
	plugins.BeforeCompileForTest = func(context.Context) {
		if calls.Add(1) == 1 {
			close(parked)
			<-release
			passed.Add(1)
		}
	}
	var released atomic.Bool
	releaseHook := func() {
		if released.CompareAndSwap(false, true) {
			close(release)
		}
	}
	finished := make(chan struct{}) // closed when the install goroutine returns
	started := make(chan struct{})  // closed when the goroutine was launched
	t.Cleanup(func() {
		releaseHook()
		for i := 0; i < 600 && calls.Load() > 0 && passed.Load() < 1; i++ {
			time.Sleep(50 * time.Millisecond)
		}
		// The install may still be inside Sync (it reads the hook, uses d.Db):
		// wait for it, bounded, before the hook is cleared.
		select {
		case <-started:
			select {
			case <-finished:
			case <-time.After(2 * time.Minute):
			}
		default:
		}
		plugins.BeforeCompileForTest = nil
	})

	recCh := make(chan *httptest.ResponseRecorder, 1)
	close(started)
	go func() {
		defer close(finished)
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/install-from-marketplace",
			strings.NewReader(`{"listing_id":"`+gbTaxListing+`","accept_terms":true}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		recCh <- rec
	}()

	select {
	case <-parked:
	case rec := <-recCh:
		t.Fatalf("install finished without a held compile: %d %.300s", rec.Code, rec.Body.String())
	case <-time.After(60 * time.Second):
		t.Fatal("the install never reached a compile")
	}

	// AC1: with the compile held, the render path still answers.
	snap := make(chan struct{})
	go func() { _ = d.MenuSnapshot(); _ = d.MenuAmendmentsSnapshot(); close(snap) }()
	select {
	case <-snap:
	case <-time.After(time.Second):
		t.Fatal("MenuSnapshot stalled behind the install's compile (PluginMu held while compiling)")
	}

	// AC2: released, the install finishes with the same end state as before.
	releaseHook()
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-recCh:
	case <-time.After(2 * time.Minute):
		t.Fatal("the install never finished after the compile was released")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("install: %d %.300s", rec.Code, rec.Body.String())
	}
	if !d.Pm.Wasm.Loaded(gbTaxPluginID, "1.4.0") {
		t.Fatal("the plugin must be loaded once the install returns")
	}
	if broken, err := data.NewPluginRepo(d.Db).HasBrokenActivePluginForEvent(t.Context(), taxRateAskEvent); err != nil || broken {
		t.Fatalf("plugin must not be broken: broken=%v err=%v", broken, err)
	}
}
