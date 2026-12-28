package fiscal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// cloudShop is a German shop that takes real sales with a cloud account and a
// hand-set "configured" mark; proof is the raw stored proof ("" = none).
func cloudShop(proof string) fakeSettings {
	return fakeSettings{vals: map[string]string{
		KeySystemOfRecord:                     "true",
		"fiscal.signing_provider.de":          "fiskaltrust",
		"fiscal.signing_provider_env.de":      "production",
		"fiscal.signing_device_configured.de": "true",
		"fiscal.signing_provider_proof.de":    proof,
		"entitlement.de_fiscal_production":    "true",
		"entitlement.test_shop":               "false",
	}}
}

const completeProductionProof = `{"provider":"fiskaltrust","environment":"production","account_ref":"abc","start_receipt_at":"2025-01-01T08:00:00Z","self_test_at":"2025-01-01T08:05:00Z"}`

// ut-docs#8922: for a cloud signing account the "configured" mark alone never
// opens the gate. It needs the accepted start receipt AND the self-test, both
// for the production environment.
func TestEvaluateGate_CloudAccountNeedsACompleteProductionProof(t *testing.T) {
	cases := []struct {
		name, proof string
		want        Decision
	}{
		{"no proof", "", BlockedNeverConfigured},
		{"start receipt only", strings.Replace(completeProductionProof, `"self_test_at":"2025-01-01T08:05:00Z"`, `"self_test_at":""`, 1), BlockedNeverConfigured},
		{"self-test only", strings.Replace(completeProductionProof, `"start_receipt_at":"2025-01-01T08:00:00Z"`, `"start_receipt_at":""`, 1), BlockedNeverConfigured},
		{"sandbox proof", strings.Replace(completeProductionProof, "production", "sandbox", 1), BlockedNeverConfigured},
		{"another provider's proof", strings.Replace(completeProductionProof, `"provider":"fiskaltrust"`, `"provider":"other"`, 1), BlockedNeverConfigured},
		{"no account", strings.Replace(completeProductionProof, `"account_ref":"abc"`, `"account_ref":""`, 1), BlockedNeverConfigured},
		{"unreadable proof", "{", BlockedNeverConfigured},
		{"complete production proof", completeProductionProof, Allowed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g, err := EvaluateGate(context.Background(), cloudShop(c.proof), "DE", time.Now())
			if err != nil || g.Decision != c.want {
				t.Fatalf("got (%v, %v), want %v", g.Decision, err, c.want)
			}
		})
	}
}

// The environment in use must be the proven one: a shop switched to the
// sandbox account holds no proof for it.
func TestEvaluateGate_CloudAccountProofMustMatchTheEnvironmentInUse(t *testing.T) {
	for _, env := range []string{"", "sandbox", "PRODUCTION"} {
		s := cloudShop(completeProductionProof)
		s.vals["fiscal.signing_provider_env.de"] = env
		g, err := EvaluateGate(context.Background(), s, "DE", time.Now())
		if err != nil || g.Decision != BlockedNeverConfigured {
			t.Fatalf("env %q: got (%v, %v), want BlockedNeverConfigured", env, g.Decision, err)
		}
	}
}

// The proof is needed in addition to the mark, never instead of it.
func TestEvaluateGate_CloudAccountProofWithoutTheMarkIsBlocked(t *testing.T) {
	s := cloudShop(completeProductionProof)
	s.vals["fiscal.signing_device_configured.de"] = "false"
	g, err := EvaluateGate(context.Background(), s, "DE", time.Now())
	if err != nil || g.Decision != BlockedNeverConfigured {
		t.Fatalf("got (%v, %v), want BlockedNeverConfigured", g.Decision, err)
	}
}

// An owner override never lifts a missing proof (ADR-0048 Decision 2.2).
func TestEvaluateGate_CloudAccountMissingProofIgnoresOverride(t *testing.T) {
	now := time.Now()
	s := cloudShop("")
	s.vals["fiscal.signing_device_failing_since.de"] = now.Add(-time.Hour).UTC().Format(time.RFC3339)
	s.vals[KeyOverrideUntil] = now.Add(time.Hour).UTC().Format(time.RFC3339)
	g, err := EvaluateGate(context.Background(), s, "DE", now)
	if err != nil || g.Decision != BlockedNeverConfigured {
		t.Fatalf("got (%v, %v), want BlockedNeverConfigured", g.Decision, err)
	}
}

// Turkey has no provider choice: a stray provider row never changes its gate.
func TestEvaluateGate_TurkeyIsUnchangedByTheProof(t *testing.T) {
	s := fakeSettings{vals: map[string]string{
		KeySystemOfRecord:                     "true",
		"fiscal.signing_device_configured.tr": "true",
		"fiscal.signing_provider.tr":          "fiskaltrust",
	}}
	g, err := EvaluateGate(context.Background(), s, "TR", time.Now())
	if err != nil || g.Decision != Allowed {
		t.Fatalf("got (%v, %v), want Allowed", g.Decision, err)
	}
}

// failOn fails the read of one key: the gate must fail closed on it.
type failOn struct {
	fakeSettings
	key string
}

func (f failOn) Get(ctx context.Context, key string) (string, bool, error) {
	if key == f.key {
		return "", false, errors.New("boom")
	}
	return f.fakeSettings.Get(ctx, key)
}

func TestEvaluateGate_CloudAccountReadErrorsFailClosed(t *testing.T) {
	for _, key := range []string{"fiscal.signing_provider.de", "fiscal.signing_provider_env.de", "fiscal.signing_provider_proof.de"} {
		if _, err := EvaluateGate(context.Background(), failOn{cloudShop(completeProductionProof), key}, "DE", time.Now()); err == nil {
			t.Fatalf("%s unreadable: want an error, the gate must not guess", key)
		}
	}
}

// LiveForRealSigning is the one answer to "is this shop live for real
// signing?" (ut-docs#8922): every condition must hold.
func TestLiveForRealSigning(t *testing.T) {
	live := func(change func(v map[string]string), country string) bool {
		s := cloudShop(completeProductionProof)
		if change != nil {
			change(s.vals)
		}
		ok, err := LiveForRealSigning(context.Background(), s, country)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !live(nil, "DE") {
		t.Fatal("a proven production shop that takes real sales is live")
	}
	for name, change := range map[string]func(map[string]string){
		"not taking real sales": func(v map[string]string) { v[KeySystemOfRecord] = "false" },
		"mark switched off":     func(v map[string]string) { v["fiscal.signing_device_configured.de"] = "false" },
		"no proof":              func(v map[string]string) { v["fiscal.signing_provider_proof.de"] = "" },
		"sandbox in use":        func(v map[string]string) { v["fiscal.signing_provider_env.de"] = "sandbox" },
		"no provider":           func(v map[string]string) { v["fiscal.signing_provider.de"] = "none" },
	} {
		if live(change, "DE") {
			t.Errorf("%s: must not be live", name)
		}
	}
	if live(nil, "GB") {
		t.Error("a market without a signing duty is not live for signing")
	}
	if ok, err := LiveForRealSigning(context.Background(), fakeSettings{err: errors.New("boom")}, "DE"); err == nil || ok {
		t.Error("an unreadable setting must be an error and not live")
	}
}

// An additional till never holds the signing account, so it cannot sign. The
// mark and the proof it gets from its main till must not open its gate
// (review of ut-docs#8922). Practice mode stays open.
func TestEvaluateGate_AdditionalTillNeverTakesRealSales(t *testing.T) {
	s := cloudShop(completeProductionProof)
	s.vals["sync.primary_url"] = "https://main.example.test"
	s.vals[KeyOverrideUntil] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if g, err := EvaluateGate(context.Background(), s, "DE", time.Now()); err != nil || g.Decision != BlockedNeverConfigured {
		t.Errorf("got (%v, %v), want BlockedNeverConfigured", g.Decision, err)
	}
	if live, err := LiveForRealSigning(context.Background(), s, "DE"); err != nil || live {
		t.Errorf("live = (%v, %v), want false", live, err)
	}
	s.vals[KeySystemOfRecord] = "false"
	if g, err := EvaluateGate(context.Background(), s, "DE", time.Now()); err != nil || g.Decision != Allowed {
		t.Errorf("practice: got (%v, %v), want Allowed", g.Decision, err)
	}
}

// A proven shop that still practises is proven, but not live.
func TestProvenForRealSigning(t *testing.T) {
	for name, tc := range map[string]struct {
		change       func(map[string]string)
		country      string
		proven, live bool
	}{
		"live":            {func(map[string]string) {}, "DE", true, true},
		"still practises": {func(v map[string]string) { v[KeySystemOfRecord] = "false" }, "DE", true, false},
		"not marked":      {func(v map[string]string) { v[SigningDeviceConfiguredKey("DE")] = "" }, "DE", false, false},
		"no proof":        {func(v map[string]string) { v[SigningProviderProofKey("DE")] = "" }, "DE", false, false},
		"additional till": {func(v map[string]string) { v["sync.primary_url"] = "https://main.example.test" }, "DE", false, false},
		"other market":    {func(map[string]string) {}, "GB", false, false},
	} {
		s := cloudShop(completeProductionProof)
		tc.change(s.vals)
		proven, err := ProvenForRealSigning(context.Background(), s, tc.country)
		live, err2 := LiveForRealSigning(context.Background(), s, tc.country)
		if err != nil || err2 != nil || proven != tc.proven || live != tc.live {
			t.Errorf("%s: proven %v, live %v (%v, %v)", name, proven, live, err, err2)
		}
	}
}

// ut-docs#8924: with real sales on, a German shop also needs the cloud's switch
// and must be known not to be a test shop. No override opens it.
func TestEvaluateGate_RealSigningSwitch(t *testing.T) {
	for name, c := range map[string]struct {
		sw, test string
		want     Decision
	}{
		"on":                   {"true", "false", Allowed},
		"off":                  {"false", "false", BlockedNeverConfigured},
		"never received":       {"", "false", BlockedNeverConfigured},
		"test shop":            {"true", "true", BlockedNeverConfigured},
		"test shop is unknown": {"true", "", BlockedNeverConfigured},
	} {
		s := cloudShop(completeProductionProof)
		s.vals["entitlement.de_fiscal_production"] = c.sw
		s.vals["entitlement.test_shop"] = c.test
		s.vals["fiscal.signing_override_until"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		g, err := EvaluateGate(context.Background(), s, "DE", time.Now())
		if err != nil || g.Decision != c.want {
			t.Errorf("%s: got (%v, %v), want %v", name, g.Decision, err, c.want)
		}
		live, err := LiveForRealSigning(context.Background(), s, "DE")
		if err != nil || live != (c.want == Allowed) {
			t.Errorf("%s: live = (%v, %v)", name, live, err)
		}
		s.vals[KeySystemOfRecord] = "false"
		if g, err := EvaluateGate(context.Background(), s, "DE", time.Now()); err != nil || g.Decision != Allowed {
			t.Errorf("%s, real sales off: got (%v, %v), want Allowed", name, g.Decision, err)
		}
	}
}
