package pages

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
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
	// onCompile, when set, runs on every compile after release (set it
	// instead of reassigning plugins.BeforeCompileForTest: the abandoned
	// compile goroutine still reads that variable).
	onCompile *atomic.Pointer[func()]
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
	var calls, parked, passed atomic.Int32
	onCompile := new(atomic.Pointer[func()])
	plugins.BeforeCompileForTest = func(context.Context) {
		if calls.Add(1) > 1 {
			parked.Add(1)
			<-release
			if h := onCompile.Load(); h != nil {
				(*h)()
			}
			passed.Add(1)
		}
	}
	// releaseAndDrain frees the held compiles and waits until every one that
	// was parked has passed the hook, so the abandoned setup compile can never
	// read an onCompile a test stores afterwards.
	releaseAndDrain := func() {
		want := parked.Load()
		releaseHook()
		deadline := time.Now().Add(30 * time.Second)
		for passed.Load() < want && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if passed.Load() < want {
			t.Errorf("parked compiles did not pass the hook: %d of %d", passed.Load(), want)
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
	return &postInstallFixture{d: d, release: releaseAndDrain, elapsed: time.Since(begin), onCompile: onCompile}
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

// expiringCtx reports no error until expire() is called, and never closes
// Done: it models a budget that runs out right as a compile returns success.
type expiringCtx struct {
	context.Context
	dead atomic.Bool
}

func (c *expiringCtx) Err() error {
	if c.dead.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

// M1 (review of #2986): a ctx that ran out as Precompile returned must leave
// the load pending: no reload with a dead ctx, nothing marked broken.
func TestFinishTaxPluginLoad_CtxExpiredAfterPrecompileIsPendingNoReload(t *testing.T) {
	f := runSetupWithHeldPostInstallCompile(t)
	d := f.d
	f.release()
	ctx := &expiringCtx{Context: context.Background()}
	expire := func() { ctx.dead.Store(true) }
	f.onCompile.Store(&expire)

	err := finishTaxPluginLoad(ctx, d, gbTaxListing)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an expired budget must return the wrapped pending ctx error, got %v", err)
	}
	if d.Pm.Wasm.Loaded(gbTaxPluginID, "1.4.0") {
		t.Fatal("no reload may run on a dead ctx")
	}
	if row, _, _ := installedPluginRow(t.Context(), d, gbTaxPluginID); row.InstallState == data.PluginStateBroken {
		t.Fatal("a spent budget must never mark the plugin broken")
	}
}

// M1(c): Loaded alone is not done: the plugin must also hold its event
// subscriptions (ut-docs#2280/#2304), else it is reloaded to get them.
func TestFinishTaxPluginLoad_LoadedButUnsubscribedIsNotDone(t *testing.T) {
	f := runSetupWithHeldPostInstallCompile(t)
	d := f.d
	f.release()
	if err := d.ReloadPlugins(t.Context()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	bus := plugins.SharedBus(d.Db)
	if !slices.Contains(bus.SubscriberIDs(taxRateAskEvent), gbTaxPluginID) {
		t.Fatal("precondition: the loaded plugin must be subscribed")
	}
	bus.ResetSubscribers() // loaded in the runtime, no subscription left

	if err := finishTaxPluginLoad(t.Context(), d, gbTaxListing); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if !slices.Contains(bus.SubscriberIDs(taxRateAskEvent), gbTaxPluginID) {
		t.Fatal("done was reported for a plugin that does not answer tax.rate.ask")
	}
}

// m2: a plugin the operator switched off has nothing to wait for: no
// compile, no reload.
func TestFinishTaxPluginLoad_SwitchedOffReturnsNilWithoutLoading(t *testing.T) {
	f := runSetupWithHeldPostInstallCompile(t)
	d := f.d
	f.release()
	if err := data.NewPluginRepo(d.Db).SetPluginActive(t.Context(), nil, gbTaxPluginID, false); err != nil {
		t.Fatalf("switch off: %v", err)
	}
	var compiles atomic.Int32
	count := func() { compiles.Add(1) }
	f.onCompile.Store(&count)

	if err := finishTaxPluginLoad(t.Context(), d, gbTaxListing); err != nil {
		t.Fatalf("a switched-off plugin is nothing to wait for, got %v", err)
	}
	if compiles.Load() != 0 || d.Pm.Wasm.Loaded(gbTaxPluginID, "1.4.0") {
		t.Fatalf("no compile or load for a switched-off plugin (compiles=%d)", compiles.Load())
	}
}

// m1: after a real load failure the next tick must neither clear the chip
// nor drop the spec: a broken plugin does not satisfy the tax spec.
func TestTaxAutoInstall_BrokenPluginKeepsChipAndSpecAcrossTicks(t *testing.T) {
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
	spec := basePluginSpec{CanonicalType: "tax", Market: "GB"}
	var compiles atomic.Int32
	count := func() { compiles.Add(1) }
	f.onCompile.Store(&count)
	for tick := 1; tick <= 2; tick++ {
		before := compiles.Load()
		basePluginRetryTick(t.Context(), d)
		if tick == 2 && compiles.Load() != before {
			t.Fatalf("tick 2: a plugin already broken must not be precompiled or reloaded again (%d compiles)", compiles.Load()-before)
		}
		st := loadTaxAutoInstallStatus(t.Context(), d)
		if st == nil || st.State == taxStateInstalled {
			t.Fatalf("tick %d: the chip must stay (not installed) for a broken plugin, got %+v", tick, st)
		}
		if pending, _ := loadPendingBasePlugins(t.Context(), d); !containsSpec(pending, spec) {
			t.Fatalf("tick %d: the spec must stay pending, got %+v", tick, pending)
		}
	}
}
