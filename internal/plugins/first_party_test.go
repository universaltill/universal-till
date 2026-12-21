package plugins

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
)

// ADR-0266 E266-1 (Fable review 2026-12-16): "first-party" is the release
// signed by Universal Till's own publisher key, never the id prefix alone.
// The marketplace signs every plugin with one key, so a look-alike under the
// reserved prefix with only a marketplace signature is NOT first-party.

func firstPartyKeys(t *testing.T) (pubHex string, priv ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(pub), priv
}

func setFirstPartyKey(t *testing.T, hexKey string) {
	t.Helper()
	prev := buildinfo.FirstPartyPublisherKey
	buildinfo.FirstPartyPublisherKey = hexKey
	t.Cleanup(func() { buildinfo.FirstPartyPublisherKey = prev })
}

func publisherSign(t *testing.T, m *Manifest, priv ed25519.PrivateKey) {
	t.Helper()
	raw, err := contentSignedBytes(*m)
	if err != nil {
		t.Fatal(err)
	}
	m.PublisherSignature = hex.EncodeToString(ed25519.Sign(priv, raw))
}

func tapManifest(id string) *Manifest {
	return &Manifest{ID: id, Name: "Pay", Version: "1.0.0", CanonicalType: "payment", DeviceArch: "any",
		Entrypoint: "./plugin.wasm", Runtime: "wasm", ContentDigest: "sha256:abc"}
}

func TestIsFirstPartyRelease_NeedsThePublisherKeyNotThePrefix(t *testing.T) {
	pubHex, priv := firstPartyKeys(t)
	_, otherPriv := firstPartyKeys(t)
	setFirstPartyKey(t, pubHex)

	lookalike := tapManifest(FirstPartyIDPrefix + "payment-lookalike") // prefix, no publisher signature
	if IsFirstPartyRelease(lookalike) {
		t.Fatal("a prefixed id without a publisher signature was treated as first-party")
	}
	forged := tapManifest(FirstPartyIDPrefix + "payment-forged")
	publisherSign(t, forged, otherPriv) // signed, but by another key
	if IsFirstPartyRelease(forged) {
		t.Fatal("a publisher signature by another key was accepted")
	}
	ours := tapManifest(FirstPartyIDPrefix + "payment-demo")
	publisherSign(t, ours, priv)
	if !IsFirstPartyRelease(ours) {
		t.Fatal("a release signed by the first-party key was refused")
	}
	edited := *ours
	edited.ContentDigest = "sha256:def" // the package changed after signing
	if IsFirstPartyRelease(&edited) {
		t.Fatal("a signature over another package was accepted")
	}
	foreign := tapManifest("com.example.pay")
	publisherSign(t, foreign, priv) // our key, but outside the reserved prefix
	if IsFirstPartyRelease(foreign) {
		t.Fatal("an id outside the reserved prefix was treated as first-party")
	}
	if IsFirstPartyRelease(nil) {
		t.Fatal("nil manifest")
	}
}

func TestIsFirstPartyRelease_NoKeyFailsClosedOutsideDevplugins(t *testing.T) {
	setFirstPartyKey(t, "")
	m := tapManifest(FirstPartyIDPrefix + "payment-demo")
	got := IsFirstPartyRelease(m)
	if UnsignedPluginsAllowed() {
		if !got {
			t.Fatal("a devplugins build with no first-party key falls back to the reserved prefix (hand test)")
		}
		return
	}
	if got {
		t.Fatal("with no first-party key compiled in, no plugin may be first-party")
	}
	setFirstPartyKey(t, "not-hex")
	if IsFirstPartyRelease(m) {
		t.Fatal("an invalid compiled key must refuse, not fall back")
	}
}

// A publisher signature never changes the marketplace's canonical forms:
// a manifest that gains one still verifies against the marketplace key.
func TestPublisherSignature_OutsideMarketplaceCanonicalForms(t *testing.T) {
	m := tapManifest(FirstPartyIDPrefix + "payment-demo")
	a, _ := legacySignedBytes(*m)
	b, _ := contentSignedBytes(*m)
	m.PublisherSignature = "aa"
	a2, _ := legacySignedBytes(*m)
	b2, _ := contentSignedBytes(*m)
	if string(a) != string(a2) || string(b) != string(b2) {
		t.Fatal("publisher_signature leaked into a marketplace canonical form")
	}
}
