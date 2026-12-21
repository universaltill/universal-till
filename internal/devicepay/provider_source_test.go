package devicepay

import (
	"context"
	"os"
	"testing"
)

// ProviderStripe is the provider id the package's older tests use. Core names
// no provider (owner ruling 2026-12-16): the allow-list is the plugin-derived
// source, which TestMain sets to accept exactly this id.
const ProviderStripe = "stripe"

func TestMain(m *testing.M) {
	SetProviderSource(func(p string) bool { return p == ProviderStripe })
	os.Exit(m.Run())
}

func withSource(t *testing.T, fn func(string) bool) {
	t.Helper()
	SetProviderSource(fn)
	t.Cleanup(func() { SetProviderSource(func(p string) bool { return p == ProviderStripe }) })
}

// No source wired (or a source that does not declare the provider): every
// device call is refused before the native side is reached.
func TestProviderSource_UndeclaredProviderRefused(t *testing.T) {
	b := &setupBridge{reply: `{"ok":true}`}
	SetBridge(b)
	t.Cleanup(func() { SetBridge(nil) })

	withSource(t, nil)
	if got := Setup(context.Background(), ProviderStripe); got.Reason != ReasonBadRequest {
		t.Fatalf("nil source: Setup = %+v, want bad_request", got)
	}
	withSource(t, func(p string) bool { return p == "demo" })
	if got := Setup(context.Background(), ProviderStripe); got.Reason != ReasonBadRequest {
		t.Fatalf("undeclared provider: Setup = %+v, want bad_request", got)
	}
	if got := Setup(context.Background(), "demo"); !got.OK {
		t.Fatalf("declared provider demo: Setup = %+v, want ok", got)
	}
	if b.calls != 1 {
		t.Fatalf("native Setup reached %d times, want exactly once (declared provider only)", b.calls)
	}
}

// A malformed id never reaches the source.
func TestProviderSource_MalformedIDNeverAsked(t *testing.T) {
	asked := 0
	withSource(t, func(string) bool { asked++; return true })
	for _, p := range []string{"", "Bad", "a b", "../x", "x234567890123456789012345678901234"} {
		if supported(p) {
			t.Errorf("supported(%q) = true", p)
		}
	}
	if asked != 0 {
		t.Fatalf("source asked %d times for malformed ids", asked)
	}
}

type setupBridge struct {
	reply string
	calls int
}

func (b *setupBridge) Capabilities() string        { return `{}` }
func (b *setupBridge) Collect(string) string       { return `{"status":"declined"}` }
func (b *setupBridge) Cancel(string)               {}
func (b *setupBridge) Setup(string) string         { b.calls++; return b.reply }
func (b *setupBridge) ShowEducation(string) string { return b.reply }
