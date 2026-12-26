package httpx

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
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

// The box belongs to the text (ut-docs#8773): a language that lacks
// one of its texts, the reason for a refused tick included, shows no notice, and the box's text names the same version.
func TestPartnerNoticeNeedsTheTextAndTheBox(t *testing.T) {
	if want := "issuereport.partner_confirm_v" + partnerNoticeVersion; partnerConfirmTextID != want {
		t.Fatalf("the box's text is %s, want %s", partnerConfirmTextID, want)
	}
	dir := t.TempDir()
	for name, text := range map[string]string{
		"en": `{"issuereport.partner_notice_v1": "text", "issuereport.partner_confirm_v1": "box", "issuereport.partner_confirm_refused": "why"}`,
		"de": `{"issuereport.partner_notice_v1": "Text"}`,
		"tr": `{"issuereport.partner_confirm_v1": "kutu"}`,
		"fa": `{"issuereport.partner_notice_v1": "x", "issuereport.partner_confirm_v1": "y"}`,
		"nl": `{"issuereport.partner_notice_v1": "x", "issuereport.partner_confirm_refused": "z"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	i18n, err := config.NewI18n(dir, "en")
	if err != nil {
		t.Fatal(err)
	}
	was := translator()
	InitI18n(i18n, "en")
	t.Cleanup(func() { InitI18n(was, "en") })
	on := PartnerNoticeOn.Swap(true)
	t.Cleanup(func() { PartnerNoticeOn.Store(on) })
	if n := PartnerNoticeFor("en"); n == nil || n.Text != "text" || n.Confirm != "box" || n.Refused != "why" || n.Version != "1" {
		t.Errorf("en: %+v", n)
	}
	for _, l := range []string{"de", "tr", "fa", "nl"} {
		if n := PartnerNoticeFor(l); n != nil {
			t.Errorf("%s: a notice without all of its texts: %+v", l, n)
		}
	}
}
