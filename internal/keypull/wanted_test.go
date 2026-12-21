package keypull

import (
	"context"
	"testing"
)

// Owner ruling 2026-12-16: core names no provider. The keys a till pulls come
// from the caller's WantedFn (the installed plugins' manifests), never from a
// list compiled into core; with neither Wanted nor WantedFn nothing is asked.
func TestWanted_FromFnOnly_NoCompiledList(t *testing.T) {
	paid := func(context.Context) bool { return true }
	c := New(Config{Paid: paid})
	if got := c.wanted(context.Background()); len(got) != 0 {
		t.Fatalf("no source: wanted = %v, want none (no compiled provider list)", got)
	}
	want := []Wanted{{PluginID: "com.example.pay", SettingKey: "api_key"}}
	c = New(Config{Paid: paid, WantedFn: func(context.Context) []Wanted { return want }})
	if got := c.wanted(context.Background()); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("wanted = %v, want %v", got, want)
	}
}

// The cloud accepts at most MaxItems per pull; a longer declared list is cut.
func TestWanted_CappedAtCloudMax(t *testing.T) {
	var many []Wanted
	for i := 0; i < MaxItems+5; i++ {
		many = append(many, Wanted{PluginID: "p", SettingKey: string(rune('a' + i))})
	}
	c := New(Config{Paid: func(context.Context) bool { return true }, WantedFn: func(context.Context) []Wanted { return many }})
	if got := c.wanted(context.Background()); len(got) != MaxItems {
		t.Fatalf("wanted = %d, want cap %d", len(got), MaxItems)
	}
}

// ADR-0266 E266-2 (Fable review 2026-12-16): the cap of MaxItems is applied
// in a fixed order (plugin id, then setting key), whatever order the
// manifests list them in, and a secret past the cap is never silently
// skipped: it carries StatusNotHeld.
func TestWanted_CapIsDeterministicAndVisible(t *testing.T) {
	var many []Wanted
	for i := MaxItems + 2; i > 0; i-- { // reverse order on purpose
		many = append(many, Wanted{PluginID: "p" + string(rune('a'+i%3)), SettingKey: string(rune('a' + i))})
	}
	c := New(Config{Paid: func(context.Context) bool { return true }, WantedFn: func(context.Context) []Wanted { return many }})
	got := c.wanted(context.Background())
	if len(got) != MaxItems {
		t.Fatalf("wanted = %d, want %d", len(got), MaxItems)
	}
	for i := 1; i < len(got); i++ {
		a, b := got[i-1], got[i]
		if a.PluginID > b.PluginID || (a.PluginID == b.PluginID && a.SettingKey >= b.SettingKey) {
			t.Fatalf("not in (plugin id, setting key) order at %d: %v then %v", i, a, b)
		}
	}
	over := c.Overflow(context.Background())
	if len(over) != 2 {
		t.Fatalf("overflow = %v, want the 2 secrets past the cap", over)
	}
	for _, w := range over {
		if s := c.Status(w.PluginID, w.SettingKey); s != StatusNotHeld {
			t.Fatalf("%v past the cap has status %q, want %q", w, s, StatusNotHeld)
		}
	}
}

// E266-2 / ADR-0258 D1: a free or Local shop that has not opted in builds no
// list at all and never uploads a typed secret (not even a pull to ask).
func TestWanted_FreeShopWithoutOptInBuildsNothingAndNeverUploads(t *testing.T) {
	asked := false
	calls := 0
	c := New(Config{
		Paid:        func(context.Context) bool { return false },
		UploadOptIn: func(context.Context) bool { return false },
		WantedFn: func(context.Context) []Wanted {
			asked = true
			return []Wanted{{PluginID: "com.example.pay", SettingKey: "api_key"}}
		},
		Target: func(context.Context) (string, string, bool) { calls++; return "https://cloud.invalid", "cred", true },
	})
	ctx := context.Background()
	if c.Wants(ctx, "com.example.pay", "api_key") {
		t.Fatal("a free shop without the opt-in wants a secret uploaded")
	}
	if got := c.wanted(ctx); len(got) != 0 || asked {
		t.Fatalf("a free shop built the list: %v (asked=%v)", got, asked)
	}
	c.Upload(ctx, "com.example.pay", "api_key")
	c.Pull(ctx, TriggerStart)
	if calls != 0 {
		t.Fatalf("a free shop reached the cloud %d time(s)", calls)
	}
}

// Overflow (test helper, no production caller) lists the declared secrets past the cap (not pulled, not
// uploaded), in the fixed order; empty when everything fits.
func (c *Client) Overflow(ctx context.Context) []Wanted {
	if c == nil {
		return nil
	}
	w := c.declared(ctx)
	if len(w) <= MaxItems {
		return nil
	}
	c.wanted(ctx) // marks them StatusNotHeld
	return append([]Wanted(nil), w[MaxItems:]...)
}
