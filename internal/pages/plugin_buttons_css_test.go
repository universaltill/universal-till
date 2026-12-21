package pages

import (
	"regexp"
	"testing"
)

// Owner 2026-12-16 (375px booking till): under "Plugin actions" the tile
// "Appointments today" sat left of the content column and was cut off. On the
// phone the item-tile rules make every .btn-tile a 3-column, centred flex
// column; the plugin action's .btn inside is wider than its ~93px tile, so
// centring pushed it out of both sides. Plugin action tiles are text buttons:
// the phone block gives them a two-column grid and a button that fills its
// tile, may shrink and wraps long labels.
func TestPluginButtonsFillTheirTilesAndAlignWithTheHeading(t *testing.T) {
	css := readFileForTest(t, repoRootForTest(t)+"/web/public/app.css")
	for _, re := range []string{
		// two per row, like the category tiles above them
		`\.pos-container \.plugin-buttons \.grid \{[^}]*grid-template-columns: repeat\(2, minmax\(0, 1fr\)\)`,
		// the button fills the tile (no centred overflow) and can shrink
		`\.plugin-buttons \.btn-tile > \.btn \{[^}]*inline-size: 100%;[^}]*min-inline-size: 0;`,
		// long labels wrap between words, never inside one (booking tester
		// round 2: "Appointme / nts today" at 1366)
		`\.plugin-buttons \.btn-tile > \.btn \{[^}]*white-space: normal;[^}]*overflow-wrap: break-word;[^}]*hyphens: manual;`,
		// wider than a phone: ONE box (the tile), the button has no box of its
		// own, and the column fits a long word
		`@media \(min-width: 481px\) \{\s*\.plugin-buttons \.grid \{[^}]*minmax\(9\.5rem, 1fr\)`,
		`\.plugin-buttons \.btn-tile > \.btn \{[^}]*border: 0;[^}]*background: transparent;[^}]*box-shadow: none;`,
	} {
		if !regexp.MustCompile(re).MatchString(css) {
			t.Errorf("app.css lacks plugin action tile rule: %s", re)
		}
	}
	// logical properties only in the new rules
	if regexp.MustCompile(`\.plugin-buttons[^{]*\{[^}]*(margin-left|margin-right|padding-left|padding-right|[^-]left:|[^-]right:)`).MatchString(css) {
		t.Error("plugin-buttons rules must use logical properties (RTL)")
	}
}
