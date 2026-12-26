package packaging

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ut-docs#8428: build-app.sh stamps the marketplace key only in a release
// build, and must then refuse to build without the first-party publisher
// key. Runs only the script's key block (from the `if` on
// UT_MARKETPLACE_KEY_HEX to its `fi`), so nothing is built.
func TestMacosBuildApp_MarketplaceKeyNeedsPublisherKey(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("macos", "build-app.sh"))
	if err != nil {
		t.Fatal(err)
	}
	var block []string
	on := false
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, `if [ -n "${UT_MARKETPLACE_KEY_HEX:-}" ]; then`) {
			on = true
		}
		if on {
			block = append(block, l)
			if l == "fi" {
				break
			}
		}
	}
	if len(block) < 3 || block[len(block)-1] != "fi" {
		t.Fatalf("build-app.sh has no `if [ -n \"${UT_MARKETPLACE_KEY_HEX:-}\" ]; then ... fi` key block")
	}
	script := "set -euo pipefail\nLDFLAGS=x\n" + strings.Join(block, "\n") + "\necho \"$LDFLAGS\"\n"
	run := func(mk, pub string) (string, error) {
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = append(os.Environ(), "UT_MARKETPLACE_KEY_HEX="+mk, "UT_FIRST_PARTY_PUBLISHER_KEY_HEX="+pub, "UT_RELEASE_KEYS_HEX=")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	mk, pub := strings.Repeat("a", 64), strings.Repeat("b", 64)

	if out, err := run(mk, ""); err == nil {
		t.Fatalf("marketplace key without publisher key accepted, want a refusal:\n%s", out)
	} else if !strings.Contains(out, "UT_FIRST_PARTY_PUBLISHER_KEY_HEX") {
		t.Errorf("refusal does not name UT_FIRST_PARTY_PUBLISHER_KEY_HEX:\n%s", out)
	}
	if out, err := run(mk, pub); err != nil || !strings.Contains(out, "buildinfo.FirstPartyPublisherKey="+pub) {
		t.Fatalf("both keys: err=%v, want the publisher key stamped:\n%s", err, out)
	}
	if out, err := run("", ""); err != nil {
		t.Fatalf("a local build with no keys must still work: %v\n%s", err, out)
	}
}
