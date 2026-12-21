package plugins

import (
	"crypto/ed25519"
	"encoding/hex"
	"strings"

	"github.com/universaltill/universal-till/internal/buildinfo"
)

// IsFirstPartyRelease reports whether m is a release of Universal Till's own
// plugins (ADR-0266 E266-1, Fable review 2026-12-16): its id is under the
// marketplace-reserved FirstPartyIDPrefix AND its publisher_signature
// verifies against buildinfo.FirstPartyPublisherKey over the content form
// (content_digest kept), so it covers the whole package. The prefix alone is
// never enough: the marketplace signs every plugin with one key, and the
// till must not depend on the marketplace having reserved the prefix right.
//
// m must be a manifest the caller has already verified against the
// marketplace key and the package on disk (VerifiedManifestSettings);
// otherwise content_digest proves nothing.
//
// No key compiled in: false (fail closed), except in a -tags devplugins
// build, where the reserved prefix alone is accepted so a local hand test
// with an unsigned dev plugin can run. An invalid key: false, never a
// fallback.
func IsFirstPartyRelease(m *Manifest) bool {
	if m == nil || !strings.HasPrefix(m.ID, FirstPartyIDPrefix) {
		return false
	}
	keyHex := buildinfo.FirstPartyPublisherKey
	if keyHex == "" {
		return allowUnsignedPlugins
	}
	key, err := hex.DecodeString(keyHex)
	if err != nil || len(key) != ed25519.PublicKeySize || m.PublisherSignature == "" || m.ContentDigest == "" {
		return false
	}
	sig, err := hex.DecodeString(m.PublisherSignature)
	if err != nil {
		return false
	}
	raw, err := contentSignedBytes(*m)
	if err != nil {
		return false
	}
	return ed25519.Verify(ed25519.PublicKey(key), raw, sig)
}
