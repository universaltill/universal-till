package paybroker

import "testing"

// The tests' providers. "stripe" and "demo" are fixtures: core itself carries
// no provider list, it asks the installed plugins (SetProviderSource).
func init() {
	SetProviderSource(func(p string) bool { return p == "stripe" || p == "demo" })
}

func TestAllowed_ProvidersComeFromTheSource(t *testing.T) {
	defer SetProviderSource(func(p string) bool { return p == "stripe" || p == "demo" })
	SetProviderSource(nil)
	if Allowed(CallerCore, "demo", "session_status") {
		t.Fatal("no provider source: nothing is allowed")
	}
	SetProviderSource(func(p string) bool { return p == "acme" })
	if !Allowed(CallerCore, "acme", "session_status") || Allowed(CallerCore, "demo", "session_status") {
		t.Fatal("exactly the provider the plugins declare is allowed")
	}
	if Allowed(CallerCore, "../acme", "session_status") || Allowed(CallerHostFn, "acme", "credential") {
		t.Fatal("a path-unsafe id or the credential op must be refused")
	}
}

func TestHostCredential_OneSlotPerProviderForgetIsPerProvider(t *testing.T) {
	f := newCredFixture(t)
	f.paths = map[string]bool{}
	for _, p := range []string{"stripe", "demo"} {
		if _, err := HostCredential(t.Context(), p); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if f.hits.Load() != 2 || !f.paths["/api/v1/integrations/demo/credential"] {
		t.Fatalf("each provider pulls over its own route: hits=%d paths=%v", f.hits.Load(), f.paths)
	}
	ForgetHostCredential("demo")
	if CredentialHealth("demo").Held || !CredentialHealth("stripe").Held {
		t.Fatal("forgetting demo must keep stripe's token")
	}
	_, _ = HostCredential(t.Context(), "stripe")
	if f.hits.Load() != 2 {
		t.Fatal("stripe is served from memory")
	}
}

func TestHostCredential_SlotsAreBounded(t *testing.T) {
	f := newCredFixture(t)
	f.anyProvider = true
	for i := 0; i < MaxProviderSlots; i++ {
		if _, err := HostCredential(t.Context(), "p"+string(rune('a'+i))); err != nil {
			t.Fatalf("slot %d: %v", i, err)
		}
	}
	if _, err := HostCredential(t.Context(), "overflow"); err == nil {
		t.Fatal("a slot beyond the bound must be refused")
	}
	if _, err := HostCredential(t.Context(), "../x"); err == nil {
		t.Fatal("a path-unsafe provider must be refused")
	}
}
