package pages

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// rederiveFixture is a till on RWF with a healthy first re-derive, then a
// pulled change (the main till, or a cloud directive, wrote UGX to the
// store) whose re-derive is skipped because the read fails.
func rederiveFixture(t *testing.T, retryWait time.Duration) (*http.ServeMux, *common.Deps) {
	t.Helper()
	return rederiveFixtureWith(t, retryWait, nil)
}

// rederiveFixtureWith is rederiveFixture with the re-derive's background
// context in the caller's hands: afterSkip gets its cancel function right
// after the skipped re-derive.
func rederiveFixtureWith(t *testing.T, retryWait time.Duration, afterSkip func(stop context.CancelFunc)) (*http.ServeMux, *common.Deps) {
	t.Helper()
	mux, _, d := newFullAuthDeps(t)
	t.Cleanup(httpx.SnapshotStateForTests())
	t.Cleanup(forgetCurrencyDecimalsForTests)
	t.Cleanup(func() { common.MarkStateStale(d.Settings, false) })
	forgetCurrencyDecimalsForTests()
	orig := rederiveRetryWait
	rederiveRetryWait = retryWait
	t.Cleanup(func() { rederiveRetryWait = orig })

	ctx := t.Context()
	if err := d.Settings.Set(ctx, common.KeyCurrency, "RWF"); err != nil {
		t.Fatal(err)
	}
	i18n, err := config.NewI18n("web/locales", "en")
	if err != nil {
		t.Fatal(err)
	}
	bg, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	rederive := newRederiveSettings(bg, d, true, i18n)
	rederive(ctx)
	if d.CurrentState().Currency != "RWF" || common.StateStale(d.Settings) {
		t.Fatalf("healthy re-derive: currency %q, stale %v", d.CurrentState().Currency, common.StateStale(d.Settings))
	}
	if err := d.Settings.Set(ctx, common.KeyCurrency, "UGX"); err != nil {
		t.Fatal(err)
	}
	dead, cancel := context.WithCancel(ctx)
	cancel()
	rederive(dead)
	if d.CurrentState().Currency != "RWF" {
		t.Fatalf("the skipped re-derive changed the state to %q", d.CurrentState().Currency)
	}
	if !common.StateStale(d.Settings) {
		t.Fatal("a skipped re-derive must mark the in-memory settings as behind the store")
	}
	if afterSkip != nil {
		afterSkip(stop)
	}
	return mux, d
}

// Money review M4: a skipped re-derive is retried by itself. Before, the
// pulled value stayed unapplied until the next pull, directive or save.
func TestRederiveSettings_SkippedRederiveIsRetried(t *testing.T) {
	_, d := rederiveFixture(t, 5*time.Millisecond)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if d.CurrentState().Currency == "UGX" && !common.StateStale(d.Settings) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := d.CurrentState().Currency; got != "UGX" || common.StateStale(d.Settings) {
		t.Fatalf("after the retry: currency %q, stale %v; want UGX and not stale", got, common.StateStale(d.Settings))
	}
	if got := httpx.FormatMoney(1500, "en-GB"); got != "UGX 1,500" {
		t.Fatalf("after the retry the till shows %q, want %q", got, "UGX 1,500")
	}
}

// Money review M4: while the in-memory settings are behind the store, a
// Settings save must not write them back over the pulled values. A state
// save rewrites every key from memory, so it is refused until a re-derive
// has caught up; the pulled row stays.
func TestSettingsSave_WhileBehindTheStoreWritesNothingStale(t *testing.T) {
	mux, d := rederiveFixture(t, time.Hour) // no retry during this test
	ctx := t.Context()

	if err := common.SaveState(ctx, d.Settings, d.CurrentState()); !errors.Is(err, common.ErrStateStale) {
		t.Fatalf("SaveState while behind the store = %v, want ErrStateStale", err)
	}
	rec := postForm(mux, "/api/settings/save", url.Values{"currency_display": {"code"}}, &mgrUser)
	if rec.Code < 400 {
		t.Fatalf("a settings save while behind the store = %d, want a refusal", rec.Code)
	}
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrency); v != "UGX" {
		t.Fatalf("the save wrote the stale currency over the pulled one: store.currency = %q, want UGX", v)
	}
	if v, ok, _ := d.Settings.Get(ctx, common.KeyCurrencyDisplay); ok && v == "code" {
		t.Fatal("the refused save still wrote its own field")
	}

	// Once a re-derive has caught up, the same save goes through and the
	// pulled value is still there.
	i18n, err := config.NewI18n("web/locales", "en")
	if err != nil {
		t.Fatal(err)
	}
	newRederiveSettings(t.Context(), d, true, i18n)(ctx)
	if common.StateStale(d.Settings) || d.CurrentState().Currency != "UGX" {
		t.Fatalf("after a healthy re-derive: stale %v, currency %q", common.StateStale(d.Settings), d.CurrentState().Currency)
	}
	if rec := postForm(mux, "/api/settings/save", url.Values{"currency_display": {"code"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save after catching up = %d (%s)", rec.Code, rec.Body.String())
	}
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrency); v != "UGX" {
		t.Fatalf("store.currency after the save = %q, want UGX", v)
	}
}

// Money review L5: the start loops watch the context. A start whose context
// is already over returns its refusal at once; it does not sleep through
// ten seconds of tries.
func TestCheckCurrencyDecimalsAtStart_ReturnsAtOnceWhenTheContextIsOver(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	t.Cleanup(forgetCurrencyDecimalsForTests)
	forgetCurrencyDecimalsForTests()
	if err := d.Settings.Set(t.Context(), common.KeyCurrency, "RWF"); err != nil {
		t.Fatal(err)
	}
	dead, cancel := context.WithCancel(t.Context())
	cancel()
	began := time.Now()
	err := CheckCurrencyDecimalsAtStart(dead, d.Db, d.Cfg)
	if err == nil || !errors.Is(err, ErrCurrencyDecimalsUnknown) {
		t.Fatalf("refusal = %v, want ErrCurrencyDecimalsUnknown", err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("the start check slept %v after its context was over, want an immediate refusal", took)
	}
}
