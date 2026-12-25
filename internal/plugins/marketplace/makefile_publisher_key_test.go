package marketplace

import (
	"os/exec"
	"strings"
	"testing"
)

// ut-docs#8428: `make build` with the marketplace key stamps a release-style
// binary, so it must refuse to run without the first-party publisher key
// (otherwise no plugin is first-party on that till). `make -n` only parses
// and prints; nothing is built.
func TestMakefile_MarketplaceKeyNeedsPublisherKey(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make not on PATH")
	}
	mk := strings.Repeat("a", 64)
	pub := strings.Repeat("b", 64)
	run := func(args ...string) (string, error) {
		cmd := exec.Command("make", append([]string{"-n", "-C", "../../..", "build"}, args...)...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	out, err := run("UT_MARKETPLACE_KEY_HEX="+mk, "UT_FIRST_PARTY_PUBLISHER_KEY_HEX=")
	if err == nil {
		t.Fatalf("make build with the marketplace key and no publisher key succeeded, want a refusal:\n%s", out)
	}
	if !strings.Contains(out, "UT_FIRST_PARTY_PUBLISHER_KEY_HEX") {
		t.Errorf("refusal does not name UT_FIRST_PARTY_PUBLISHER_KEY_HEX:\n%s", out)
	}

	out, err = run("UT_MARKETPLACE_KEY_HEX="+mk, "UT_FIRST_PARTY_PUBLISHER_KEY_HEX="+pub)
	if err != nil {
		t.Fatalf("make build with both keys failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "buildinfo.FirstPartyPublisherKey="+pub) {
		t.Errorf("make build with both keys does not stamp the publisher key:\n%s", out)
	}

	out, err = run("UT_MARKETPLACE_KEY_HEX=", "UT_FIRST_PARTY_PUBLISHER_KEY_HEX=")
	if err != nil {
		t.Fatalf("a source build (no keys) must still work: %v\n%s", err, out)
	}
}
