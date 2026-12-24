package httpx

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// partnerNoticeUses lists the non-test Go files under root that name
// PartnerNoticeOn in any way: Store, Swap, CompareAndSwap or its address.
func partnerNoticeUses(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == "node_modules" || n == ".git" || n == ".claude" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "PartnerNoticeOn") {
			rel, _ := filepath.Rel(root, p)
			found = append(found, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// The variable is set by tests only: setting it in shipped code would turn the
// notice on without the approved wording (ut-docs#8757).
func TestPartnerNoticeIsSetOnlyByTests(t *testing.T) {
	found := partnerNoticeUses(t, filepath.Join("..", ".."))
	want := []string{"e2e/partner_notice_till/main.go", "internal/httpx/partner_notice.go"}
	if strings.Join(found, " ") != strings.Join(want, " ") {
		t.Fatalf("PartnerNoticeOn is used in %v, want only %v", found, want)
	}
}

func TestPartnerNoticeGuardSeesEveryUse(t *testing.T) {
	for name, stmt := range map[string]string{
		"store":   "httpx.PartnerNoticeOn.Store(true)",
		"swap":    "httpx.PartnerNoticeOn.Swap(true)",
		"cas":     "httpx.PartnerNoticeOn.CompareAndSwap(false, true)",
		"pointer": "p := &httpx.PartnerNoticeOn",
	} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "x.go"), []byte("package x\n\nfunc f() { "+stmt+" }\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := partnerNoticeUses(t, root); len(got) != 1 {
			t.Errorf("%s: the guard does not see %q", name, stmt)
		}
	}
}

// A translation belongs to one version of the text: each version has a key of
// its own, so an old translation is never sent as the new version. The
// catalogue holds the current version's key and no other.
func TestPartnerNoticeKeyNamesItsVersion(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "web", "locales", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var en map[string]string
	if err := json.Unmarshal(b, &en); err != nil {
		t.Fatal(err)
	}
	var got []string
	for k := range en {
		if strings.HasPrefix(k, "issuereport.partner_notice") {
			got = append(got, k)
		}
	}
	if want := "issuereport.partner_notice_v" + partnerNoticeVersion; len(got) != 1 || got[0] != want {
		t.Fatalf("notice text keys in en.json = %v, want only %s", got, want)
	}
}
