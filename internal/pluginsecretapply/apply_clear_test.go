package pluginsecretapply

import (
	"context"
	"errors"
	"testing"

	"github.com/universaltill/universal-till/internal/plugins"
)

func clearApplier(local int64, origin string) (*Applier, *fakeSettings) {
	fs := &fakeSettings{local: map[string]int64{"k": local}, origin: map[string]string{"k": origin}}
	d := Declared{Installed: true, Settings: map[string]Decl{"k": {Type: plugins.SettingTypeSecret, Scope: "global"}}}
	return &Applier{Settings: fs, Manifest: fakeManifest{d: d}, StoreID: func() string { return "s" }}, fs
}

func TestApplyClear_WritesBlankAtTheCloudVersion(t *testing.T) {
	a, fs := clearApplier(2, "cloud")
	msg, err := a.ApplyClear(context.Background(), Directive{PluginID: "p", SettingKey: "k", Ver: 5})
	if err != nil || msg != "applied" {
		t.Fatalf("msg=%q err=%v", msg, err)
	}
	if len(fs.saved) != 1 || fs.saved[0].ver != 5 || fs.saved[0].writes[0].ValueJSON != `""` {
		t.Fatalf("saved = %+v", fs.saved)
	}
}

func TestApplyClear_NeverClearsAKeyTypedAfterTheRevoke(t *testing.T) {
	a, fs := clearApplier(9, "till") // the till typed a newer key
	_, err := a.ApplyClear(context.Background(), Directive{PluginID: "p", SettingKey: "k", Ver: 5})
	if err == nil || len(fs.saved) != 0 {
		t.Fatalf("a newer local key was cleared: err=%v saved=%v", err, fs.saved)
	}
}

func TestApplyClear_RefusesAReservedOrUndeclaredKey(t *testing.T) {
	a, _ := clearApplier(0, "till")
	for _, key := range []string{"ver", "nope"} {
		if _, err := a.ApplyClear(context.Background(), Directive{PluginID: "p", SettingKey: key, Ver: 5}); err == nil {
			t.Fatalf("%s cleared", key)
		}
	}
	if _, err := a.ApplyClear(context.Background(), Directive{PluginID: "p", SettingKey: "k", Ver: 0}); err == nil {
		t.Fatal("ver 0 accepted")
	}
	_ = errors.Is
}
