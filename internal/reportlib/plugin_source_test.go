package reportlib

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// ADR-0280 §3.1: report plugins are read from plugin_entries on every list;
// disabling, uninstalling or revoking the plugin takes the report away with
// no hook. Every source but the built-ins needs at least Local Plus.

const pluginDef = `{"id":"staff_week","version":1,"title":"Staff this week","description":"","plans":"local_plus","shop_types":["all"],"catalogue_version":1,"spec":{"dataset":"sales_staff","measures":["net_sales_minor"],"group_by":["staff"],"window":{"preset":"this_week"},"sort":{"by":"net_sales_minor","desc":true},"limit":20,"chart":"bar"}}`

func (r rig) installReportPlugin(t *testing.T, id, key, def string) {
	t.Helper()
	r.exec(t, `INSERT INTO plugin_catalog(id,version,name,runtime,entrypoint,package_url,sha256,min_pos_version,api_version,published_at) VALUES(?,'1.0.0',?,'none','','https://x','00','0.0.0','1','2025-01-01')`, id, "Report "+id)
	r.exec(t, `INSERT INTO plugins(id,name,version,runtime,entrypoint,is_active) VALUES(?,?,?,'none','',1)`, id, "Report "+id, "1.0.0")
	r.exec(t, `INSERT INTO plugin_entries(id,plugin_id,type,key,label,config_json,is_active) VALUES(?,?,'report',?,?,?,1)`,
		id+"-"+key, id, key, key, `{"definition":`+def+`}`)
}

func pluginEntry(es []Entry, id string) (Entry, bool) {
	for _, e := range es {
		if e.Source == SourcePlugin && e.Def.ID == id {
			return e, true
		}
	}
	return Entry{}, false
}

func TestList_PluginSource_ListedWhenActive(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	r.setPlan(t, "local_plus")
	r.installReportPlugin(t, "com.universaltill.report.staff-week", "staff_week", pluginDef)
	es, err := r.lib.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	e, ok := pluginEntry(es, "staff_week")
	if !ok || e.Status != StatusRunnable || e.Key() != "plugin:com.universaltill.report.staff-week:staff_week" || e.PluginName != "Report com.universaltill.report.staff-week" {
		t.Fatalf("plugin entry = %+v (listed %v)", e, ok)
	}
	if _, err := r.lib.Run(context.Background(), e.Key(), RunArgs{}); err != nil {
		t.Fatalf("run plugin report: %v", err)
	}
}

func TestList_PluginSource_GoneWhenDisabled(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	r.setPlan(t, "local_plus")
	r.installReportPlugin(t, "rep.a", "staff_week", pluginDef)
	r.exec(t, `UPDATE plugins SET is_active = 0 WHERE id = 'rep.a'`)
	es, _ := r.lib.List(context.Background())
	if _, ok := pluginEntry(es, "staff_week"); ok {
		t.Fatal("a disabled report plugin is still listed")
	}
}

func TestList_PluginSource_GoneWhenUninstalled(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	r.setPlan(t, "local_plus")
	r.installReportPlugin(t, "rep.a", "staff_week", pluginDef)
	r.exec(t, `DELETE FROM plugin_entries WHERE plugin_id = 'rep.a'`)
	r.exec(t, `DELETE FROM plugins WHERE id = 'rep.a'`)
	es, _ := r.lib.List(context.Background())
	if _, ok := pluginEntry(es, "staff_week"); ok {
		t.Fatal("an uninstalled report plugin is still listed")
	}
	if _, err := r.lib.Run(context.Background(), "plugin:rep.a:staff_week", RunArgs{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("run after uninstall: %v", err)
	}
}

func TestList_PluginSource_GoneWhenRevoked(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	r.setPlan(t, "local_plus")
	r.installReportPlugin(t, "rep.a", "staff_week", pluginDef)
	r.exec(t, `UPDATE plugins SET install_state = 'revoked' WHERE id = 'rep.a'`)
	es, _ := r.lib.List(context.Background())
	if _, ok := pluginEntry(es, "staff_week"); ok {
		t.Fatal("a revoked report plugin is still listed")
	}
}

// A plugin entry that slipped past install checks (an older till's install,
// a hand-edited row) is checked again: unshareable filter, key != id.
func TestList_PluginSource_RecheckedOnEveryList(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	r.setPlan(t, "local_plus")
	r.installReportPlugin(t, "rep.key", "other_key", pluginDef)
	r.installReportPlugin(t, "rep.filter", "staff_week", strings.Replace(pluginDef, `"window"`, `"filters":[{"dim":"staff","values":["st-a"]}],"window"`, 1))
	es, _ := r.lib.List(context.Background())
	for _, e := range es {
		if e.Source == SourcePlugin {
			t.Fatalf("listed %+v", e)
		}
	}
}

func TestList_PaidFloor_PluginOnLocalNeedsPlan(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	r.installReportPlugin(t, "rep.a", "staff_week", strings.Replace(pluginDef, `"plans":"local_plus"`, `"plans":"all"`, 1))
	es, _ := r.lib.List(context.Background())
	e, ok := pluginEntry(es, "staff_week")
	if !ok || e.Status != StatusNeedsPlan || e.NeedPlan != "local_plus" {
		t.Fatalf("plugin on local = %+v (listed %v)", e, ok)
	}
}

func TestList_PaidFloor_ShopOnLocalNeedsPlan(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	d := strings.Replace(pluginDef, `"plans":"local_plus"`, `"plans":"all"`, 1)
	feedRows := shopEntry([]byte(d))
	if err := r.lib.Defs.ReplaceShop(context.Background(), Verify(FeedAnswer{Definitions: []FeedEntry{feedRows}})); err != nil {
		t.Fatal(err)
	}
	es, _ := r.lib.List(context.Background())
	if e := entry(t, es, "staff_week"); e.Source != SourceShop || e.Status != StatusNeedsPlan || e.NeedPlan != "local_plus" {
		t.Fatalf("shop on local = %+v", e)
	}
}

func TestList_PaidFloor_BuiltinAllRunsOnLocal(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	es, _ := r.lib.List(context.Background())
	if e := entry(t, es, "sales_by_staff"); e.Source != SourceBuiltin || e.Status != StatusRunnable {
		t.Fatalf("built-in on local = %+v", e)
	}
	if _, err := r.lib.Run(context.Background(), "builtin:sales_by_staff", RunArgs{}); err != nil {
		t.Fatal(err)
	}
}

// A lapsed or free shop keeps the list and loses the run; nothing is deleted.
func TestRun_RefusedBelowPlan(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	r.installReportPlugin(t, "rep.a", "staff_week", pluginDef)
	if _, err := r.lib.Run(context.Background(), "plugin:rep.a:staff_week", RunArgs{}); !errors.Is(err, ErrNotRunnable) {
		t.Fatalf("run on local: %v", err)
	}
	r.setPlan(t, "local_plus")
	if _, err := r.lib.Run(context.Background(), "plugin:rep.a:staff_week", RunArgs{}); err != nil {
		t.Fatalf("run on local_plus: %v", err)
	}
}
