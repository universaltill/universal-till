package pages

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/cardreaders"
)

// ut-docs#8075: the rendered Pay grid and Split list.

func payBtnRender(t *testing.T) (*tapSettingsEnv, func() string) {
	t.Helper()
	e := readerIndexRig(t)
	for _, q := range []string{
		`UPDATE plugin_entries SET config_json = '` + payBtnConfig + `' WHERE plugin_id = '` + e.plugin + `'`,
		`INSERT INTO payment_methods (id, name, type, is_active, sort_order, plugin_id) VALUES ('stripe_tap', 'Pay stripe_tap', 'card', 1, 9, '` + e.plugin + `')`,
	} {
		if _, err := e.dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	e.bridge.setCaps(capsReady)
	cardreaders.TapToPayAvailable = func() bool { return true }
	t.Cleanup(func() { cardreaders.TapToPayAvailable = func() bool { return false } })
	cardreaders.SharedCache().Reset()
	return e, func() string { return e.home(t, "manager") }
}

var payGridBtn = regexp.MustCompile(`(?s)<button[^>]*data-method="stripe_tap"[^>]*>(.*?)<span class="fee-hint"`)
var splitOpt = regexp.MustCompile(`<option value="stripe_tap"[^>]*>([^<]*)</option>`)

func TestPayButtonRender_ReaderShowsDeviceLabelEverywhere(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	_, home := payBtnRender(t)
	page := home()
	m := payGridBtn.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no stripe_tap grid button on the reader build")
	}
	// dev.label is not a translatable key here, so T echoes the key: the
	// point is the reader variant is selected, not the phone label.
	if !strings.Contains(m[1], "dev.label") || strings.Contains(m[1], "Pay stripe_tap") {
		t.Errorf("grid button = %q, want the reader-variant label", m[1])
	}
	if o := splitOpt.FindStringSubmatch(page); o == nil || !strings.Contains(o[1], "dev.label") {
		t.Errorf("split option = %v", o)
	}
}

func TestPayButtonRender_OverrideShownEscapedInAnyLocale(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	e, home := payBtnRender(t)
	setName(t, e, "dev_name", `"Tap here"`)
	page := home()
	if m := payGridBtn.FindStringSubmatch(page); m == nil || strings.TrimSpace(m[1]) != "Tap here" {
		t.Errorf("grid = %v", m)
	}
	if o := splitOpt.FindStringSubmatch(page); o == nil || o[1] != "Tap here" {
		t.Errorf("split = %v", o)
	}
	setName(t, e, "dev_name", `"<b>x</b>"`)
	page = home()
	if strings.Contains(page, "<b>x</b>") || !strings.Contains(page, "&lt;b&gt;x&lt;/b&gt;") {
		t.Error("override must render HTML-escaped")
	}
}

func TestPayButtonRender_RTLNoPhysicalAlign(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	e, _ := payBtnRender(t)
	setName(t, e, "dev_name", `"کارت"`)
	rec := e.do("manager", http.MethodGet, "/?lang=fa", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /?lang=fa = %d", rec.Code)
	}
	page := rec.Body.String()
	m := payGridBtn.FindStringSubmatch(page)
	if m == nil || !strings.Contains(m[1], "کارت") {
		t.Fatalf("fa grid button = %v", m)
	}
	if !strings.Contains(page, `dir="rtl"`) {
		t.Error("fa page must be dir=rtl")
	}
	if regexp.MustCompile(`data-method="stripe_tap"[^>]*text-align:\s*(left|right)`).MatchString(page) {
		t.Error("button carries a physical text-align")
	}
}

func TestPayButtonCSS_WrapsLongNames(t *testing.T) {
	css := readFileForTest(t, repoRootForTest(t)+"/web/public/app.css")
	i := strings.Index(css, ".pay-btn { min-height")
	if i < 0 {
		t.Fatal("pay-btn rule not found")
	}
	rule := css[i : i+strings.Index(css[i:], "}")]
	for _, want := range []string{"overflow-wrap: anywhere", "text-align: center", "min-width: 0"} {
		if !strings.Contains(rule, want) {
			t.Errorf(".pay-btn lacks %q", want)
		}
	}
}
