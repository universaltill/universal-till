package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
)

// Owner 2026-12-22: a payment plugin's connection setting (the one its
// payment entry names in connect.source_setting) is written by core when a
// manager connects or disconnects. The plugin settings page showed it as a
// text box with the value "none" and a Save button.

const coreOwnedTestConfig = `{"connect":{"source_setting":"credential_source"}}`

func storedSetting(t *testing.T, dp interface{ pluginRepo() *data.PluginRepo }, pluginID, key string) string {
	t.Helper()
	raw, _, err := dp.pluginRepo().GetPluginSetting(context.Background(), pluginID, key)
	if err != nil {
		t.Fatal(err)
	}
	var v string
	_ = json.Unmarshal([]byte(raw), &v)
	return v
}

type repoOf struct{ r *data.PluginRepo }

func (r repoOf) pluginRepo() *data.PluginRepo { return r.r }

func TestPluginSettingsPage_HidesTheSettingCoreWrites(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedConnectPlugin(t, dp, "com.test.demopay", "demo", coreOwnedTestConfig)
	seedPluginSetting(t, dp, "com.test.demopay", "credential_source", "none", "global")
	seedPluginSetting(t, dp, "com.test.demopay", "receipt_note", "Thank you", "global")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins/com.test.demopay/settings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "setting_credential_source") {
		t.Error("the setting core writes must not be a field of the settings form")
	}
	if !strings.Contains(body, "setting_receipt_note") {
		t.Error("the plugin's own setting must stay editable")
	}
}

func TestPluginSettingsPage_OnlyCoreWrittenSettingsReadsAsNoSettings(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedConnectPlugin(t, dp, "com.test.demopay", "demo", coreOwnedTestConfig)
	seedPluginSetting(t, dp, "com.test.demopay", "credential_source", "none", "global")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins/com.test.demopay/settings", nil))
	body := rec.Body.String()
	if strings.Contains(body, "setting_credential_source") || strings.Contains(body, `id="ps-form"`) {
		t.Error("no form when every setting is written by core")
	}
	if !strings.Contains(body, httpx.T("en", "plugins.settings.none")) {
		t.Error("want the existing no-settings text")
	}
}

func TestPluginSettingsAPI_POST_NeverChangesTheSettingCoreWrites(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedConnectPlugin(t, dp, "com.test.demopay", "demo", coreOwnedTestConfig)
	seedPluginSetting(t, dp, "com.test.demopay", "credential_source", "none", "global")
	seedPluginSetting(t, dp, "com.test.demopay", "receipt_note", "Thank you", "global")

	form := "setting_credential_source=app&setting_receipt_note=Bye"
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/com.test.demopay/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d body %s", rec.Code, rec.Body.String())
	}
	repo := repoOf{data.NewPluginRepo(dp.Db)}
	if got := storedSetting(t, repo, "com.test.demopay", "credential_source"); got != "none" {
		t.Errorf("a hand-made post changed the setting core writes: %q", got)
	}
	if got := storedSetting(t, repo, "com.test.demopay", "receipt_note"); got != "Bye" {
		t.Errorf("the plugin's own setting was not saved: %q", got)
	}
	if strings.Contains(rec.Body.String(), "setting_credential_source") {
		t.Error("the answer redraws the form without the setting core writes")
	}
	var keys string
	if err := dp.Db.QueryRow(`SELECT payload_json FROM audit_log WHERE action = 'plugin_settings_saved'`).Scan(&keys); err == nil && strings.Contains(keys, "credential_source") {
		t.Errorf("audit row names the setting core writes as changed: %s", keys)
	}
	// A plugin whose entry declares no connect flow keeps a same-named setting editable.
	seedConnectPlugin(t, dp, "com.test.plainpay", "plain", `{}`)
	seedPluginSetting(t, dp, "com.test.plainpay", "credential_source", "x", "global")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins/com.test.plainpay/settings", nil))
	if !strings.Contains(rec.Body.String(), "setting_credential_source") {
		t.Error("only a declared connect source setting is hidden")
	}
}
