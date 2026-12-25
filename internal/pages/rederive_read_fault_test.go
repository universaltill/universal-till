package pages

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// A whole settings re-derive whose reads fail (a cancelled context, a locked
// or faulty database) must change nothing. Before, it used the unchecked
// LoadState, so every setting fell to its default: an RWF till showed 1500
// francs as "£15.00" and stored a typed 1500 as 150000 until the next
// healthy re-derive.
func TestRederiveSettings_ReadFaultChangesNothing(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	t.Cleanup(forgetCurrencyDecimalsForTests)
	forgetCurrencyDecimalsForTests()
	ctx := t.Context()
	if err := d.Settings.Set(ctx, common.KeyCurrency, "RWF"); err != nil {
		t.Fatal(err)
	}
	i18n, err := config.NewI18n("web/locales", "en")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { common.MarkStateStale(d.Settings, false) }) // ends the retry of the skipped run
	rederive := newRederiveSettings(t.Context(), d, true, i18n)
	rederive(ctx) // healthy: RWF, whole francs
	if got := httpx.FormatMoney(1500, "en-GB"); got != "FRw 1,500" || d.CurrentState().Currency != "RWF" {
		t.Fatalf("healthy re-derive: %q, state currency %q", got, d.CurrentState().Currency)
	}
	before := d.CurrentState()

	dead, cancel := context.WithCancel(ctx)
	cancel()
	rederive(dead)

	if got := d.CurrentState(); got != before {
		t.Fatalf("a re-derive with failing reads changed the state:\n got %+v\nwant %+v", got, before)
	}
	if got := httpx.FormatMoney(1500, "en-GB"); got != "FRw 1,500" {
		t.Fatalf("after a re-derive with failing reads the till shows %q, want %q", got, "FRw 1,500")
	}
	if c := httpx.ActiveCurrency(); c.Code != "RWF" || c.Decimals != 0 {
		t.Fatalf("after a re-derive with failing reads a typed amount is read as %s with %d decimals, want RWF with 0", c.Code, c.Decimals)
	}
}

// At start the till waits about ten seconds for its settings (twice the
// database's own 5 s lock wait) before it refuses to start, and the refusal
// is one the boot-failure screen recognises.
func TestCheckCurrencyDecimalsAtStart_WaitsThenRefuses(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	t.Cleanup(forgetCurrencyDecimalsForTests)
	forgetCurrencyDecimalsForTests()
	if total := time.Duration(currencyDecimalsStartTries) * currencyDecimalsStartWait; total < 10*time.Second || total > 15*time.Second {
		t.Fatalf("the start waits %v in all, want about 10 s", total)
	}
	origWait := currencyDecimalsStartWait
	currencyDecimalsStartWait = time.Millisecond
	t.Cleanup(func() { currencyDecimalsStartWait = origWait })

	if err := d.Settings.Set(t.Context(), common.KeyCurrency, "RWF"); err != nil {
		t.Fatal(err)
	}
	dead, cancel := context.WithCancel(t.Context())
	cancel()
	err := CheckCurrencyDecimalsAtStart(dead, d.Db, d.Cfg)
	if err == nil {
		t.Fatal("a start that cannot read the settings must be refused")
	}
	if !errors.Is(err, ErrCurrencyDecimalsUnknown) || !strings.HasPrefix(err.Error(), "currency decimals:") {
		t.Fatalf("refusal = %v, want ErrCurrencyDecimalsUnknown with the \"currency decimals:\" prefix", err)
	}
	// A healthy start decides and stores.
	if err := CheckCurrencyDecimalsAtStart(t.Context(), d.Db, d.Cfg); err != nil {
		t.Fatalf("healthy start: %v", err)
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyCurrencyDecimalsInForce); v != "RWF:0" {
		t.Fatalf("stored decision = %q, want %q", v, "RWF:0")
	}
}
