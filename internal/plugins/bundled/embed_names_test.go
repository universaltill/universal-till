package bundled

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Finding 19 + owner ruling 2026-12-16 (core names no provider): under the
// bundledplugins tag embed_on.go embeds exactly the `embedded` directory,
// never a glob or `all:` and never a plugin id. The set of plugins is DATA
// (bundled.lock.json), not code. A build whose fetch step was skipped or
// failed has no embeddable file there (fetch-bundled-plugins.sh is
// all-or-nothing; .gitkeep is not embeddable), so `go build -tags
// bundledplugins` still stops with "contains no embeddable files". That every
// locked file (wasm, manifest, pinned locales) is present with its pinned
// hash is TestEmbeddedSetMatchesLock, which ci.yml and ios-testflight.yml run
// under the tag before the app is built.
func TestEmbedOnNamesEveryLockedFile(t *testing.T) {
	src, err := os.ReadFile("embed_on.go")
	if err != nil {
		t.Fatal(err)
	}
	var embedded []string
	for _, m := range regexp.MustCompile(`(?m)^//go:embed (.+)$`).FindAllStringSubmatch(string(src), -1) {
		embedded = append(embedded, strings.Fields(m[1])...)
	}
	if len(embedded) != 1 || embedded[0] != "embedded" {
		t.Fatalf("embed_on.go embeds %v, want exactly the directory \"embedded\" (no glob, no all:, no plugin id)", embedded)
	}
	l, err := compiledLock()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range l.Plugins {
		if strings.Contains(string(src), e.ID) {
			t.Errorf("embed_on.go names the bundled plugin %s: the set is bundled.lock.json's data", e.ID)
		}
	}
}
