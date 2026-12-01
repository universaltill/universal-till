package pages

import (
	"os"
	"regexp"
	"testing"
)

// ut-docs#7314: "Create payee and use" on the tips suggestion card asks
// through UT.confirm, whose tone defaults to 'danger' (a red OK button).
// Creating a payout-only payee is not destructive, so the call passes
// tone: 'neutral' like the card's Correct name confirm; red stays for
// destructive confirms such as Remove payee.
func TestTipsPayeeCreateConfirm_NeutralTone_7314(t *testing.T) {
	chdirRoot(t)
	raw, err := os.ReadFile("web/ui/partials/reports_tips_suggest.html")
	if err != nil {
		t.Fatal(err)
	}
	calls := regexp.MustCompile(`UT\.confirm\([^\n]*`).FindAllString(string(raw), -1)
	if len(calls) != 1 {
		t.Fatalf("reports_tips_suggest.html: want exactly one UT.confirm call (Create payee), got %d", len(calls))
	}
	if !regexp.MustCompile(`\btone:\s*'neutral'`).MatchString(calls[0]) {
		t.Errorf("Create payee is not destructive: its UT.confirm options must pass tone: 'neutral', got %s", calls[0])
	}
}
