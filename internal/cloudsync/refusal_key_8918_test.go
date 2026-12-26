package cloudsync

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
)

// ut-docs#8918: why a till refused a change reaches the cloud as the key of the
// till's own text, for every kind of change, so my. can say it in the reader's
// language. The English sentence stays the message; a plain error has no key.
func TestTick_AnyRefusalReportsItsKey(t *testing.T) {
	const key, said = "kitchenstations.error.printer_first", "Choose this station's printer on the till first, then turn it on"
	refuse := func(err error) Hooks {
		return Hooks{
			SetKitchenStationEnabled: func(context.Context, string, bool) (string, error) { return "", err },
			CreateStockLocation:      func(context.Context, string) (string, error) { return "", err },
		}
	}
	station := map[string]any{"id": "d1", "type": "set_kitchen_station_enabled", "payload": map[string]any{"station_id": "s1", "enabled": true}}
	location := map[string]any{"id": "d1", "type": "create_stock_location", "payload": map[string]any{"name": "Cellar"}}
	for name, c := range map[string]struct {
		directive map[string]any
		err       error
		want      any
	}{
		"station":     {station, &ReasonError{Key: key, Message: said}, key},
		"other type":  {location, &ReasonError{Key: key, Message: said}, key},
		"plain error": {station, errors.New(said), nil},
	} {
		t.Run(name, func(t *testing.T) {
			cloud := &guestCloud{batches: [][]map[string]any{{c.directive}}}
			srv := httptest.NewServer(cloud.handler())
			defer srv.Close()
			if err := Tick(context.Background(), testCfg(srv.URL), openMigratedDB(t, "refusal.db").DB, refuse(c.err)); err != nil {
				t.Fatal(err)
			}
			res := cloud.snapshot()
			if len(res) != 1 || res[0]["status"] != "failed" || res[0]["message"] != said {
				t.Fatalf("results = %v", res)
			}
			d, _ := res[0]["data"].(map[string]any)
			if d["message_key"] != c.want {
				t.Fatalf("key = %v, want %v", d["message_key"], c.want)
			}
		})
	}
}
