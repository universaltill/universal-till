package pages

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// ut-docs#7313: the tips suggestion card has no <thead>, so the phone card
// rules never applied and its 3-column table outgrew a 390px card. The card
// is a size container; below 32rem of its own width each row is a block.
func TestTipsSuggestCard_NarrowLayout_7313(t *testing.T) {
	chdirRoot(t)
	raw, err := os.ReadFile("web/ui/partials/reports_tips_suggest.html")
	if err != nil {
		t.Fatal(err)
	}
	tpl := string(raw)

	table := regexp.MustCompile(`<table [^>]*>`).FindString(tpl)
	if !regexp.MustCompile(`class="[^"]*\btips-suggest-table\b`).MatchString(table) || !strings.Contains(table, `data-cards="off"`) {
		t.Errorf("the table needs class tips-suggest-table and data-cards=\"off\", got %q", table)
	}

	acts := 0
	for _, m := range regexp.MustCompile(`(?s)(<td[^>]*>)(.*?)</td>`).FindAllStringSubmatch(tpl, -1) {
		if strings.Contains(m[2], "data-tips-use") || strings.Contains(m[2], "data-tips-payee ") {
			acts++
			if !regexp.MustCompile(`class="[^"]*\btips-suggest-act\b`).MatchString(m[1]) {
				t.Errorf("action cell %q must carry class tips-suggest-act", m[1])
			}
		}
	}
	if acts != 2 {
		t.Errorf("expected 2 action cells, found %d", acts)
	}

	note := regexp.MustCompile(`<span [^>]*data-tips-payee-note[^>]*>`).FindString(tpl)
	if !regexp.MustCompile(`class="[^"]*\btips-payee-note\b`).MatchString(note) {
		t.Errorf("the reuse note span must carry class tips-payee-note, got %q", note)
	}

	css := readAppCSS(t)
	host := regexp.MustCompile(`(?m)^#tips-suggest-card\s*\{([^{}]*)\}`).FindStringSubmatch(css)
	if host == nil || !strings.Contains(host[1], "container:") || !strings.Contains(host[1], "tips-suggest") || !strings.Contains(host[1], "inline-size") {
		t.Error("app.css must declare `#tips-suggest-card { container: tips-suggest / inline-size; }`")
	}

	block := extractBlock(t, css, "@container tips-suggest")
	for _, want := range []struct{ sel, decl string }{
		{" tr", "display: grid"},
		{" tr", "minmax(0, 1fr)"},
		{".tips-suggest-act ", "grid-column: 1 / -1"},
		{".tips-suggest-act .btn", "inline-size: 100%"},
		{".tips-suggest-table ", "overflow: visible"},
	} {
		found := false
		for _, m := range regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(block, -1) {
			if strings.Contains(m[1], want.sel) && strings.Contains(m[2], want.decl) {
				found = true
			}
		}
		if !found {
			t.Errorf("@container tips-suggest block lacks a %q rule declaring %q", want.sel, want.decl)
		}
	}

	// D1: an unbroken payee name in the reuse note / error span must wrap
	// in the cell (outside the @container block, so desktop wraps too).
	outside := strings.Replace(css, block, "", 1)
	actWrap := false
	for _, m := range regexp.MustCompile(`([^{}]*)\{([^{}]*)\}`).FindAllStringSubmatch(outside, -1) {
		if regexp.MustCompile(`(^|[\s,])\.tips-suggest-act\s*$`).MatchString(strings.TrimSpace(m[1])) || strings.Contains(m[1], ".tips-suggest-act,") || strings.Contains(m[1], ", .tips-suggest-act") {
			if strings.Contains(m[2], "overflow-wrap: anywhere") {
				actWrap = true
			}
		}
	}
	if !actWrap {
		t.Error("app.css needs `.tips-suggest-act { overflow-wrap: anywhere; }` outside the @container block")
	}

	scoped := block
	for _, m := range regexp.MustCompile(`(?m)^([^{}\n]*(?:\.tips-payee-note|\.tips-suggest-)[^{}\n]*)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
		scoped += "\n" + m[0]
	}
	for _, m := range regexp.MustCompile(`([^{}]*\.tips-payee-note[^{}]*)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
		if regexp.MustCompile(`\bdisplay\s*:`).MatchString(m[2]) && !strings.Contains(m[1], ":not([hidden])") {
			t.Errorf("rule %q sets display without :not([hidden])", strings.TrimSpace(m[1]))
		}
	}
	if bad := regexp.MustCompile(`\b(margin|padding|border)-(left|right)\b|\b(left|right)\s*:|text-align:\s*(left|right)`).FindString(scoped); bad != "" {
		t.Errorf("physical property %q in the tips suggest CSS; use logical properties", bad)
	}
}
