package pages

import (
	"context"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8075: the per-surface Pay-button label and the manager's button name.

func TestPayButtonSurface(t *testing.T) {
	for goos, want := range map[string]string{"android": "base", "linux": "base", "windows": "base", "ios": "ios"} {
		if got := payButtonSurface(goos); got != want {
			t.Errorf("payButtonSurface(%q) = %q, want %q", goos, got, want)
		}
	}
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	if got := payButtonSurface("ios"); got != "reader" {
		t.Errorf("reader app = %q, want reader (it wins over ios)", got)
	}
}

func TestValidPayButtonName(t *testing.T) {
	long24 := strings.Repeat("é", 24)
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"Tap here", "Tap here", true},
		{"  Tap here  ", "Tap here", true},
		{long24, long24, true},
		{"", "", false},
		{"   ", "", false},
		{strings.Repeat("a", 25), "", false},
		{"a\nb", "", false},
		{"a\x00b", "", false},
		{"a\tb", "", false},
		{"\xff\xfe", "", false},
		{"<b>x</b>", "<b>x</b>", true}, // escaped at render, not here
	}
	for _, c := range cases {
		got, ok := validPayButtonName(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("validPayButtonName(%q) = (%q,%v), want (%q,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

const payBtnConfig = `{"tap":true,"provider":"stripe","button":{"name_setting":"tap_name","reader":{"label":"dev.label","name_setting":"dev_name"},"ios":{"label":"ios.label","name_setting":""}}}`

func payBtnRig(t *testing.T, cfg string) (*tapSettingsEnv, []data.PaymentMethod) {
	t.Helper()
	e := tapSettingsRig(t)
	if _, err := e.dp.Db.Exec(`UPDATE plugin_entries SET config_json = ? WHERE plugin_id = ?`, cfg, e.plugin); err != nil {
		t.Fatal(err)
	}
	return e, []data.PaymentMethod{{ID: "stripe_tap", Name: "Pay stripe_tap"}, {ID: "cash", Name: "tender.cash"}}
}

func setName(t *testing.T, e *tapSettingsEnv, key, val string) {
	t.Helper()
	if err := data.NewPluginRepo(e.dp.Db).UpsertPluginSetting(context.Background(), e.plugin, key, val); err != nil {
		t.Fatal(err)
	}
}

func TestPayButtonLabels_Resolution(t *testing.T) {
	e, ms := payBtnRig(t, payBtnConfig)
	ctx := context.Background()
	text := func(goos string) string {
		l := payButtonLabels(ctx, e.dp, ms, goos)["stripe_tap"]
		if l == nil {
			return "<nil>"
		}
		return l.Key + "|" + l.Text
	}
	if got := text("android"); got != "Pay stripe_tap|" {
		t.Errorf("no override: %q (key = the entry label, empty text)", got)
	}
	if payButtonLabels(ctx, e.dp, ms, "android")["cash"] != nil {
		t.Error("an entry-less method must get no map entry")
	}
	setName(t, e, "tap_name", `"Tap here"`)
	if got := text("android"); got != "Pay stripe_tap|Tap here" {
		t.Errorf("override: %q", got)
	}
	if got := text("ios"); got != "ios.label|" {
		t.Errorf("ios ignores the phone override and uses the iOS label: %q", got)
	}
	setName(t, e, "dev_name", `"Reader card"`)
	if got := text("linux"); got != "Pay stripe_tap|Tap here" {
		t.Errorf("base must not read the device name: %q", got)
	}
	for _, bad := range []string{`""`, `"   "`, `"` + strings.Repeat("a", 25) + `"`, `"a\nb"`, `"a\u0000b"`, `5`, `not json`} {
		setName(t, e, "tap_name", bad)
		if got := text("android"); got != "Pay stripe_tap|" {
			t.Errorf("stored %s must fall back to the default: %q", bad, got)
		}
	}
}

func TestPayButtonLabels_ReaderUsesDeviceVariant(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	e, ms := payBtnRig(t, payBtnConfig)
	ctx := context.Background()
	setName(t, e, "tap_name", `"Phone name"`)
	setName(t, e, "dev_name", `"Reader card"`)
	l := payButtonLabels(ctx, e.dp, ms, "android")["stripe_tap"]
	if l == nil || l.Key != "dev.label" || l.Text != "Reader card" {
		t.Errorf("reader = %+v", l)
	}
}

func TestPayButtonLabels_NoButtonBlock(t *testing.T) {
	e, ms := payBtnRig(t, `{"tap":true,"provider":"stripe"}`)
	if got := payButtonLabels(context.Background(), e.dp, ms, "android"); got["stripe_tap"] != nil {
		t.Errorf("no config.button must give no entry: %+v", got["stripe_tap"])
	}
}

// Review (ut-docs#8075, ADR-0198 legal condition): a tap entry without an
// ios variant must still never show a manager's name on an iPhone build.
func TestPayButtonLabels_IOSTapEntryNeverRenamed(t *testing.T) {
	e, ms := payBtnRig(t, `{"tap":true,"provider":"stripe","button":{"name_setting":"tap_name"}}`)
	setName(t, e, "tap_name", `"Tap here"`)
	l := payButtonLabels(context.Background(), e.dp, ms, "ios")["stripe_tap"]
	if l == nil || l.Text != "" {
		t.Errorf("ios tap entry = %+v, want no override text", l)
	}
	if l := payButtonLabels(context.Background(), e.dp, ms, "android")["stripe_tap"]; l == nil || l.Text != "Tap here" {
		t.Errorf("android = %+v, want the override", l)
	}
}
