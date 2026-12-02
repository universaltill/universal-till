package catalogpull

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The HTTP adopter (contract cloud-catalog-changes.md 1.4.0, "Errors"): which
// statuses stop the run, the body it sends, and that the credential never
// reaches an error or a log line (ut-docs#7443, T21).
func TestHTTPAdopter(t *testing.T) {
	var gotPath, gotAuth, gotBody string
	status, code := http.StatusOK, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		gotBody = b.String()
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"data":null,"error":{"code":"` + code + `","message":"x"}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/complete") {
			_, _ = w.Write([]byte(`{"data":{"catalog_master":"cloud","high_water":7},"error":null}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"results":[{"kind":"item","local_id":"i1","status":"created","cloud_id":"c1","current":[]}]},"error":null}`))
	}))
	defer srv.Close()
	const token = "secret-token-xyz"
	up, complete := NewHTTPAdopter(srv.Client(), srv.URL+"/api/", "store-9", token)

	rows := []AdoptRow{{Kind: "item", LocalID: "i1", Data: map[string]json.RawMessage{"name": json.RawMessage(`"A"`)}}}
	ans, err := up(context.Background(), rows)
	if err != nil || len(ans) != 1 || ans[0].Status != "created" || ans[0].CloudID != "c1" {
		t.Fatalf("up = %+v, %v", ans, err)
	}
	if gotPath != "/api/v1/stores/catalog/adoption" || gotAuth != "Bearer "+token ||
		!strings.Contains(gotBody, `"store_id":"store-9"`) || !strings.Contains(gotBody, `"local_id":"i1"`) {
		t.Fatalf("request: %s auth %q body %s", gotPath, gotAuth, gotBody)
	}
	done, err := complete(context.Background(), map[string]int{"item": 1})
	if err != nil || done.CatalogMaster != "cloud" || done.HighWater != 7 || gotPath != "/api/v1/stores/catalog/adoption/complete" ||
		!strings.Contains(gotBody, `"totals":{"item":1}`) {
		t.Fatalf("complete = %+v, %v (%s %s)", done, err, gotPath, gotBody)
	}

	for _, c := range []struct {
		status int
		code   string
		stop   bool
		want   string
	}{
		{401, "unauthorized", true, "unauthorized"}, {402, "subscription_read_only", true, ""}, {403, "not_main_till", true, ""},
		{404, "", true, "http_404"}, {409, "adoption_other_device", true, ""}, {503, "adoption_unavailable", true, ""},
		{400, "invalid_request", false, ""}, {500, "", false, ""},
	} {
		status, code = c.status, c.code
		_, err := up(context.Background(), rows)
		var stop *StopError
		var se *StatusError
		switch {
		case c.stop && !errors.As(err, &stop), !c.stop && !errors.As(err, &se):
			t.Fatalf("status %d: err = %v, stop-type %v", c.status, err, c.stop)
		case c.stop && stop.Status != c.status, c.want != "" && stop.Code != c.want:
			t.Fatalf("status %d: %+v", c.status, stop)
		}
		if strings.Contains(err.Error(), token) {
			t.Fatalf("status %d: the error carries the credential: %v", c.status, err)
		}
	}
}
