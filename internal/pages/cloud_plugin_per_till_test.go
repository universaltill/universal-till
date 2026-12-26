package pages

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#7436: the shared per-till vector through the REAL wiring (verified
// manifest, repositories, reader registry, audit). Only the plugin's answer,
// the clock and the till's own device id are fakes.

type perTillEnv struct {
	dp    *common.Deps
	rt    *perTillRuntime
	cases map[string]cloudsync.PerTillDirective
	reply string
	asked []string
	hold  chan struct{}
}

const perTillPlugin = "com.example.pay"

func newPerTillEnv(t *testing.T) *perTillEnv {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	_, dp := newPluginSettingsTestDeps(t)
	raw, err := os.ReadFile(filepath.Join("internal", "pluginsecretapply", "testdata", "plugin-per-till-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Store string `json:"store_external_id"`
		Tills []struct {
			DeviceID string `json:"device_id"`
			SK       string `json:"recipient_sk"`
		} `json:"tills"`
		Cases []struct {
			Name        string `json:"name"`
			DirectiveID string `json:"directive_id"`
			Key         string `json:"setting_key"`
			Action      string `json:"action"`
			Sealed      string `json:"secret_sealed"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	pub := installSignedManifest(t, plugins.Manifest{ID: perTillPlugin, Name: "Pay", Version: "1.0", Entrypoint: "./plugin.wasm",
		Runtime: "wasm", CanonicalType: "page", DeviceArch: "any",
		Permissions:   []string{"events:receive"},
		Settings:      []plugins.ManifestSetting{{Key: "location_label", Type: "text", Scope: "register", NotifyOnChange: true}},
		SettingsTests: []plugins.ManifestSettingsTest{{ID: "connection", Label: "pay.test"}},
		Hooks:         []plugins.ManifestHook{{Event: plugins.SettingsActionAskEvent}, {Event: plugins.SettingsTestAskEvent}},
		Actions: []plugins.ManifestAction{{ID: "pair_reader", Label: "pay.pair", OwnerOnly: true, Messages: []string{"pay.paired"},
			Input: []plugins.ManifestActionInput{{Key: "pairing_code", Type: "text", Label: "pay.code", Required: true, MaxLen: 12}}}},
	}, false)
	dp.Cfg.Marketplace = config.MarketplaceConfig{PublicKey: pub, StoreID: v.Store}
	for _, q := range []string{
		`INSERT INTO plugin_catalog(id,version,name,description,runtime,entrypoint,package_url,sha256,author,website,tags_json,is_deprecated,min_pos_version,api_version,published_at) VALUES('com.example.pay','1.0','F','d','wasm','entry','url','sha','a','s','[]',0,'0.0.0','1',datetime('now'))`,
		`INSERT INTO plugins(id,name,version,entrypoint,is_active) VALUES('com.example.pay','F','1.0','entry',1)`,
		`INSERT INTO plugin_hooks(id,plugin_id,event,action,is_active) VALUES('h1','com.example.pay','payment.paycard.readers','x',1)`,
	} {
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	sk, _ := hex.DecodeString(v.Tills[0].SK)
	kp := filepath.Join(t.TempDir(), "secrets", "directive-x25519.key")
	if err := os.MkdirAll(filepath.Dir(kp), 0o700); err != nil || os.WriteFile(kp, sk, 0o600) != nil {
		t.Fatal("key setup")
	}
	if _, _, err := verifiedManifest(context.Background(), dp, perTillPlugin); err != nil {
		t.Fatal(err)
	}
	e := &perTillEnv{dp: dp, cases: map[string]cloudsync.PerTillDirective{}, reply: `{"ok":true,"message":"pay.paired"}`}
	for _, c := range v.Cases {
		e.cases[c.Name] = cloudsync.PerTillDirective{DirectiveID: c.DirectiveID, PluginID: perTillPlugin, Name: c.Key + c.Action, SecretSealed: c.Sealed}
	}
	e.rt = newPerTillRuntime(dp, directivekey.NewAt(kp))
	e.rt.per.Now = func() time.Time { return time.Unix(1796550000, 0) } // fixed-date:ok the vector's clock
	e.rt.per.DeviceID = func() string { return v.Tills[0].DeviceID }
	e.rt.per.Ask = func(_ context.Context, plugin, event string, payload any) ([]byte, bool, error) {
		if e.hold != nil {
			<-e.hold
		}
		b, _ := json.Marshal(payload)
		e.asked = append(e.asked, plugin+" "+event+" "+string(b))
		return []byte(e.reply), true, nil
	}
	return e
}

func (e *perTillEnv) register(t *testing.T) (value string, ver int64, origin string) {
	t.Helper()
	repo := data.NewPluginRepo(e.dp.Db)
	rows, err := repo.ListPluginSettings(context.Background(), perTillPlugin)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Key == "location_label" {
			if r.Scope != "register" {
				t.Fatalf("a %s row was written", r.Scope)
			}
			value, ver, origin = r.ValueJSON, r.Ver, r.Origin
		}
	}
	return value, ver, origin
}

// run starts the action and waits until its worker is done.
func (e *perTillEnv) run(t *testing.T, name string) data.DirectiveResult {
	t.Helper()
	done := make(chan struct{})
	state, reason := e.rt.startAction(context.Background(), e.cases[name], func() { close(done) })
	if state != cloudsync.PluginActionStarted {
		t.Fatalf("start = %v %q", state, reason)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the worker never finished")
	}
	res, _, err := data.NewDirectiveResultsRepo(e.dp.Db).Get(context.Background(), e.cases[name].DirectiveID)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestPerTillSetting_ThroughTheWiring(t *testing.T) {
	e := newPerTillEnv(t)
	msg, err := e.rt.setValue(context.Background(), e.cases["setting_ok"])
	if err != nil || msg != "applied" {
		t.Fatalf("apply %q %v", msg, err)
	}
	if v, ver, origin := e.register(t); v != `"Front counter"` || ver != 4 || origin != "cloud" {
		t.Fatalf("row %s ver %d origin %s", v, ver, origin)
	}
	var n int
	if err := e.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'plugin_setting_cloud_applied' AND data_json LIKE '%register%' AND data_json NOT LIKE '%Front counter%'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit rows %d err %v, want one without the value", n, err)
	}
	if _, err := e.rt.setValue(context.Background(), e.cases["setting_second_till_ok"]); err == nil || err.Error() != "kid_mismatch" {
		t.Fatalf("another till's blob: %v", err)
	}
	// The till edits its own row; the next cloud write based on ver 4 loses.
	if _, err := data.NewPluginRepo(e.dp.Db).SavePluginSettingsBatch(context.Background(), perTillPlugin,
		[]data.PluginSettingWrite{{Key: "location_label", Scope: "register", ValueJSON: `"Bar"`}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.rt.setValue(context.Background(), e.cases["setting_ok"]); err == nil || err.Error() != "stale_version" && err.Error() != "conflict" {
		t.Fatalf("an old write over a till edit: %v", err)
	}
	if v, _, _ := e.register(t); v != `"Bar"` {
		t.Fatalf("the till's edit was overwritten: %s", v)
	}
}

func TestPluginAction_PairsAReaderAndWrites(t *testing.T) {
	e := newPerTillEnv(t)
	e.reply = `{"ok":true,"message":"pay.paired","writes":{"location_label":"Front"},"reader":{"method":"paycard","ref":"rdr_1","label":"Front"}}`
	res := e.run(t, "action_ok")
	if res.Status != "applied" || res.Data != `{"ok":true,"message_key":"pay.paired","writes":[{"key":"location_label","ver":2}]}` {
		t.Fatalf("result %+v", res)
	}
	if len(e.asked) != 1 || e.asked[0] != `com.example.pay ui.settings.action.ask {"action":"pair_reader","input":{"pairing_code":"7K3QX9"}}` {
		t.Fatalf("asked %v", e.asked)
	}
	if v, _, origin := e.register(t); v != `"Front"` || origin != "till" {
		t.Fatalf("row %s origin %s", v, origin)
	}
	readers, err := data.NewCardReaderRepo(e.dp.Db).ListActiveByMethod(context.Background(), "paycard")
	if err != nil || len(readers) != 1 || readers[0].ReaderRef != "rdr_1" || readers[0].PluginID != perTillPlugin {
		t.Fatalf("readers %+v err %v", readers, err)
	}
	var all string
	if err := e.dp.Db.QueryRow(`SELECT COALESCE(group_concat(data_json),'') FROM audit_log WHERE entity_id = 'com.example.pay'`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(all, "7K3QX9") || !strings.Contains(all, "pair_reader") {
		t.Fatalf("audit %s: want the action id and never the pairing code", all)
	}
	// An owner_only action and a notify_on_change setting leave a till notice.
	if err := e.dp.Db.QueryRow(`SELECT COALESCE(group_concat(data_json),'') FROM audit_log WHERE action = 'plugin_setting_notify_change'`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(all, "location_label") || !strings.Contains(all, "action:pair_reader") {
		t.Fatalf("change notice %s", all)
	}
	// The same directive again: the marker exists, nothing runs.
	if state, _ := e.rt.startAction(context.Background(), e.cases["action_ok"], func() { t.Error("done called") }); state == cloudsync.PluginActionStarted {
		t.Fatal("a finished action ran again")
	}
	if len(e.asked) != 1 {
		t.Fatal("asked twice")
	}
}

// Review (2026-12-24, low): pairing a reader the shop removed earlier brings
// it back; it never reports success while the reader stays removed.
func TestPluginAction_PairingARemovedReaderRestoresIt(t *testing.T) {
	e := newPerTillEnv(t)
	repo := data.NewCardReaderRepo(e.dp.Db)
	ctx := context.Background()
	if _, err := repo.AddDiscovered(ctx, data.DiscoveredReader{MethodKey: "paycard", PluginID: perTillPlugin, ReaderRef: "rdr_1", Name: "Old"}); err != nil {
		t.Fatal(err)
	}
	old, err := repo.GetByRef(ctx, "paycard", "rdr_1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.SoftRemove(ctx, old.ID); err != nil {
		t.Fatal(err)
	}
	e.reply = `{"ok":true,"message":"pay.paired","reader":{"method":"paycard","ref":"rdr_1","label":"Front"}}`
	if res := e.run(t, "action_ok"); res.Status != "applied" {
		t.Fatalf("result %+v", res)
	}
	readers, err := repo.ListActiveByMethod(ctx, "paycard")
	if err != nil || len(readers) != 1 || readers[0].ReaderRef != "rdr_1" {
		t.Fatalf("paired, but the reader is still removed: %+v %v", readers, err)
	}
}

func TestPluginAction_ForeignPaymentMethodIsNotPaired(t *testing.T) {
	for _, method := range []string{"othercard", data.PaymentMethodCardExternal} {
		e := newPerTillEnv(t)
		e.reply = `{"ok":true,"message":"pay.paired","writes":{"location_label":"x"},"reader":{"method":"` + method + `","ref":"rdr_1","label":"Front"}}`
		res := e.run(t, "action_ok")
		if res.Status != "failed" || res.Message != "invalid_value" || res.Data != `{"ok":false,"message_key":"plugin.action.reader_not_added"}` {
			t.Fatalf("%s: result %+v", method, res)
		}
		if v, _, _ := e.register(t); v != "" {
			t.Fatalf("%s: a refused answer wrote %s", method, v)
		}
	}
}

func TestPluginAction_TestConnectionAndSlots(t *testing.T) {
	e := newPerTillEnv(t)
	e.reply, e.hold = `{"ok":false}`, make(chan struct{})
	done := make(chan struct{})
	if s, r := e.rt.startAction(context.Background(), e.cases["action_test_ok"], func() { close(done) }); s != cloudsync.PluginActionStarted {
		t.Fatal(s, r)
	}
	id := e.cases["action_test_ok"].DirectiveID
	if !e.rt.running(id) {
		t.Fatal("not running")
	}
	if s, _ := e.rt.startAction(context.Background(), e.cases["action_ok"], func() {}); s != cloudsync.PluginActionBusy {
		t.Fatalf("a second action of the same plugin: %v, want busy", s)
	}
	if _, found, _ := data.NewDirectiveResultsRepo(e.dp.Db).Get(context.Background(), e.cases["action_ok"].DirectiveID); found {
		t.Fatal("a busy action left a marker: it would never run")
	}
	close(e.hold)
	<-done
	if e.rt.running(id) {
		t.Fatal("the slot was not freed before done")
	}
	res, _, _ := data.NewDirectiveResultsRepo(e.dp.Db).Get(context.Background(), id)
	if res.Status != "applied" || res.Message != "" || res.Data != `{"ok":false,"message_key":"plugin.action.failed"}` {
		t.Fatalf("result %+v", res)
	}
	if len(e.asked) != 1 || e.asked[0] != `com.example.pay ui.settings.test.ask {"test":"connection"}` {
		t.Fatalf("asked %v", e.asked)
	}
}

func TestPluginAction_RefusedBeforeTheAsk(t *testing.T) {
	e := newPerTillEnv(t)
	in := e.cases["action_ok"]
	in.SecretSealed = e.cases["setting_second_till_ok"].SecretSealed // sealed to another till
	s, reason := e.rt.startAction(context.Background(), in, func() {})
	if s != cloudsync.PluginActionRefused || reason != "kid_mismatch" || len(e.asked) != 0 {
		t.Fatalf("%v %q asked %v", s, reason, e.asked)
	}
}
