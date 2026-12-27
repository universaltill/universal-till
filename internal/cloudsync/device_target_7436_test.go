package cloudsync

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// ut-docs#7436 slice 2: set_till_plugin_setting and run_plugin_action are
// any-till, device-targeted types. With no hook wired the own-device directive
// ends terminal "failed" (shop-config-v1 §4.4 "Old till").

var plugin7436Types = []string{"set_till_plugin_setting", "run_plugin_action"}

const canary7436 = "CANARY-SEAL-7436"

func TestDeviceTargetedTypes_Exactly7436(t *testing.T) {
	want := map[string]bool{
		"rename_till": true, "print_report": true, "kiosk_unlock": true,
		"set_till_plugin_setting": true, "run_plugin_action": true,
		"test_print": true, "start_update": true, // ut-docs#8963
		"set_printer": true, "find_printers": true, "set_station_printer": true,
		"find_card_readers": true, "add_card_reader": true, "change_card_reader": true, "remove_card_reader": true,
	}
	if len(deviceTargetedTypes) != len(want) {
		t.Fatalf("deviceTargetedTypes = %v, want %v", deviceTargetedTypes, want)
	}
	for k := range want {
		if !deviceTargetedTypes[k] {
			t.Errorf("deviceTargetedTypes lacks %s", k)
		}
	}
	for _, ty := range plugin7436Types {
		if mainTillOnlyTypes[ty] {
			t.Errorf("%s must not be main-till only", ty)
		}
	}
	if !mainTillOnlyTypes["set_plugin_secret"] {
		t.Error("set_plugin_secret must stay main-till only")
	}
}

// ut-docs#8963: set_till_setting may name one till (a per-till setting of an
// additional till); without a device it is the main till's, as before.
func TestDeviceTargetSkipReason_SetTillSettingIsOptionallyTargeted(t *testing.T) {
	orig := ownDeviceID
	t.Cleanup(func() { ownDeviceID = orig })
	ownDeviceID = func() string { return "dev-self" }
	for dev, want := range map[string]string{"": "", "dev-self": "", "dev-other": "addressed to another till"} {
		p := map[string]any{"key": "delivery.sound", "value": "off"}
		if dev != "" {
			p["device_id"] = dev
		}
		if got := deviceTargetSkipReason(directive{ID: "x1", Type: "set_till_setting", Payload: p}); got != want {
			t.Errorf("device %q: %q, want %q", dev, got, want)
		}
	}
}

func TestDeviceTargetSkipReason_PluginPerTillTypes(t *testing.T) {
	orig := ownDeviceID
	t.Cleanup(func() { ownDeviceID = orig })
	ownDeviceID = func() string { return "dev-self" }
	for _, ty := range plugin7436Types {
		d := func(dev any) directive {
			p := map[string]any{"plugin_id": "p"}
			if dev != nil {
				p["device_id"] = dev
			}
			return directive{ID: "x1", Type: ty, Payload: p}
		}
		for name, tc := range map[string]struct {
			d    directive
			want string
		}{
			"own":        {d("dev-self"), ""},
			"padded":     {d(" dev-self "), ""},
			"other":      {d("dev-other"), "addressed to another till"},
			"blank":      {d(""), "addressed to another till"},
			"absent":     {d(nil), "addressed to another till"},
			"non-string": {d(7.0), "addressed to another till"},
		} {
			if got := deviceTargetSkipReason(tc.d); got != tc.want {
				t.Errorf("%s/%s: %q, want %q", ty, name, got, tc.want)
			}
		}
		ownDeviceID = func() string { return "" }
		if got := deviceTargetSkipReason(d("dev-self")); got != "this till's own device id is not known yet" {
			t.Errorf("%s: own id unknown: %q", ty, got)
		}
		ownDeviceID = func() string { return "dev-self" }
	}
}

func TestApplyPluginPerTillTypesFailUnwired(t *testing.T) {
	boom := Hooks{
		SetSetting: func(context.Context, string, string) (string, error) {
			t.Fatal("SetSetting called")
			return "", nil
		},
		SetPluginSecret: func(context.Context, PluginSecretDirective) (string, error) {
			t.Fatal("SetPluginSecret called")
			return "", nil
		},
	}
	// run_plugin_action never reaches apply (handlePluginAction, asynchronous);
	// its unwired outcome is pinned by TestTickPluginPerTillTypesOnlyForOwnDevice.
	for _, ty := range []string{typePerTillValue} {
		d := directive{ID: "x1", Type: ty, Payload: map[string]any{
			"device_id": "dev-self", "plugin_id": "p", "setting_key": "k", "action": "a",
			"secret_sealed": canary7436,
		}}
		status, msg := apply(context.Background(), d, boom)
		if status != "failed" || msg != ty+" is not supported on this till" {
			t.Errorf("%s: %q %q", ty, status, msg)
		}
		if strings.Contains(msg, canary7436) {
			t.Errorf("%s: message leaks the seal", ty)
		}
	}
}

func TestTickPluginPerTillTypesOnlyForOwnDevice(t *testing.T) {
	orig := ownDeviceID
	ownDeviceID = func() string { return "dev-self" }
	t.Cleanup(func() { ownDeviceID = orig })
	resetTargetSkipLog()
	t.Cleanup(resetTargetSkipLog)

	for _, role := range []struct{ name, primary string }{{"main till", ""}, {"satellite", "http://10.0.0.2:8080"}} {
		for _, ty := range plugin7436Types {
			for _, tc := range []struct {
				name      string
				deviceID  any
				wantPosts int
			}{
				{"own device", "dev-self", 1},
				{"other device", "dev-other", 0},
				{"blank device", "", 0},
				{"absent device", nil, 0},
			} {
				t.Run(role.name+"/"+ty+"/"+tc.name, func(t *testing.T) {
					payload := map[string]any{"plugin_id": "p", "secret_sealed": canary7436}
					if tc.deviceID != nil {
						payload["device_id"] = tc.deviceID
					}
					cloud := &fakeCloud{directives: []map[string]any{
						{"id": "x1", "type": ty, "payload": payload},
					}}
					srv := httptest.NewServer(cloud.handler())
					defer srv.Close()
					db := testDB(t)
					if role.primary != "" {
						if _, err := db.Exec(`INSERT INTO settings (key, value) VALUES ('sync.primary_url', ?)`, role.primary); err != nil {
							t.Fatal(err)
						}
					}
					if err := Tick(context.Background(), testCfg(srv.URL), db, Hooks{}); err != nil {
						t.Fatalf("tick: %v", err)
					}
					if len(cloud.results) != tc.wantPosts {
						t.Fatalf("result posts = %+v, want %d", cloud.results, tc.wantPosts)
					}
					if tc.wantPosts == 1 {
						if cloud.results[0]["status"] != "failed" {
							t.Fatalf("result = %+v, want failed", cloud.results[0])
						}
						b, _ := json.Marshal(cloud.results[0])
						if strings.Contains(string(b), canary7436) {
							t.Fatal("result leaks the seal")
						}
					}
				})
			}
		}
	}
}
