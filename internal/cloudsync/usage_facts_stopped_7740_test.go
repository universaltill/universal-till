package cloudsync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7740: a shop that switched "Send usage facts" off marks every report
// with usage_facts_stopped, and the marker is delivered until the cloud acks.

// The stamps are real, recent timestamps (derived from the clock, never fixed
// dates): the start-up allowance parses and ages them (M1).
var (
	stampA = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	stampB = time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
)

func stoppedSettings(extra map[string]string) map[string]string {
	m := map[string]string{enroll.KeyAutoRegistered: "true", enroll.KeyStopped: "true", enroll.KeyStoppedAt: stampA, "till.name": "Front Counter"}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestBuildSyncRequest_StoppedCarriesMarker(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version string
		unpaid  bool
		full    bool
	}{
		{"minimal v3", enroll.NoticeVersion, true, false},
		{"minimal v2", enroll.NoticeVersionV2, true, false},
		{"full (paid)", enroll.NoticeVersion, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withUnpaid(t, tc.unpaid)
			db := testDB(t)
			s := data.NewSettingsRepo(db)
			seedSettings(t, s, noticeAt(tc.version))
			seedSettings(t, s, stoppedSettings(nil))
			if tc.full { // a claimed or paid till, not an automatic registration
				seedSettings(t, s, map[string]string{enroll.KeyAutoRegistered: ""})
			}
			req := buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(sharedBlock))
			dev := req.devices[0]
			if dev["usage_facts_stopped"] != true {
				t.Fatalf("marker missing/not true: %v", dev["usage_facts_stopped"])
			}
			if _, has := dev["city"]; has {
				t.Error("city sent while stopped")
			}
			_, hasUsers := dev["users"]
			if hasUsers != tc.full {
				t.Errorf("full report = %v, want %v", hasUsers, tc.full)
			}
			if tc.full {
				if _, has := dev["name"]; !has && tc.version == enroll.NoticeVersion {
					t.Error("a paid till's full report lost its name")
				}
			}
			if !req.stopMarked || req.stopStamp != stampA {
				t.Errorf("request stop state = %v %q", req.stopMarked, req.stopStamp)
			}
		})
	}
}

func TestBuildSyncRequest_NotStopped_NoMarkerKey(t *testing.T) {
	for _, unpaid := range []bool{true, false} {
		withUnpaid(t, unpaid)
		db := testDB(t)
		s := data.NewSettingsRepo(db)
		seedSettings(t, s, noticeAt(enroll.NoticeVersion))
		seedSettings(t, s, map[string]string{enroll.KeyAutoRegistered: "true"})
		req := buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(nil))
		if _, has := req.devices[0]["usage_facts_stopped"]; has {
			t.Fatalf("unpaid=%v: marker present while not stopped", unpaid)
		}
		if req.stopMarked {
			t.Fatal("stopMarked while not stopped")
		}
	}
}

func TestStateHash_ChangesWhenStopped(t *testing.T) {
	withUnpaid(t, false)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	before := buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(nil))
	seedSettings(t, s, map[string]string{enroll.KeyStopped: "true"})
	after := buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(nil))
	a, _ := stateHash(before.devices, before.stateSalt)
	b, _ := stateHash(after.devices, after.stateSalt)
	if a == b {
		t.Fatal("state hash did not change when the shop stopped: a paid till would sit on a 304")
	}
}

// ackServer answers the sync POST with status and body; mid runs inside the
// handler (to change settings during the POST).
func ackServer(t *testing.T, status int, body string, mid func()) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mid != nil {
			mid()
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const (
	bodyAck200   = `{"data":{"directives":[],"usage_facts_stopped_ack":true},"error":null}`
	bodyNoAck200 = `{"data":{"directives":[]},"error":null}`
	bodyAck402   = `{"data":{"usage_facts_stopped_ack":true},"error":{"code":"plan_required","message":"x"}}`
	bodyNoAck402 = `{"data":{},"error":{"code":"plan_required","message":"x"}}`
)

func TestPushSync_UsageFactsStopAck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"200 with ack clears", 200, bodyAck200, true},
		{"402 with ack clears", 402, bodyAck402, true},
		{"402 without ack keeps", 402, bodyNoAck402, false},
		{"200 without ack keeps (old cloud)", 200, bodyNoAck200, false},
		{"500 keeps", 500, bodyAck200, false},
		{"503 keeps", 503, bodyAck402, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withUnpaid(t, true)
			db := testDB(t)
			s := data.NewSettingsRepo(db)
			seedSettings(t, s, noticeAt(enroll.NoticeVersion))
			seedSettings(t, s, stoppedSettings(nil))
			srv := ackServer(t, tc.status, tc.body, nil)
			cfg := testCfg(srv.URL)
			req := buildSyncRequest(context.Background(), cfg, s, Hooks{})
			_, _ = pushSync(context.Background(), cfg, s, req)
			if got := !enroll.StopReportPending(context.Background(), s); got != tc.want {
				t.Fatalf("acknowledged = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPushSync_NetworkErrorKeeps(t *testing.T) {
	withUnpaid(t, true)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, stoppedSettings(nil))
	srv := ackServer(t, 200, bodyAck200, nil)
	cfg := testCfg(srv.URL)
	req := buildSyncRequest(context.Background(), cfg, s, Hooks{})
	srv.Close()
	if _, err := pushSync(context.Background(), cfg, s, req); err == nil {
		t.Fatal("expected a network error")
	}
	if !enroll.StopReportPending(context.Background(), s) {
		t.Fatal("a failed POST cleared the pending stop")
	}
}

func TestPushSync_StampChangedMeanwhileKeeps(t *testing.T) {
	withUnpaid(t, true)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, stoppedSettings(nil))
	srv := ackServer(t, 200, bodyAck200, func() {
		// resume and re-stop while the POST is in flight
		seedSettings(t, s, map[string]string{enroll.KeyStoppedAt: stampB})
	})
	cfg := testCfg(srv.URL)
	req := buildSyncRequest(context.Background(), cfg, s, Hooks{})
	_, _ = pushSync(context.Background(), cfg, s, req)
	if !enroll.StopReportPending(context.Background(), s) {
		t.Fatal("an ack for the old stop cleared the new stop")
	}
	if v, _, _ := s.Get(context.Background(), enroll.KeyLastStopAck); v != "" {
		t.Fatalf("registration.last_stop_ack = %q, want unchanged (empty)", v)
	}
}

func TestPushSync_AckIgnoredWhenReportCarriedNoMarker(t *testing.T) {
	withUnpaid(t, true)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	srv := ackServer(t, 200, bodyAck200, nil)
	cfg := testCfg(srv.URL)
	req := buildSyncRequest(context.Background(), cfg, s, Hooks{}) // not stopped yet
	seedSettings(t, s, stoppedSettings(nil))
	_, _ = pushSync(context.Background(), cfg, s, req)
	if !enroll.StopReportPending(context.Background(), s) {
		t.Fatal("an ack for a report without the marker cleared the stop")
	}
}

func TestPushDeviceReportIfChanged_AckClears(t *testing.T) {
	withUnpaid(t, true)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, stoppedSettings(nil))
	srv := ackServer(t, 200, bodyAck200, nil)
	if err := pushDeviceReportIfChanged(context.Background(), testCfg(srv.URL), s, Hooks{}, [32]byte{}, false); err != nil {
		t.Fatal(err)
	}
	if enroll.StopReportPending(context.Background(), s) {
		t.Fatal("device report push did not record the ack")
	}
}

func TestStartupCheckinAllowed_StopPending(t *testing.T) {
	useRealSyncGate(t)
	pinVersion(t, "0.30.20")
	ready := map[string]string{"setup.completed": "true", enroll.KeyAutoRegistered: "true", enroll.KeyStopped: "true", enroll.KeyStoppedAt: stampA}
	for k, v := range noticeAt(enroll.NoticeVersion) {
		ready[k] = v
	}
	for _, tc := range []struct {
		name  string
		extra map[string]string
		pin   string
		want  bool
	}{
		{"pending", nil, "0.30.20", true},
		{"acked", map[string]string{enroll.KeyLastStopAck: "acked:" + stampA}, "0.30.20", false},
		{"pending but dev build", nil, "dev", false},
		{"pending but demo", nil, "demo", false},
		{"withdrawal pending, acked stop", map[string]string{enroll.KeyLastStopAck: "acked:" + stampA, shopdetails.KeyWithdrawPending: "true"}, "0.30.20", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.pin == "demo" {
				pinVersion(t, "0.30.20")
			} else {
				pinVersion(t, tc.pin)
			}
			db := testDB(t)
			s := data.NewSettingsRepo(db)
			seedSettings(t, s, ready)
			seedSettings(t, s, tc.extra)
			cfg := testCfg("http://x")
			cfg.Demo = tc.pin == "demo"
			got := startupCheckinAllowed(context.Background(), cfg, s)
			if got != tc.want {
				t.Fatalf("startupCheckinAllowed = %v, want %v", got, tc.want)
			}
		})
	}
}

// A pending stop earns the start's check-in even on the same day and version
// (the markers already say "done today"), and it carries the marker.
func TestTick_StopPending_StartupDueSameDay(t *testing.T) {
	cloud, srv, db, _ := startupFixture(t, http.StatusPaymentRequired)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, stoppedSettings(nil))
	seedUnpaidMarkers(t, db, "0.30.20", unpaidCheckinDay(startupDay))
	armStartup()
	_, _ = tick(context.Background(), testCfg(srv.URL), db, Hooks{})
	if cloud.count(reqSyncPost) != 1 {
		t.Fatalf("POSTs=%d, want one start-up POST", cloud.count(reqSyncPost))
	}
	// the same start makes only the one attempt
	_, _ = tick(context.Background(), testCfg(srv.URL), db, Hooks{})
	if cloud.count(reqSyncPost) != 1 {
		t.Fatalf("a second tick of the same start POSTed again: %d", cloud.count(reqSyncPost))
	}
}

// A paid stopped till never sits on 304s with an unacknowledged stop.
func TestTick_StopPending_ForcesPostOver304(t *testing.T) {
	fakeClock(t)
	cloud, srv := newCheckinCloud(3)
	defer srv.Close()
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	reportingTill(t, db)
	seedSettings(t, s, map[string]string{enroll.KeyStopped: "true", enroll.KeyStoppedAt: stampA})
	mustTick(t, srv.URL, db, Hooks{})
	mustTick(t, srv.URL, db, Hooks{})
	if cloud.posts() != 2 {
		t.Fatalf("pending stop: POSTs = %d, want 2 (no 304 skip)", cloud.posts())
	}
	// once acknowledged the conditional check-in skips the POST again
	seedSettings(t, s, map[string]string{enroll.KeyLastStopAck: "acked:" + stampA})
	mustTick(t, srv.URL, db, Hooks{})
	if cloud.posts() != 2 {
		t.Fatalf("acked stop: POSTs = %d, want still 2", cloud.posts())
	}
}

func TestMarkerWireJSON(t *testing.T) {
	withUnpaid(t, true)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, stoppedSettings(nil))
	req := buildSyncRequest(context.Background(), testCfg(""), s, Hooks{})
	b, _ := json.Marshal(req.devices[0])
	if !strings.Contains(string(b), `"usage_facts_stopped":true`) {
		t.Fatalf("wire JSON lacks the marker: %s", b)
	}
}
