// Package reports packs the report templates into the till (ut-docs#7947).
// A template is one JSON file in templates/ (a reportspec.Definition); the
// till seeds every file into its report library at start. Adding a report is
// adding a file: no Go change. See README.md.
package reports

import (
	"embed"
	"fmt"
	"io/fs"
	"sort"

	"github.com/universaltill/universal-till/reportspec"
)

// Files holds templates/*.json.
//
//go:embed templates/*.json
var Files embed.FS

// Templates decodes and validates every packed template, sorted by id. A
// file that does not validate is an error (TestTemplates_* keeps the folder
// clean, so a release never carries one).
func Templates() ([]reportspec.Definition, error) {
	names, err := fs.Glob(Files, "templates/*.json")
	if err != nil {
		return nil, err
	}
	out := make([]reportspec.Definition, 0, len(names))
	seen := map[string]bool{}
	for _, n := range names {
		raw, err := fs.ReadFile(Files, n)
		if err != nil {
			return nil, err
		}
		d, err := reportspec.DecodeDefinition(raw)
		if err != nil {
			return nil, fmt.Errorf("report template %s: %w", n, err)
		}
		if err := d.Validate(); err != nil {
			return nil, fmt.Errorf("report template %s: %w", n, err)
		}
		if seen[d.ID] {
			return nil, fmt.Errorf("report template %s: duplicate id %s", n, d.ID)
		}
		seen[d.ID] = true
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
