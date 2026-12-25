package data

import (
	"context"
	"testing"
)

func TestDirectiveResults_RunningMarker(t *testing.T) {
	ctx := context.Background()
	_, r := openDirectiveResultsRepo(t)
	if ok, err := r.Begin(ctx, "d1", "run_plugin_action"); err != nil || !ok {
		t.Fatalf("begin: %v %v", ok, err)
	}
	if ok, _ := r.Begin(ctx, "d1", "run_plugin_action"); ok {
		t.Fatal("a second begin of the same id must not run again")
	}
	if g, _, _ := r.Get(ctx, "d1"); g.Status != DirectiveStatusRunning {
		t.Fatalf("status %q", g.Status)
	}
	if ok, err := r.Interrupt(ctx, "d1", "action_interrupted", `{"ok":false}`); err != nil || !ok {
		t.Fatalf("interrupt: %v %v", ok, err)
	}
	if g, _, _ := r.Get(ctx, "d1"); g.Status != "failed" || g.Message != "action_interrupted" || g.Data != `{"ok":false}` {
		t.Fatalf("after interrupt %+v", g)
	}
	if ok, _ := r.Interrupt(ctx, "d1", "x", ""); ok {
		t.Fatal("a finished result was overwritten")
	}
	// A finished run is never overwritten by Save either.
	if err := r.Save(ctx, DirectiveResult{DirectiveID: "d1", Status: "applied"}); err != nil {
		t.Fatal(err)
	}
	if g, _, _ := r.Get(ctx, "d1"); g.Status != "failed" {
		t.Fatalf("Save overwrote the result: %+v", g)
	}
}

func TestFinishPluginAction_WritesAndResultAreOne(t *testing.T) {
	ctx := context.Background()
	dbo, _ := openDirectiveResultsRepo(t)
	db := dbo.DB
	pgPlugin(t, dbo, "com.example.pay", 1)
	r, p := NewDirectiveResultsRepo(db), NewPluginRepo(db)
	writes := []PluginSettingWrite{{Key: "label", Scope: "register", ValueJSON: `"Front"`}}
	data := func(v map[string]int64) string {
		if v["label"] == 0 {
			t.Errorf("versions %v", v)
		}
		return `{"ok":true}`
	}
	// No marker: nothing may be written (another run already finished it).
	if _, err := p.FinishPluginAction(ctx, "com.example.pay", writes, DirectiveResult{DirectiveID: "d1", Status: "applied"}, data); err == nil {
		t.Fatal("finish without a marker succeeded")
	}
	if _, found, _ := p.GetPluginSetting(ctx, "com.example.pay", "label"); found {
		t.Fatal("the write outlived the refused result")
	}
	if _, err := r.Begin(ctx, "d1", "run_plugin_action"); err != nil {
		t.Fatal(err)
	}
	changed, err := p.FinishPluginAction(ctx, "com.example.pay", writes, DirectiveResult{DirectiveID: "d1", Status: "applied"}, data)
	if err != nil || len(changed) != 1 {
		t.Fatalf("finish: %v %v", changed, err)
	}
	if g, _, _ := r.Get(ctx, "d1"); g.Status != "applied" || g.Data != `{"ok":true}` {
		t.Fatalf("result %+v", g)
	}
	ver, origin, _, err := p.PluginSettingScopedVer(ctx, "com.example.pay", "label", "register")
	if err != nil || ver != 2 || origin != PluginSettingOriginTill {
		t.Fatalf("register row ver %d origin %q err %v, want 2 till", ver, origin, err)
	}
	if v, _, _, _ := p.PluginSettingScopedVer(ctx, "com.example.pay", "label", "global"); v != 0 {
		t.Fatalf("a global row appeared at ver %d", v)
	}
}

// The register rule reads the register row inside the write transaction.
func TestSaveRegisterSettingsChecked_ReadsTheRegisterRow(t *testing.T) {
	ctx := context.Background()
	dbo, _ := openDirectiveResultsRepo(t)
	db := dbo.DB
	pgPlugin(t, dbo, "com.example.pay", 1)
	p := NewPluginRepo(db)
	if err := p.UpsertPluginSetting(ctx, "com.example.pay", "label", `"shop"`); err != nil { // global ver 2
		t.Fatal(err)
	}
	var seen int64 = -1
	_, err := p.SavePluginSettingsBatchCheckedScope(ctx, "com.example.pay", "register",
		[]PluginSettingWrite{{Key: "label", Scope: "register", ValueJSON: `"x"`, Meta: &PluginSettingMeta{Ver: 4, Origin: PluginSettingOriginCloud}}},
		func(meta func(string) (int64, string, error)) error { seen, _, _ = meta("label"); return nil })
	if err != nil || seen != 0 {
		t.Fatalf("saw ver %d err %v, want 0: this till has no register row yet", seen, err)
	}
}
