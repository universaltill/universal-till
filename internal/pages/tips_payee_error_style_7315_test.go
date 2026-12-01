package pages

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// ut-docs#7315: a refused "Create payee and use" (409 name held, 400, 500)
// shows the till's sentence in the error span of the tips suggestion card.
// That span sits inside a td.muted next to the informational "reused" note,
// and app.css has no global .error rule, so the refusal rendered in the
// same grey as the note: a manager could not tell the payee was NOT
// created. The span carries its own class, styled in the danger colour with
// a warning mark, and the rule must leave the `hidden` attribute working
// (an author `display` would beat the UA's [hidden] { display: none }).
func TestTipsPayeeError_StyledAsAnError_7315(t *testing.T) {
	chdirRoot(t)
	raw, err := os.ReadFile("web/ui/partials/reports_tips_suggest.html")
	if err != nil {
		t.Fatal(err)
	}
	span := regexp.MustCompile(`<span [^>]*data-tips-payee-error[^>]*>`).FindString(string(raw))
	if span == "" {
		t.Fatal("reports_tips_suggest.html has no [data-tips-payee-error] span")
	}
	if !regexp.MustCompile(`class="[^"]*\btips-payee-error\b`).MatchString(span) || !strings.Contains(span, `role="alert"`) {
		t.Errorf("the payee refusal span must carry class tips-payee-error and role=alert, got %s", span)
	}

	css := readAppCSS(t)
	rule := regexp.MustCompile(`(?m)^([^{}\n]*\.tips-payee-error[^{}\n]*)\{([^{}]*)\}`)
	var color, mark bool
	for _, m := range rule.FindAllStringSubmatch(css, -1) {
		sel, body := strings.TrimSpace(m[1]), m[2]
		if strings.Contains(body, "color: var(--danger)") && !strings.Contains(sel, "::before") {
			color = true
		}
		if strings.Contains(sel, "::before") && strings.Contains(body, "content:") {
			mark = true
		}
		if regexp.MustCompile(`\bdisplay\s*:`).MatchString(body) && !strings.Contains(sel, ":not([hidden])") && !strings.Contains(sel, "::before") {
			t.Errorf("app.css rule %q sets display without :not([hidden]); it would show the hidden error span", sel)
		}
	}
	if !color {
		t.Error("app.css must colour .tips-payee-error with var(--danger)")
	}
	if !mark {
		t.Error("app.css must give .tips-payee-error a ::before warning mark (colour alone is not enough, WCAG 1.4.1)")
	}
}
