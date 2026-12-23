package pages

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

// The legal string set of 2026-12-23 (Fable legal review 2026-12-16, approved
// on the owner's delegation; ut-docs#8413, #8417, #8686). These English texts
// are legal wording: a change here needs a legal pass, not a copy edit.
func TestLegalStrings1223_EnglishWording(t *testing.T) {
	raw, err := os.ReadFile(repoPath("web/locales/en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var en map[string]string
	if err := json.Unmarshal(raw, &en); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		// ut-docs#8686: the wording the owner approved on ut-docs#8120 (2026-12-15).
		"customers.consent.label": "Customer agreed to get offers and news from this shop",
		"customers.consent.help":  "Tick only when the customer told you yes, for the way your shop will send them (for example email or text message). Never tick it for them, and never make it a condition of a sale or a discount. The till records the date you ticked it; it sends no messages itself. Untick it as soon as they ask you to stop, however they ask (a reply, a call, at the counter).",
		"customers.consent.no":    "Not recorded",
		// ut-docs#8417 (E13, E15, E24).
		"about.privacy_policy_link":            "Privacy policy",
		"reports.eod.late_earliest":     "Earliest entry made: %s",
		"reports.eod.late_earliest_col": "Earliest entry made",
		"reports.zpaper.late_earliest":  "Earliest entry made",
	}
	for k, v := range want {
		if en[k] != v {
			t.Errorf("%s = %q, want %q", k, en[k], v)
		}
	}
	// ut-docs#8413 (E3): AO 146a Abs. 4 sets one month after acquisition or
	// decommissioning, and no "first, then" order.
	g := en["tills.handover.tse_guidance"]
	if !strings.HasSuffix(g, "In Germany you must tell the tax office about a new recording system within one month of getting it, and about one you take out of use within one month of that.") {
		t.Errorf("tills.handover.tse_guidance ends wrongly: %q", g)
	}
	if strings.Contains(g, "first, then") {
		t.Errorf("tills.handover.tse_guidance still sets an order the statute does not: %q", g)
	}
	// ut-docs#8417 (E13): the banner names the button that exists.
	b := en["fiscal.banner.failed_mode_report"]
	if !strings.HasSuffix(b, `an owner must use "`+en["settings.fiscal_connect.recover"]+`".`) || strings.Contains(b, "run Recover") {
		t.Errorf("fiscal.banner.failed_mode_report must name the %q button: %q", en["settings.fiscal_connect.recover"], b)
	}
}

// ut-docs#8686: the help line sits under the tick on the customer form, and
// the tick still starts unticked.
func TestCustomerForm_ConsentHelpLineUnderTheTick(t *testing.T) {
	mux, _ := customersRig(t)
	body := custDo(mux, http.MethodGet, "/customers/new", nil, nil).Body.String()
	i := strings.Index(body, `name="marketing_consent"`)
	j := strings.Index(body, `data-testid="customer-consent-help"`)
	if i < 0 || j < i {
		t.Fatalf("help line missing or not after the tick (tick %d, help %d)", i, j)
	}
	for _, want := range []string{"Customer agreed to get offers and news from this shop", "Never tick it for them, and never make it a condition of a sale or a discount."} {
		if !strings.Contains(body, want) {
			t.Errorf("form missing %q", want)
		}
	}
	tick := body[i-80 : i+110]
	if !strings.Contains(tick, `aria-describedby="customer-consent-help"`) || !strings.Contains(body, `id="customer-consent-help"`) {
		t.Errorf("the help line must be tied to the tick for screen readers: %s", tick)
	}
	if strings.Contains(tick, "checked") {
		t.Errorf("the tick must start unticked: %s", tick)
	}
}
