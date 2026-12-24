package httpx

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The setter exists for tests only: a call in shipped code would turn the
// notice on without the approved wording (ut-docs#8757).
func TestPartnerNoticeIsSetOnlyByTests(t *testing.T) {
	root := filepath.Join("..", "..")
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
		if strings.Contains(string(b), "SetPartnerNoticeForTest(") {
			rel, _ := filepath.Rel(root, p)
			found = append(found, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"e2e/partner_notice_till/main.go", "internal/httpx/partner_notice.go"}
	if strings.Join(found, " ") != strings.Join(want, " ") {
		t.Fatalf("SetPartnerNoticeForTest is in %v, want only %v", found, want)
	}
}
