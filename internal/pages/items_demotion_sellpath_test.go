package pages

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Checkout can never depend on the Items demotion switch (ut-docs#7429).
func TestSellPath_DoesNotReadItemsDemotion(t *testing.T) {
	root := "../../internal"
	needles := []string{"ItemsDemoted", "ItemsDemotionKey", "ItemsUsageRepo", "items_demotion"}
	for _, dir := range []string{"pos", "sale", "checkout"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, de os.DirEntry, err error) error {
			if err != nil || de.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			b, _ := os.ReadFile(p)
			for _, n := range needles {
				if strings.Contains(string(b), n) {
					t.Errorf("%s references %s", p, n)
				}
			}
			return nil
		})
	}
	// Whole-tree: only the Items pages, the preview and the helpers may name them.
	allowed := map[string]bool{"items_demotion.go": true, "items_page.go": true, "inventory_page.go": true, "categories_page.go": true, "handlers.go": true, "shop_type_change.go": true, "apply.go": true}
	_ = filepath.WalkDir(root, func(p string, de os.DirEntry, err error) error {
		if err != nil || de.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), "ItemsDemoted(") && !allowed[filepath.Base(p)] {
			t.Errorf("%s calls ItemsDemoted outside the Items handlers", p)
		}
		return nil
	})
}
