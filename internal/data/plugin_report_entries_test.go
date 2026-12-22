package data

import (
	"context"
	"testing"
)

// ADR-0280 §3.1/§3.4: report plugins (runtime none) are read for the reports
// library straight from plugin_entries; only an active, non-revoked plugin
// counts. Their entries never reach the data-export picker.
func seedReportPlugins(t *testing.T, exec func(string)) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO plugins(id,name,version,runtime,entrypoint,is_active) VALUES('rep.on','Busy hours','1.0.0','none','',1)`,
		`INSERT INTO plugin_entries(id,plugin_id,type,key,label,config_json,is_active) VALUES('re1','rep.on','report','busy_hours','Busy hours','{"definition":{}}',1)`,
		`INSERT INTO plugins(id,name,version,runtime,entrypoint,is_active) VALUES('rep.off','Off','1.0.0','none','',0)`,
		`INSERT INTO plugin_entries(id,plugin_id,type,key,label,config_json,is_active) VALUES('re2','rep.off','report','off','Off','{"definition":{}}',1)`,
		`INSERT INTO plugins(id,name,version,runtime,entrypoint,is_active,install_state) VALUES('rep.revoked','Rev','1.0.0','none','',1,'revoked')`,
		`INSERT INTO plugin_entries(id,plugin_id,type,key,label,config_json,is_active) VALUES('re3','rep.revoked','report','rev','Rev','{"definition":{}}',1)`,
		`INSERT INTO plugins(id,name,version,runtime,entrypoint,is_active) VALUES('exp.wasm','Z export','1.0.0','wasm','p.wasm',1)`,
		`INSERT INTO plugin_entries(id,plugin_id,type,key,label,config_json,is_active) VALUES('re4','exp.wasm','report','z','Z','{"entities":["sales"]}',1)`,
	} {
		exec(q)
	}
}

func TestListReportEntries_ActiveDeclarativeOnly(t *testing.T) {
	ctx := context.Background()
	db := newPluginRepoTestDB(t)
	seedReportPlugins(t, func(q string) {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	})
	rows, err := NewPluginRepo(db).ListReportEntries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].PluginID != "rep.on" || rows[0].Key != "busy_hours" || rows[0].PluginName != "Busy hours" ||
		rows[0].Version != "1.0.0" || rows[0].ConfigJSON != `{"definition":{}}` {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestExportPicker_SkipsDeclarativeReports(t *testing.T) {
	ctx := context.Background()
	db := newPluginRepoTestDB(t)
	seedReportPlugins(t, func(q string) {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	})
	rows, err := NewPluginRepo(db).ListExportEntries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].PluginID != "exp.wasm" {
		t.Fatalf("export picker = %+v, want only the wasm export plugin's report entry", rows)
	}
}
