package pages

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/pluginsettingsreport"
)

// ut-docs#7436 review round 4: the check-in carries plugin_list beside
// plugin_settings: every installed plugin, also one with no settings, and the
// complete marker. Ids and versions only.
func TestDeviceExtra_PluginListNamesEveryInstalledPlugin(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	for _, q := range []string{
		`INSERT INTO plugin_catalog(id,version,name,description,runtime,entrypoint,package_url,sha256,author,website,tags_json,is_deprecated,min_pos_version,api_version,published_at) VALUES('com.example.pay','2.0.0','N','d','none','','url','sha','a','w','[]',0,'0.0.0','1',datetime('now'))`,
		`INSERT INTO plugin_catalog(id,version,name,description,runtime,entrypoint,package_url,sha256,author,website,tags_json,is_deprecated,min_pos_version,api_version,published_at) VALUES('com.example.quiet','1.0.0','N','d','none','','url','sha','a','w','[]',0,'0.0.0','1',datetime('now'))`,
		`INSERT INTO plugins(id,name,version,entrypoint,is_active,install_id) VALUES('com.example.pay','Pay','2.0.0','',1,'0123456789abcdef0123456789abcdef')`,
		`INSERT INTO plugins(id,name,version,entrypoint,is_active) VALUES('com.example.quiet','Quiet','1.0.0','',0)`,
	} {
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	extra := buildCloudHooks(dp, nil).DeviceExtra(ctx)
	raw, err := json.Marshal(extra["plugin_list"])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`{"id":"com.example.pay","version":"2.0.0","install_id":"0123456789abcdef0123456789abcdef"}`, `{"id":"com.example.quiet","version":"1.0.0"}`, `"complete":true`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("plugin_list %s, want it to carry %s", raw, want)
		}
	}
	if !regexp.MustCompile(`"install_id":"[0-9a-f]{32}"`).MatchString(string(raw)) {
		t.Fatalf("plugin_list %s carries no install id", raw)
	}
	if strings.Contains(string(raw), "Pay") {
		t.Fatalf("plugin_list carries more than ids and versions: %s", raw)
	}
}

// Review round 5 L2: one consistent check-in or none: when the plugin list
// cannot be read, the settings report is left out too (the cloud keeps its
// last report and removes nothing).
func TestDeviceExtra_NoPluginListNoSettingsReport(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	orig := collectPluginList
	collectPluginList = func(context.Context, *sql.DB) (pluginsettingsreport.PluginList, error) {
		return pluginsettingsreport.PluginList{}, errors.New("read failed")
	}
	t.Cleanup(func() { collectPluginList = orig })
	extra := buildCloudHooks(dp, nil).DeviceExtra(t.Context())
	if _, ok := extra["plugin_list"]; ok {
		t.Fatal("plugin_list sent after a read error")
	}
	if _, ok := extra["plugin_settings"]; ok {
		t.Fatal("plugin_settings sent without the plugin list")
	}
}
