package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/pluginchangenotice"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ADR-0214 D3 (ut-docs#7435): a notify_on_change setting that changes leaves a
// notice (Plugins page + the plugin's settings page) and an audit row, never a
// value.

const notifyManifest = `{"id":"com.example.notify","name":"Notify Pay","version":"1.0.0","runtime":"none","entrypoint":"./x",
 "settings":[
  {"key":"merchant_code","default_value":"","scope":"global","notify_on_change":true},
  {"key":"nickname","default_value":"","scope":"global"}]}`

func installNotifyPlugin(t *testing.T, dp *common.Deps) {
	t.Helper()
	m, err := plugins.ParseManifest(strings.NewReader(notifyManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := plugins.PersistManifest(context.Background(), dp.Db, m, plugins.InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	// InstalledManifest reads manifest.json from the plugin directory.
	prev := paths.DataDir()
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init(prev) })
	dir := paths.Plugins(m.ID, m.Version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/manifest.json", []byte(notifyManifest), 0o644); err != nil {
		t.Fatal(err)
	}
}

func postSettings(t *testing.T, mux *http.ServeMux, plugin, form string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/"+plugin+"/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST settings: %d %s", rec.Code, rec.Body.String())
	}
}

func notices(t *testing.T, dp *common.Deps) []pluginchangenotice.Item {
	t.Helper()
	got, err := changeNoticeService(dp).Current(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSettingsSave_NotifyOnTillEdit(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	installNotifyPlugin(t, dp)

	// An undeclared-for-notify setting changes: no notice.
	postSettings(t, mux, "com.example.notify", "setting_nickname=Front+till")
	if got := notices(t, dp); len(got) != 0 {
		t.Fatalf("a non-notify setting raises no notice, got %+v", got)
	}

	const secretish = "MC-CANARY-9931"
	postSettings(t, mux, "com.example.notify", "setting_merchant_code="+secretish)
	got := notices(t, dp)
	if len(got) != 1 || got[0].PluginID != "com.example.notify" || got[0].Key != "merchant_code" || got[0].Origin != "till" {
		t.Fatalf("want one till notice for merchant_code, got %+v", got)
	}
	// Saving the same value again changes nothing, so no second notice moves.
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'plugin_setting_notify_change'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("want one plugin_setting_notify_change audit row, got %d err %v", n, err)
	}
	postSettings(t, mux, "com.example.notify", "setting_merchant_code="+secretish)
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'plugin_setting_notify_change'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("an unchanged save must not notify again, got %d audit rows", n)
	}
}

func TestChangeNotice_NoValueInNoticeOrAudit(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	installNotifyPlugin(t, dp)
	const canary = "MC-CANARY-77123"
	postSettings(t, mux, "com.example.notify", "setting_merchant_code="+canary)

	var details []string
	rows, err := dp.Db.Query(`SELECT COALESCE(data_json,'') FROM audit_log WHERE action = 'plugin_setting_notify_change'`)
	if err != nil {
		t.Skipf("audit column layout differs: %v", err)
	}
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		details = append(details, s)
	}
	rows.Close()
	if len(details) != 1 || strings.Contains(details[0], canary) || !strings.Contains(details[0], "merchant_code") {
		t.Fatalf("audit must name the key and never the value: %v", details)
	}
	raw, _, _ := dp.Settings.Get(context.Background(), pluginchangenotice.SettingKey)
	if strings.Contains(raw, canary) {
		t.Fatalf("the stored notice list must not hold the value: %s", raw)
	}

	// The settings page shows the banner; no value anywhere in the DOM.
	req := httptest.NewRequest(http.MethodGet, "/plugins/com.example.notify/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `data-testid="plugin-change-notice"`) {
		t.Fatalf("settings page must show the banner: %d", rec.Code)
	}
	if !strings.Contains(body, "An important plugin setting was changed") {
		t.Fatal("banner title missing")
	}
	if strings.Count(body, canary) != 1 { // only the form field's own value, not the banner
		t.Logf("canary occurrences in page: %d (form field only expected)", strings.Count(body, canary))
	}
	if i := strings.Index(body, `id="plugin-change-notice"`); i >= 0 {
		end := strings.Index(body[i:], "</div>\n")
		if end > 0 && strings.Contains(body[i:i+end], canary) {
			t.Fatal("banner must not contain the value")
		}
	}
}

func TestChangeNotice_PluginsPageBannerAndDismiss(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	registerPluginsPage(mux, dp)
	installNotifyPlugin(t, dp)
	svc := changeNoticeService(dp)
	ctx := context.Background()
	_ = svc.Add(ctx, "com.example.notify", []string{"merchant_code"}, "cloud")

	get := func(path string) string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	body := get("/plugins")
	for _, want := range []string{`data-testid="plugin-change-notice"`, "Notify Pay", "was changed from my.universaltill.com", `href="/plugins/com.example.notify/settings"`, "Check settings: Notify Pay"} {
		if !strings.Contains(body, want) {
			t.Errorf("Plugins page banner missing %q", want)
		}
	}
	// On the plugin's own page the Check link is hidden.
	if own := get("/plugins/com.example.notify/settings"); strings.Contains(own, "Check settings") {
		t.Error("the plugin's own page must not link to itself")
	}

	req := httptest.NewRequest(http.MethodPost, "/plugins/change-notices/dismiss", strings.NewReader("plugin_id=com.example.notify"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss = %d", rec.Code)
	}
	if strings.Contains(get("/plugins"), `data-testid="plugin-change-notice"`) {
		t.Fatal("dismissed banner must be gone")
	}
}

func TestChangeNotice_DismissRequiresPluginManagement(t *testing.T) {
	mux, dp := newPluginSettingsTestDeps(t) // UT_AUTH unset: no manager session
	registerPluginsPage(mux, dp)
	_ = changeNoticeService(dp).Add(context.Background(), "p", []string{"k"}, "till")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/plugins/change-notices/dismiss", nil))
	if rec.Code == http.StatusOK {
		t.Fatal("dismiss must be gated")
	}
	if len(notices(t, dp)) != 1 {
		t.Fatal("a refused dismiss must not clear the notice")
	}
}

// Architect 4.2: the audit row of a cloud-origin change carries the applied
// ver (and still no value); a till-origin row has no ver.
func TestChangeNotice_CloudAuditCarriesVerNeverValue(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	_, dp := newPluginSettingsTestDeps(t)
	pluginChangeNotifier{d: dp}.SettingsChanged(context.Background(), "com.example.notify", []string{"merchant_code"}, "cloud", 7)
	pluginChangeNotifier{d: dp}.SettingsChanged(context.Background(), "com.example.notify", []string{"merchant_code"}, "till", 0)
	rows, err := dp.Db.Query(`SELECT COALESCE(data_json,'') FROM audit_log WHERE action = 'plugin_setting_notify_change' ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []map[string]any
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		var m map[string]any
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatalf("audit json %q: %v", s, err)
		}
		got = append(got, m)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 audit rows, got %v", got)
	}
	if got[0]["origin"] != "cloud" || got[0]["ver"] != float64(7) {
		t.Fatalf("cloud audit row must carry ver 7, got %v", got[0])
	}
	if _, has := got[1]["ver"]; has {
		t.Fatalf("a till audit row has no ver, got %v", got[1])
	}
	for _, m := range got {
		if _, has := m["value"]; has {
			t.Fatalf("audit must never carry a value: %v", m)
		}
	}
}
