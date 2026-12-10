package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// postInstallFixture is a GB join setup whose post-install compile is held:
// the first compile (the dry ask, warmed) passes; every later one waits for
// release. setup has already returned when it is handed back.
type postInstallFixture struct {
	d       *common.Deps
	release func()
	elapsed time.Duration
}

func runSetupWithHeldPostInstallCompile(t *testing.T) *postInstallFixture {
	t.Helper()
	resetTaxCatalogForTest(t)
	mux, d, stub, nonce := cloudWizard(t)
	stub.set(200, gbCloudStoreAnswer)
	mkt := newFakeMarketplace(t, map[string]string{})
	publishGBTaxWarm(t, mkt, d.Db) // warm: the dry ask finishes inside the budget
	plugins.SharedBus(d.Db).ResetSubscribers()
	initTestPaths(t)
	pm, err := plugins.Init(t.Context(), d.Cfg, d.Db) // the shared runtime, rooted at the test's plugins dir
	if err != nil {
		t.Fatalf("plugins.Init: %v", err)
	}
	d.Pm = pm

	release := make(chan struct{})
	var once sync.Once
	releaseHook := func() { once.Do(func() { close(release) }) }
	var calls atomic.Int32
	plugins.BeforeCompileForTest = func(context.Context) {
		if calls.Add(1) > 1 {
			<-release
		}
	}
	t.Cleanup(func() { releaseHook(); plugins.BeforeCompileForTest = nil })

	doCloudPair(mux, nonce, nil)
	d.Cfg.Marketplace = mkt.config()
	begin := time.Now()
	recCh := make(chan *httptest.ResponseRecorder, 1)
	go func() { recCh <- finalCloudPost(mux, nonce, nil) }()
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-recCh:
	case <-time.After(setupBasePluginAttemptTimeout + 2*time.Second):
		t.Fatalf("POST /api/setup still running %s in; the post-install load must not hold it (budget %s)",
			time.Since(begin).Round(time.Second), setupBasePluginAttemptTimeout)
	}
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("join setup: code=%d body=%.300s", rec.Code, rec.Body.String())
	}
	return &postInstallFixture{d: d, release: releaseHook, elapsed: time.Since(begin)}
}

// ut-docs#8087 (AC1-AC4): the post-install runtime load of the auto-installed
// tax plugin must not run (cold, unbounded, under PluginMu) inside POST
// /api/setup.
func TestSetupGBJoin_PostInstallLoadDoesNotBlockSetup(t *testing.T) {
	f := runSetupWithHeldPostInstallCompile(t)
	d := f.d

	// AC2: slow is "installing", never broken, never an error class.
	if st := loadTaxAutoInstallStatus(t.Context(), d); st == nil || st.State != taxStateInstalling || st.ErrorClass != "" {
		t.Fatalf("the chip must stay installing with no error class, got %+v", st)
	}
	if broken, err := data.NewPluginRepo(d.Db).HasBrokenActivePluginForEvent(t.Context(), taxRateAskEvent); err != nil || broken {
		t.Fatalf("a slow load must never mark the plugin broken: broken=%v err=%v", broken, err)
	}

	// AC3: the retry's compile holds no lock the next page needs.
	tickDone := make(chan struct{})
	go func() {
		defer close(tickDone)
		basePluginRetryTick(context.Background(), d)
	}()
	menu := make(chan struct{})
	go func() { _ = d.MenuSnapshot(); close(menu) }()
	select {
	case <-menu:
	case <-time.After(2 * time.Second):
		t.Fatal("the menu render stalled behind the background compile (PluginMu held)")
	}

	// AC4: released, the background retry finishes the load on its own.
	f.release()
	select {
	case <-tickDone:
	case <-time.After(2 * time.Minute):
		t.Fatal("the background retry never finished")
	}
	if !d.Pm.Wasm.Loaded(gbTaxPluginID, "1.4.0") {
		t.Fatal("the plugin must be loaded in the shared runtime once the compile finished")
	}
	if st := loadTaxAutoInstallStatus(t.Context(), d); st == nil || st.State != taxStateInstalled || st.PluginID != gbTaxPluginID {
		t.Fatalf("the chip must say installed once loaded, got %+v", st)
	}
	spec := basePluginSpec{CanonicalType: "tax", Market: "GB"}
	if pending, _ := loadPendingBasePlugins(t.Context(), d); containsSpec(pending, spec) {
		t.Fatalf("the spec must leave the pending list, got %+v", pending)
	}
}

// AC5: a module that genuinely fails to load after install ends broken (the
// canonical ut-docs#368 path) and is never reported installed.
func TestFinishTaxPluginLoad_FailingLoadIsBrokenNotInstalled(t *testing.T) {
	f := runSetupWithHeldPostInstallCompile(t)
	d := f.d
	f.release()
	row, found, err := installedPluginRow(t.Context(), d, gbTaxPluginID)
	if err != nil || !found {
		t.Fatalf("the plugin must be persisted: found=%v err=%v", found, err)
	}
	path := d.Pm.Wasm.ModulePath(row.ID, row.Version, row.Entrypoint)
	if err := os.WriteFile(path, []byte("this is not a wasm module"), 0o600); err != nil {
		t.Fatalf("corrupt the module: %v", err)
	}

	if err := finishTaxPluginLoad(t.Context(), d, gbTaxListing); err == nil {
		t.Fatal("a module that cannot load must not finish")
	}
	if row, _, _ := installedPluginRow(t.Context(), d, gbTaxPluginID); row.InstallState != data.PluginStateBroken {
		t.Fatalf("a failing load must take the broken path, install_state=%q", row.InstallState)
	}
	if st := loadTaxAutoInstallStatus(t.Context(), d); st != nil && st.State == taxStateInstalled {
		t.Fatalf("never installed for an unloaded plugin, got %+v", st)
	}
}

// AC7: persisted but not yet loaded when the till restarts: boot loads it and
// the retry converges to "installed" from local state, the catalogue being
// unreachable (no "offline" class).
func TestTaxAutoInstall_RestartConvergesOffline(t *testing.T) {
	f := runSetupWithHeldPostInstallCompile(t)
	d := f.d
	f.release()

	pm2, err := plugins.Init(t.Context(), d.Cfg, d.Db) // the restarted till's runtime
	if err != nil {
		t.Fatalf("plugins.Init: %v", err)
	}
	d.Pm = pm2
	if err := d.ReloadPlugins(t.Context()); err != nil {
		t.Fatalf("boot reload: %v", err)
	}
	d.Cfg.Marketplace.EndpointURL = "http://127.0.0.1:1" // unreachable catalogue
	basePluginRetryTick(t.Context(), d)

	st := loadTaxAutoInstallStatus(t.Context(), d)
	if st == nil || st.State != taxStateInstalled || st.ErrorClass != "" || st.PluginID != gbTaxPluginID {
		t.Fatalf("the chip must converge to installed offline, got %+v", st)
	}
	spec := basePluginSpec{CanonicalType: "tax", Market: "GB"}
	if pending, _ := loadPendingBasePlugins(t.Context(), d); containsSpec(pending, spec) {
		t.Fatalf("the spec must leave the pending list, got %+v", pending)
	}
}
