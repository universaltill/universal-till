package pluginsecretapply

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/plugins"
)

// Per-till directives (shop-config-v1 4.4/4.5, ut-docs#7436). The vector is
// byte-identical in ut-docs and ut-cloud: change all three together.
const perTillVectorSHA = "849dc084450a6f829af756c8f187e61d3a1060ebb80188d213703d0778617df2"

type perTillVector struct {
	Store    string `json:"store_external_id"`
	PluginID string `json:"plugin_id"`
	Tills    []struct {
		DeviceID string `json:"device_id"`
		SK       string `json:"recipient_sk"`
	} `json:"tills"`
	Cases []struct {
		Name        string          `json:"name"`
		Type        string          `json:"type"`
		OpenedBy    int             `json:"opened_by"`
		Now         int64           `json:"now"`
		DirectiveID string          `json:"directive_id"`
		Key         string          `json:"setting_key"`
		Action      string          `json:"action"`
		Plaintext   json.RawMessage `json:"plaintext"`
		Sealed      string          `json:"secret_sealed"`
		Want        string          `json:"want"`
	} `json:"cases"`
}

func loadPerTill(t *testing.T) perTillVector {
	t.Helper()
	raw, err := os.ReadFile("testdata/plugin-per-till-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != perTillVectorSHA {
		t.Fatalf("contract vector changed (sha256 %x): update ut-docs, universal-till and ut-cloud together", sum)
	}
	var v perTillVector
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func payManifest() *plugins.Manifest {
	return &plugins.Manifest{
		Settings: []plugins.ManifestSetting{
			{Key: "location_label", Type: "text", Scope: "register", NotifyOnChange: true},
			{Key: "screen_label", Type: "text", Scope: "register"},
			{Key: "merchant", Type: "text", Scope: "global"},
			{Key: "till_token", Type: "text", Scope: "register"},
			{Key: "till_secret", Type: "secret", Scope: "register"},
		},
		SettingsTests: []plugins.ManifestSettingsTest{{ID: "connection", Label: "l"}, {ID: "rec", Label: "l", Record: true}},
		Hooks:         []plugins.ManifestHook{{Event: plugins.SettingsActionAskEvent}, {Event: plugins.SettingsTestAskEvent}},
		Actions: []plugins.ManifestAction{{ID: "pair_reader", Label: "l", Messages: []string{"pay.paired"},
			Input: []plugins.ManifestActionInput{{Key: "pairing_code", Type: "text", Label: "l", Required: true, MaxLen: 12}}},
			{ID: "pair_owner", Label: "l", OwnerOnly: true}},
	}
}

type perTillRig struct {
	p     *PerTill
	set   *fakeSettings
	asked []string
	reply string
	err   error
	note  []string
}

func newPerTillRig(t *testing.T, v perTillVector, till int, now int64) *perTillRig {
	t.Helper()
	r := &perTillRig{set: &fakeSettings{local: map[string]int64{"location_label": 3}, origin: map[string]string{"location_label": "cloud"}}, reply: `{"ok":true}`}
	r.p = &PerTill{Keys: keysFor(t, v.Tills[till].SK), Settings: r.set, StoreID: func() string { return v.Store },
		DeviceID: func() string { return v.Tills[till].DeviceID }, Now: func() time.Time { return time.Unix(now, 0) },
		Manifest: func(context.Context, string) (*plugins.Manifest, bool, error) { return payManifest(), true, nil },
		Ask: func(_ context.Context, plugin, event string, payload any) ([]byte, bool, error) {
			b, _ := json.Marshal(payload)
			r.asked = append(r.asked, plugin+" "+event+" "+string(b))
			return []byte(r.reply), r.reply != "", r.err
		},
		OwnMessage: func(_, key string) bool { return key == "pay.test_ok" },
		Notify:     notifyFunc(func(keys []string) { r.note = append(r.note, keys...) }),
	}
	return r
}

type notifyFunc func(keys []string)

func (f notifyFunc) SettingsChanged(_ context.Context, _ string, keys []string, _ string, _ int64) {
	f(keys)
}

func TestPerTillVector(t *testing.T) {
	v := loadPerTill(t)
	for _, c := range v.Cases {
		t.Run(c.Name, func(t *testing.T) {
			r := newPerTillRig(t, v, c.OpenedBy, c.Now)
			if strings.Contains(c.Name, "clear") {
				r.set.origin["location_label"] = "till"
			}
			d := TillDirective{DirectiveID: c.DirectiveID, PluginID: v.PluginID, Name: c.Key + c.Action, SecretSealed: c.Sealed}
			var err error
			if c.Type == SettingDirectiveType {
				_, err = r.p.ApplySetting(context.Background(), d)
			} else {
				_, err = r.p.PrepareAction(context.Background(), d)
			}
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != c.Want {
				t.Fatalf("got %q, want %q", got, c.Want)
			}
			if c.Type == SettingDirectiveType && c.Want == "" {
				w := r.set.saved[0]
				if len(r.set.saved) != 1 || w.ver != 4 || w.writes[0].Scope != "register" || w.writes[0].Key != "location_label" {
					t.Fatalf("saved %+v, want one register write at ver 4", r.set.saved)
				}
				if len(r.note) != 1 || r.note[0] != "location_label" {
					t.Fatalf("notified %v", r.note)
				}
			}
			if c.Want != "" && len(r.set.saved) != 0 {
				t.Fatal("a refused directive wrote")
			}
		})
	}
	// A blob of one type never opens as the other.
	r := newPerTillRig(t, v, 0, v.Cases[0].Now)
	c := v.Cases[0]
	if _, err := r.p.PrepareAction(context.Background(), TillDirective{DirectiveID: c.DirectiveID, PluginID: v.PluginID, Name: c.Key, SecretSealed: c.Sealed}); err == nil || err.Error() != "open_failed" {
		t.Fatalf("setting blob as action: %v", err)
	}
}

func TestPerTillSetting_Rules(t *testing.T) {
	v := loadPerTill(t)
	base := settingPlain{V: 1, DeviceID: v.Tills[0].DeviceID, Exp: 200, Op: "set", Ver: 5, BaseVer: ptr(int64(3)), Value: ptr("x"), OwnerChecked: true}
	for name, c := range map[string]struct {
		key  string
		mod  func(*settingPlain)
		want string
	}{
		"ok":                {"location_label", nil, ""},
		"other till":        {"location_label", func(p *settingPlain) { p.DeviceID = "device-back" }, "not_allowed"},
		"expired":           {"location_label", func(p *settingPlain) { p.Exp = 99 }, "expired"},
		"global key":        {"merchant", nil, "not_allowed"},
		"credential name":   {"till_token", nil, "not_allowed"},
		"secret type":       {"till_secret", nil, "not_allowed"},
		"undeclared":        {"nope", nil, "setting_not_declared"},
		"older base":        {"location_label", func(p *settingPlain) { p.BaseVer = ptr(int64(2)) }, "conflict"},
		"same ver, other":   {"location_label", func(p *settingPlain) { p.BaseOrigin = ptr("till") }, "conflict"},
		"stale":             {"location_label", func(p *settingPlain) { p.Ver = 3 }, "stale_version"},
		"no value":          {"location_label", func(p *settingPlain) { p.Value = nil }, "open_failed"},
		"clear with value":  {"location_label", func(p *settingPlain) { p.Op = "clear" }, "open_failed"},
		"origin is unknown": {"location_label", func(p *settingPlain) { p.BaseOrigin = ptr("default") }, "open_failed"},
		// Round 2 L1: a money-routing setting needs the cloud's sealed owner mark.
		"money, unchecked": {"location_label", func(p *settingPlain) { p.OwnerChecked = false }, "not_allowed"},
		"plain, unchecked": {"screen_label", func(p *settingPlain) { p.OwnerChecked = false }, ""},
	} {
		r := newPerTillRig(t, v, 0, 100)
		p := base
		if c.mod != nil {
			c.mod(&p)
		}
		_, err := r.p.applySettingPlain(context.Background(), TillDirective{PluginID: v.PluginID, Name: c.key}, p)
		if got := errText(err); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestPrepareAction_Rules(t *testing.T) {
	v := loadPerTill(t)
	for name, c := range map[string]struct {
		action string
		input  map[string]string
		want   string
	}{
		"ok":               {"pair_reader", map[string]string{"pairing_code": "7K3QX9"}, ""},
		"test":             {"test:connection", nil, ""},
		"test with input":  {"test:connection", map[string]string{"a": "b"}, "invalid_value"},
		"record test":      {"test:rec", nil, "action_not_declared"},
		"unknown test":     {"test:none", nil, "action_not_declared"},
		"unknown":          {"reboot", nil, "action_not_declared"},
		"missing input":    {"pair_reader", nil, "invalid_value"},
		"undeclared input": {"pair_reader", map[string]string{"pairing_code": "A", "x": "1"}, "invalid_value"},
		// Review H1: an owner_only action runs only when the cloud sealed its owner check.
		"owner action, unchecked": {"pair_owner", nil, "not_allowed"},
		"owner action, checked":   {"pair_owner+checked", nil, ""},
	} {
		r := newPerTillRig(t, v, 0, 100)
		action, checked := strings.CutSuffix(c.action, "+checked")
		_, err := r.p.prepareActionPlain(context.Background(), TillDirective{PluginID: v.PluginID, Name: action},
			actionPlain{V: 1, DeviceID: v.Tills[0].DeviceID, Exp: 200, Action: action, Input: c.input, OwnerChecked: checked})
		if got := errText(err); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	// The sealed action name must be the one in the clear payload (review T5).
	r := newPerTillRig(t, v, 0, 100)
	if _, err := r.p.prepareActionPlain(context.Background(), TillDirective{PluginID: v.PluginID, Name: "pair_reader"},
		actionPlain{V: 1, DeviceID: v.Tills[0].DeviceID, Exp: 200, Action: "test:connection"}); errText(err) != "open_failed" {
		t.Errorf("another sealed action name: %v, want open_failed", err)
	}
	r = newPerTillRig(t, v, 0, 100)
	r.p.Manifest = func(context.Context, string) (*plugins.Manifest, bool, error) { return nil, false, errors.New("disk") }
	_, err := r.p.prepareActionPlain(context.Background(), TillDirective{PluginID: v.PluginID, Name: "pair_reader"},
		actionPlain{V: 1, DeviceID: v.Tills[0].DeviceID, Exp: 200, Action: "pair_reader"})
	if !errors.Is(err, ErrRetryable) {
		t.Errorf("an unreadable manifest must stay pending, got %v", err)
	}
}

func TestRunAction_Answers(t *testing.T) {
	const canary = "CANARY-sk_live_0123456789"
	v := loadPerTill(t)
	run := func(action, reply string, askErr error) ActionOutcome {
		r := newPerTillRig(t, v, 0, 100)
		r.reply, r.err = reply, askErr
		in := map[string]string{}
		if action == "pair_reader" {
			in["pairing_code"] = "7K3QX9"
		}
		a, err := r.p.prepareActionPlain(context.Background(), TillDirective{PluginID: v.PluginID, Name: action},
			actionPlain{V: 1, DeviceID: v.Tills[0].DeviceID, Exp: 200, Action: action, Input: in, OwnerChecked: action == "pair_owner"})
		if err != nil {
			t.Fatal(err)
		}
		return r.p.RunAction(context.Background(), a)
	}
	for name, c := range map[string]struct {
		action, reply string
		err           error
		reason, msg   string
		ok            bool
		writes        int
	}{
		"ok": {"pair_reader", `{"ok":true,"message":"pay.paired","writes":{"screen_label":"Front"}}`, nil, "", "pay.paired", true, 1},
		// Review H2: a money-routing setting is written only by an owner_only action.
		"money write, plain action": {"pair_reader", `{"ok":true,"writes":{"location_label":"Front"}}`, nil, "invalid_value", "plugin.action.failed", false, 0},
		"money write, owner action": {"pair_owner", `{"ok":true,"writes":{"location_label":"Front"}}`, nil, "", "", true, 1},
		// Review T15: a reader needs a method and a ref, printable and short.
		"reader without ref":    {"pair_owner", `{"ok":true,"reader":{"method":"paycard","ref":"","label":"F"}}`, nil, "action_malformed", "plugin.action.failed", false, 0},
		"reader control char":   {"pair_owner", `{"ok":true,"reader":{"method":"paycard","ref":"r\u0007","label":"F"}}`, nil, "action_malformed", "plugin.action.failed", false, 0},
		"plugin says no":        {"pair_reader", `{"ok":false}`, nil, "", "plugin.action.failed", false, 0},
		"timeout":               {"pair_reader", "", context.DeadlineExceeded, "action_timeout", "plugin.action.timeout", false, 0},
		"no answer":             {"pair_reader", "", nil, "action_malformed", "plugin.action.failed", false, 0},
		"free text":             {"pair_reader", `{"ok":true,"message":"` + canary + `"}`, nil, "action_malformed", "plugin.action.failed", false, 0},
		"unknown field":         {"pair_reader", `{"ok":true,"note":"` + canary + `"}`, nil, "action_malformed", "plugin.action.failed", false, 0},
		"trailing data":         {"pair_reader", `{"ok":true}{}`, nil, "action_malformed", "plugin.action.failed", false, 0},
		"no ok":                 {"pair_reader", `{}`, nil, "action_malformed", "plugin.action.failed", false, 0},
		"write to a global key": {"pair_reader", `{"ok":true,"writes":{"merchant":"x"}}`, nil, "invalid_value", "plugin.action.failed", false, 0},
		"write to a secret":     {"pair_reader", `{"ok":true,"writes":{"till_token":"` + canary + `"}}`, nil, "invalid_value", "plugin.action.failed", false, 0},
		"one bad write":         {"pair_reader", `{"ok":true,"writes":{"screen_label":"x","nope":"y"}}`, nil, "invalid_value", "plugin.action.failed", false, 0},
		"test ok":               {"test:connection", `{"ok":true,"message":"pay.test_ok"}`, nil, "", "pay.test_ok", true, 0},
		"test foreign message":  {"test:connection", `{"ok":true,"message":"` + canary + `"}`, nil, "", "", true, 0},
		"test cannot write":     {"test:connection", `{"ok":true,"writes":{"screen_label":"x"}}`, nil, "action_malformed", "plugin.action.failed", false, 0},
		// Decided 2026-12-24 (ut-docs#7436): pairing a reader moves card payments, so only an owner_only action may.
		"reader, plain action": {"pair_reader", `{"ok":true,"reader":{"method":"paycard","ref":"rdr_1","label":"Front"}}`, nil, "action_malformed", "plugin.action.failed", false, 0},
		"reader from a test":   {"test:connection", `{"ok":true,"reader":{"method":"paycard","ref":"rdr_1","label":"Front"}}`, nil, "action_malformed", "plugin.action.failed", false, 0},
	} {
		got := run(c.action, c.reply, c.err)
		if got.Reason != c.reason || got.MessageKey != c.msg || got.OK != c.ok || len(got.Writes) != c.writes {
			t.Errorf("%s: %+v, want reason %q message %q ok %v writes %d", name, got, c.reason, c.msg, c.ok, c.writes)
		}
		if strings.Contains(got.DataJSON(nil)+got.Reason, "CANARY") {
			t.Errorf("%s: the answer's text left the till", name)
		}
	}
	got := run("pair_owner", `{"ok":true,"reader":{"method":"paycard","ref":"rdr_1","label":"Front"}}`, nil)
	if got.Reader == nil || got.Reader.Ref != "rdr_1" || got.Reader.Method != "paycard" {
		t.Fatalf("reader = %+v", got.Reader)
	}
	out := ActionOutcome{OK: true, MessageKey: "pay.paired"}
	if s := out.DataJSON(map[string]int64{"location_label": 2}); s != `{"ok":true,"message_key":"pay.paired","writes":[{"key":"location_label","ver":2}]}` {
		t.Fatalf("data = %s", s)
	}
}

func TestSlots(t *testing.T) {
	var s Slots
	if !s.Take("d1", "p1") || s.Take("d2", "p1") || !s.Take("d3", "p2") || s.Take("d4", "p3") {
		t.Fatal("want one action per plugin and two per till")
	}
	if !s.Running("d1") || s.Running("d2") {
		t.Fatal("running")
	}
	s.Release("d1")
	if s.Running("d1") || !s.Take("d4", "p3") {
		t.Fatal("a released slot is free again")
	}
}

// Review T14b: an owner_only action that did its job is itself in the notice;
// a plain one or a failed one is not.
func TestNotifyRun_OwnerOnlyAction(t *testing.T) {
	v := loadPerTill(t)
	for name, c := range map[string]struct {
		action string
		ok     bool
		want   string
	}{
		"owner ok":     {"pair_owner", true, "action:pair_owner"},
		"owner failed": {"pair_owner", false, ""},
		"plain ok":     {"pair_reader", true, ""},
	} {
		r := newPerTillRig(t, v, 0, 100)
		in := map[string]string{}
		if c.action == "pair_reader" {
			in["pairing_code"] = "A"
		}
		a, err := r.p.prepareActionPlain(context.Background(), TillDirective{PluginID: v.PluginID, Name: c.action},
			actionPlain{V: 1, DeviceID: v.Tills[0].DeviceID, Exp: 200, Action: c.action, Input: in, OwnerChecked: true})
		if err != nil {
			t.Fatal(err)
		}
		r.p.NotifyRun(context.Background(), a, c.ok, nil)
		if got := strings.Join(r.note, ","); got != c.want {
			t.Errorf("%s: notice %q, want %q", name, got, c.want)
		}
	}
}
