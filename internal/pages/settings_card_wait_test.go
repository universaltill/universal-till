package pages

import (
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8740: POST /api/settings/payments-card-wait saves how long the card
// machine may wait for the customer (2, 3 or 4 minutes).
func TestPaymentsCardWaitSettingEndpoint(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	const path = "/api/settings/payments-card-wait"
	stored := func() (string, bool) {
		v, ok, _ := d.Settings.Get(t.Context(), data.CardWaitMinutesKey)
		return v, ok
	}

	// A cashier without an approver PIN gets the elevation prompt, nothing saved.
	rec := postForm(mux, path, url.Values{"minutes": {"2"}}, &cashUser)
	if !strings.Contains(rec.Body.String(), "elevation-dialog") {
		t.Fatalf("cashier: want the elevation prompt, got %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := stored(); ok {
		t.Fatal("a denied cashier must save nothing")
	}

	for _, m := range []string{"2", "3", "4"} {
		rec = postForm(mux, path, url.Values{"minutes": {m}}, &mgrUser)
		if !strings.Contains(rec.Body.String(), "✓") {
			t.Fatalf("manager save %s: %d %s", m, rec.Code, rec.Body.String())
		}
		if v, _ := stored(); v != m {
			t.Fatalf("stored %q, want %q", v, m)
		}
	}

	// Anything else is refused and the stored value stays.
	for _, bad := range []string{"", "1", "5", "0", "-2", "2.5", "three", "300"} {
		rec = postForm(mux, path, url.Values{"minutes": {bad}}, &mgrUser)
		if strings.Contains(rec.Body.String(), "✓") {
			t.Fatalf("minutes=%q must be refused: %d %s", bad, rec.Code, rec.Body.String())
		}
		if v, _ := stored(); v != "4" {
			t.Fatalf("after refused minutes=%q the stored value is %q, want it unchanged (4)", bad, v)
		}
	}
}

// The control sits in the Payments card, beside the card reader link, inside
// its own shop-wide lock region, and offers exactly 2, 3 and 4 minutes.
func TestPaymentsCardWaitControlIsInThePaymentsCard(t *testing.T) {
	if got := shopWideLockRegions["settings-payments-card-wait"]; got != data.CardWaitMinutesKey {
		t.Fatalf("lock region key = %q, want %q", got, data.CardWaitMinutesKey)
	}
	raw, err := os.ReadFile("web/ui/pages/settings.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	start := strings.Index(page, `id="settings-payments"`)
	form := strings.Index(page, `hx-post="/api/settings/payments-card-wait"`)
	readers := strings.Index(page, `id="settings-card-readers"`)
	if start < 0 || form < start || readers < form {
		t.Fatalf("the card wait form must sit in the Payments card, before the card readers link (card %d, form %d, readers %d)", start, form, readers)
	}
	block := page[form:readers]
	for _, want := range []string{`name="minutes"`, `value="2"`, `value="3"`, `value="4"`, `settings.payments.card_wait`, `settings.payments.card_wait_help`} {
		if !strings.Contains(block, want) {
			t.Errorf("the card wait form lacks %s", want)
		}
	}
	if !strings.Contains(page, `data-lock-region="settings-payments-card-wait"`) {
		t.Error("no lock region settings-payments-card-wait in settings.html")
	}
}

// The cloud may set the wait (set_till_setting), inside the same bounds as the
// Settings form; anything else is refused and nothing is written.
func TestCloudSetTillSetting_CardWaitBounds(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	if _, err := cloudSetTillSetting(ctx, dp, nil, data.CardWaitMinutesKey, "2", nil); err != nil {
		t.Fatalf("2 minutes: %v", err)
	}
	for _, bad := range []string{"1", "5", "0", "-2", "2.5", "three", "", "285"} {
		if _, err := cloudSetTillSetting(ctx, dp, nil, data.CardWaitMinutesKey, bad, nil); err == nil {
			t.Errorf("%q must be refused", bad)
		}
		if v, _, _ := dp.Settings.Get(ctx, data.CardWaitMinutesKey); v != "2" {
			t.Fatalf("after refused %q the stored value is %q, want 2", bad, v)
		}
	}
}

// The rendered Settings page shows the stored choice: 4 minutes until the
// shop chooses, and 4 again for a stored value the till does not accept.
func TestPaymentsCardWaitRendersTheStoredChoice(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	selected := func() string {
		body := getAs(mux, "/settings", &mgrUser).Body.String()
		i := strings.Index(body, `id="settings-payments-card-wait"`)
		if i < 0 {
			t.Fatal("the rendered Settings page has no card wait form (is a payment method active in this fixture?)")
		}
		block := body[i:]
		block = block[:strings.Index(block, "</select>")]
		for _, m := range []string{"2", "3", "4"} {
			if strings.Contains(block, `value="`+m+`" selected`) {
				return m
			}
		}
		return ""
	}
	if got := selected(); got != "4" {
		t.Fatalf("unset: selected %q, want 4", got)
	}
	for stored, want := range map[string]string{"2": "2", "3": "3", "9": "4", "x": "4"} {
		if err := d.Settings.Set(t.Context(), data.CardWaitMinutesKey, stored); err != nil {
			t.Fatal(err)
		}
		if got := selected(); got != want {
			t.Fatalf("stored %q: selected %q, want %q", stored, got, want)
		}
	}
}
