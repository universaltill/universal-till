// ut-docs#9023: Android gives a CSV file the type text/comma-separated-values; a picker that does not name it greys the file out.
package pages

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestCSVFilePickersNameTheAndroidType(t *testing.T) {
	accept := regexp.MustCompile(`accept="([^"]*)"`)
	const want = "text/comma-separated-values"
	checked := 0
	err := filepath.WalkDir("web/ui", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".html") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range accept.FindAllStringSubmatch(string(b), -1) {
			value := m[1]
			if !strings.Contains(value, ".csv") {
				continue
			}
			checked++
			named := false
			for _, part := range strings.Split(value, ",") {
				if strings.TrimSpace(part) == want {
					named = true
					break
				}
			}
			if !named {
				t.Errorf("%s: accept=%q does not name %q", path, value, want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 3 {
		t.Fatalf("found %d .csv accept attributes, want at least 3", checked)
	}
}
