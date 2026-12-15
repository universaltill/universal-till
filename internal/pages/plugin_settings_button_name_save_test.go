package pages

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/paths"
)

// ut-docs#8075: the save path end to end. A "Button name" text setting
// (max_len 24) refuses a line break (crafted POST) and a 25-rune value with a
// 422 and a translated message, keeps the previous value, and accepts a
// plain 24-rune name.
func TestPluginSettingsAPI_POST_ButtonNameValidated(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })
	repo := data.NewPluginRepo(dp.Db)
	version, ok, err := repo.GetActivePluginVersion(ctx, "p1")
	if err != nil || !ok {
		t.Fatalf("p1 active version: %q %v %v", version, ok, err)
	}
	dir := paths.Plugins("p1", version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"id":"p1","name":"Plugin","version":"`+version+`","runtime":"none",
		"settings":[{"key":"btn","type":"text","scope":"global","max_len":24,"label":"plugins.settings.save","help":"plugins.settings.none"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	seedPluginSetting(t, dp, "p1", "btn", "Old name", "global")
	stored := func() string {
		got, _, err := repo.GetPluginSetting(ctx, "p1", "btn")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	post := func(v string) int {
		rec := postChoice(t, mux, url.Values{"setting_btn": {v}})
		return rec.Code
	}
	want := httpx.T("en", "plugins.settings.error.single_line")
	if strings.HasPrefix(want, "plugins.settings.") {
		t.Fatalf("single_line message not translated: %q", want)
	}
	for name, v := range map[string]string{"newline": "Tap\nhere", "carriage return": "Tap\rhere", "25 runes": strings.Repeat("é", 25)} {
		if code := post(v); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: code %d, want 422", name, code)
		}
		if got := stored(); got != `"Old name"` {
			t.Errorf("%s: stored value changed to %s", name, got)
		}
	}
	rec := postChoice(t, mux, url.Values{"setting_btn": {"Tap\nhere"}})
	if !strings.Contains(rec.Body.String(), want) {
		t.Errorf("refusal body lacks the translated single-line message %q", want)
	}
	if code := post(strings.Repeat("é", 24)); code != http.StatusOK {
		t.Fatalf("24-rune name: code %d, want 200", code)
	}
	if got := stored(); got != `"`+strings.Repeat("é", 24)+`"` {
		t.Errorf("stored = %s", got)
	}
}
