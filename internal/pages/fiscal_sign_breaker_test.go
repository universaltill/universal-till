package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Circuit breaker for the signing backend (owner order 2026-12-10, ADR-0044
// D1 family): after fiscalBreakerThreshold failed asks in a row the till stops
// asking, so a down signer costs no 3 s per sale; a background probe closes it
// again by itself; the owner can also switch signing off and on by hand.
// Skipped sales take the same unsigned-and-declared path as a known-offline
// tender: nothing is ever signed late (ADR-0056).

func breakerTestSetup(t *testing.T, handler plugins.EventHandler) (*http.ServeMux, *common.Deps) {
	t.Helper()
	mux, dp := newFiscalSignDeps(t)
	origBudget, origEvery, origApplies := fiscalSignAskBudget, fiscalBreakerProbeEvery, fiscalBreakerApplies
	fiscalSignAskBudget = 50 * time.Millisecond
	fiscalBreakerProbeEvery = time.Hour // no probe unless a test wants one
	fiscalBreakerApplies = func(context.Context, *common.Deps) bool { return true }
	t.Cleanup(func() {
		fiscalSignAskBudget, fiscalBreakerProbeEvery, fiscalBreakerApplies = origBudget, origEvery, origApplies
	})
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-breaker", handler)
	return mux, dp
}

func tenderOne(t *testing.T, mux *http.ServeMux, dp *common.Deps) {
	t.Helper()
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	if rec := fiscalSignTender(t, mux, false); rec.Code != http.StatusOK {
		t.Fatalf("sale must complete, code=%d", rec.Code)
	}
}

func TestFiscalBreaker_OpensAfterThreeFailuresAndStopsAsking(t *testing.T) {
	var asks atomic.Int32
	mux, dp := breakerTestSetup(t, func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		asks.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	for i := 0; i < 3; i++ {
		tenderOne(t, mux, dp)
	}
	if got := asks.Load(); got != 3 {
		t.Fatalf("first three sales must each ask the signer, asked %d times", got)
	}
	tenderOne(t, mux, dp)
	tenderOne(t, mux, dp)
	if got := asks.Load(); got != 3 {
		t.Fatalf("with the breaker open the signer must not be asked, asked %d times", got)
	}
	if n := countAuditRows(t, dp, "unsigned_fiscal_signing"); n != 5 {
		t.Fatalf("every one of the 5 sales must be declared unsigned, got %d markers", n)
	}
}

func TestFiscalBreaker_AnApprovalResetsTheCount(t *testing.T) {
	var asks atomic.Int32
	mux, dp := breakerTestSetup(t, func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		if asks.Add(1) == 3 {
			return json.RawMessage(`{"status":"approved"}`), nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	for i := 0; i < 6; i++ { // fail, fail, approve, fail, fail, fail?: the 6th is only the 3rd since the approval
		tenderOne(t, mux, dp)
	}
	if got := asks.Load(); got != 6 {
		t.Fatalf("an approval resets the count: all 6 sales must have asked, asked %d", got)
	}
}

func TestFiscalBreaker_ProbeClosesItWhenTheSignerAnswersAgain(t *testing.T) {
	var asks atomic.Int32
	mux, dp := breakerTestSetup(t, func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		asks.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	var healthy atomic.Bool
	var probes atomic.Int32
	origProbe := fiscalBreakerProbe
	fiscalBreakerProbe = func(ctx context.Context, d *common.Deps) (bool, bool) {
		probes.Add(1)
		return healthy.Load(), false
	}
	t.Cleanup(func() { fiscalBreakerProbe = origProbe })
	fiscalBreakerProbeEvery = 20 * time.Millisecond // read once when the breaker opens

	for i := 0; i < 3; i++ {
		tenderOne(t, mux, dp)
	}
	// Still failing: the probe runs but the breaker stays open.
	deadline := time.Now().Add(3 * time.Second)
	for probes.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if open, _ := fiscalBreakerFor(dp).isOpen(); !open {
		t.Fatalf("an unhealthy signer must keep the breaker open, probes=%d", probes.Load())
	}
	healthy.Store(true)
	for {
		if open, _ := fiscalBreakerFor(dp).isOpen(); !open {
			break
		}
		if time.Now().After(deadline.Add(3 * time.Second)) {
			t.Fatalf("the probe must close the breaker once the signer answers, probes=%d", probes.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	before := asks.Load()
	tenderOne(t, mux, dp)
	if asks.Load() != before+1 {
		t.Fatal("after the breaker closed the next sale must ask the signer again")
	}
}

// Where the provider screen cannot show or undo a pause (flag off, another
// provider, satellite), the breaker and the owner switch do nothing: the till
// behaves exactly as before.
func TestFiscalBreaker_DoesNothingWhereTheProviderScreenDoesNotApply(t *testing.T) {
	var asks atomic.Int32
	mux, dp := breakerTestSetup(t, func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		asks.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	fiscalBreakerApplies = func(context.Context, *common.Deps) bool { return false }
	if err := dp.Settings.Set(context.Background(), fiscalSigningSwitchKey, fiscalSigningSwitchOff); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		tenderOne(t, mux, dp)
	}
	if asks.Load() != 5 {
		t.Fatalf("every sale must still ask the signer (switch ignored, breaker never opens), asked %d", asks.Load())
	}
	if open, _ := fiscalBreakerFor(dp).isOpen(); open {
		t.Fatal("the breaker must not open where it does not apply")
	}
}

func TestFiscalBreaker_OwnerSwitchOffSkipsAskAndOnAsksAgain(t *testing.T) {
	var asks atomic.Int32
	mux, dp := breakerTestSetup(t, func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		asks.Add(1)
		return json.RawMessage(`{"status":"approved"}`), nil
	})
	ctx := context.Background()
	if err := dp.Settings.Set(ctx, fiscalSigningSwitchKey, fiscalSigningSwitchOff); err != nil {
		t.Fatal(err)
	}
	tenderOne(t, mux, dp)
	if asks.Load() != 0 {
		t.Fatalf("with signing switched off the signer must not be asked, asked %d", asks.Load())
	}
	if n := countAuditRows(t, dp, "unsigned_fiscal_signing"); n != 1 {
		t.Fatalf("the sale must be declared unsigned, got %d markers", n)
	}
	if err := dp.Settings.Set(ctx, fiscalSigningSwitchKey, ""); err != nil {
		t.Fatal(err)
	}
	tenderOne(t, mux, dp)
	if asks.Load() != 1 {
		t.Fatalf("with signing switched back on the signer must be asked, asked %d", asks.Load())
	}
}

func TestFiscalSigningSwitch_NeedsTheOwnerPINAndFlipsTheSetting(t *testing.T) {
	e := newCNEnv(t, nil)
	ctx := context.Background()
	post := func(state, pin string) *httptest.ResponseRecorder {
		return e.do(t, "POST", "/api/settings/fiscal-provider/signing", url.Values{"state": {state}, "owner_pin": {pin}})
	}
	if rec := post("off", "000000"); rec.Code == http.StatusSeeOther {
		t.Fatalf("a wrong PIN must not switch signing off, got %d", rec.Code)
	}
	if v, _, _ := e.dp.Settings.Get(ctx, fiscalSigningSwitchKey); v == fiscalSigningSwitchOff {
		t.Fatal("setting changed despite the wrong PIN")
	}
	if rec := post("off", cnOwnerPIN); rec.Code != http.StatusSeeOther {
		t.Fatalf("owner PIN must switch signing off, got %d", rec.Code)
	}
	if v, _, _ := e.dp.Settings.Get(ctx, fiscalSigningSwitchKey); v != fiscalSigningSwitchOff {
		t.Fatalf("setting = %q, want off", v)
	}
	b := fiscalBreakerFor(e.dp)
	for i := 0; i < fiscalBreakerThreshold; i++ {
		b.recordFailure()
	}
	if open, _ := b.isOpen(); !open {
		t.Fatal("test setup: breaker should be open")
	}
	if rec := post("on", cnOwnerPIN); rec.Code != http.StatusSeeOther {
		t.Fatalf("owner PIN must switch signing on, got %d", rec.Code)
	}
	if v, _, _ := e.dp.Settings.Get(ctx, fiscalSigningSwitchKey); v == fiscalSigningSwitchOff {
		t.Fatal("setting must be cleared after switching on")
	}
	if open, _ := b.isOpen(); open {
		t.Fatal("switching signing on by hand must also close an open breaker")
	}
}

// The provider screen shows the signing state: on, switched off by the owner,
// or paused automatically by the breaker, with the owner's button.
func TestFiscalProviderPage_ShowsTheSigningStateAndSwitch(t *testing.T) {
	e := newCNEnv(t, nil)
	ctx := context.Background()
	page := func() string { return e.do(t, "GET", "/ui/settings/fiscal-provider", nil).Body.String() }

	on := page()
	if !strings.Contains(on, `id="signing-switch"`) || !strings.Contains(on, `name="state" value="off"`) {
		t.Fatal("signing on: the card must offer to switch it off")
	}
	b := fiscalBreakerFor(e.dp)
	for i := 0; i < fiscalBreakerThreshold; i++ {
		b.recordFailure()
	}
	paused := page()
	if !strings.Contains(paused, "Paused automatically") || !strings.Contains(paused, `name="state" value="on"`) {
		t.Fatal("breaker open: the card must say paused and offer to switch on")
	}
	b.reset()
	if err := e.dp.Settings.Set(ctx, fiscalSigningSwitchKey, fiscalSigningSwitchOff); err != nil {
		t.Fatal(err)
	}
	off := page()
	if !strings.Contains(off, "Switched off") || !strings.Contains(off, `name="state" value="on"`) {
		t.Fatal("owner switch off: the card must say switched off and offer to switch on")
	}
}
