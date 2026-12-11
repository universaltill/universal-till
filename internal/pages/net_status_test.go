package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/netreach"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#3095: GET /ui/net-status feeds the status-bar light the cloud
// host's reachability — true, false, or null when unknown/disabled.

func getNetStatus(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/net-status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q, want application/json", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", cc)
	}
	var env map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	if string(env["error"]) != "null" {
		t.Errorf("error = %s, want null", env["error"])
	}
	var d map[string]json.RawMessage
	if err := json.Unmarshal(env["data"], &d); err != nil {
		t.Fatalf("data %s: %v", env["data"], err)
	}
	v, ok := d["cloud_reachable"]
	if !ok {
		t.Fatalf("data %s has no cloud_reachable", env["data"])
	}
	return string(v)
}

func TestNetStatusHandler(t *testing.T) {
	for _, c := range []struct {
		st   netreach.State
		want string
	}{
		{netreach.Unknown, "null"},
		{netreach.Reachable, "true"},
		{netreach.Unreachable, "false"},
	} {
		st := c.st
		if got := getNetStatus(t, netStatusHandler(netStatusSource{Status: func() netreach.State { return st }})); got != c.want {
			t.Errorf("%v: cloud_reachable = %s, want %s", c.st, got, c.want)
		}
	}
}

func TestNetStatusRouteDisabledIsNull(t *testing.T) {
	for _, dp := range []*common.Deps{
		{}, // no monitor (bare-Deps tests)
		{NetReach: netreach.New(netreach.Options{Endpoint: "http://127.0.0.1:8081/api"})}, // dev/e2e default
	} {
		mux := http.NewServeMux()
		registerNetStatus(mux, dp)
		if got := getNetStatus(t, mux); got != "null" {
			t.Errorf("disabled monitor: cloud_reachable = %s, want null", got)
		}
	}
}

// Additive fields (no-internet chip incident, 2026-12-11): the last probe's
// closed failure reason, when it ran, and how long ago this till last had a
// cloud round trip (server-computed seconds, so a skewed device clock cannot
// distort it).
func netStatusData(t *testing.T, h http.Handler) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/net-status", nil))
	var env struct{ Data map[string]any }
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	return env.Data
}

func TestNetStatusPayloadCarriesReasonCheckedAtAndSyncAge(t *testing.T) {
	now := time.Date(2031, 5, 11, 10, 0, 0, 0, time.UTC)
	checked := now.Add(-20 * time.Second)
	d := netStatusData(t, netStatusHandler(netStatusSource{
		Status:   func() netreach.State { return netreach.Unreachable },
		Failure:  func() (string, time.Time) { return "dns", checked },
		LastSync: func(context.Context) time.Time { return now.Add(-90 * time.Second) },
		Now:      func() time.Time { return now },
	}))
	if d["cloud_reachable"] != false {
		t.Errorf("cloud_reachable = %v, want false", d["cloud_reachable"])
	}
	if d["reason"] != "dns" {
		t.Errorf("reason = %v, want dns", d["reason"])
	}
	if d["checked_at"] != "2031-05-11T09:59:40Z" {
		t.Errorf("checked_at = %v, want 2031-05-11T09:59:40Z", d["checked_at"])
	}
	if d["last_sync_age_s"] != float64(90) {
		t.Errorf("last_sync_age_s = %v, want 90", d["last_sync_age_s"])
	}
}

func TestNetStatusPayloadNullsWhenUnknown(t *testing.T) {
	d := netStatusData(t, netStatusHandler(netStatusSource{Status: func() netreach.State { return netreach.Reachable }}))
	for _, k := range []string{"reason", "checked_at", "last_sync_age_s"} {
		v, ok := d[k]
		if !ok || v != nil {
			t.Errorf("%s = %v (present %v), want present null", k, v, ok)
		}
	}
}

func TestNetStatusReasonOnlyWhileUnreachable(t *testing.T) {
	now := time.Date(2031, 5, 11, 10, 0, 0, 0, time.UTC)
	d := netStatusData(t, netStatusHandler(netStatusSource{
		Status:  func() netreach.State { return netreach.Reachable },
		Failure: func() (string, time.Time) { return "", now },
		Now:     func() time.Time { return now },
	}))
	if d["reason"] != nil || d["checked_at"] != "2031-05-11T10:00:00Z" {
		t.Errorf("reason %v checked_at %v, want null and 2031-05-11T10:00:00Z", d["reason"], d["checked_at"])
	}
}

func TestNetStatusFutureSyncAge(t *testing.T) {
	now := time.Date(2031, 5, 11, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name  string
		ahead time.Duration
		want  any
	}{
		{"30 s ahead is just now", 30 * time.Second, float64(0)},
		{"1 hour ahead is unusable", time.Hour, nil},
	} {
		ahead := c.ahead
		d := netStatusData(t, netStatusHandler(netStatusSource{
			Status:   func() netreach.State { return netreach.Unknown },
			LastSync: func(context.Context) time.Time { return now.Add(ahead) },
			Now:      func() time.Time { return now },
		}))
		if d["last_sync_age_s"] != c.want {
			t.Errorf("%s: last_sync_age_s = %v, want %v", c.name, d["last_sync_age_s"], c.want)
		}
	}
}
