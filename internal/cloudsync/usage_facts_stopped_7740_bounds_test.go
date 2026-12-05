package cloudsync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7740 round 2: H1 (no names from a stopped, unpaid, non-auto till),
// M1 (bounded retry), M2 (transport error re-arms the start-up delivery).

// H1: the check-in that exists to deliver the objection carries the
// allow-list even when the till was not registered automatically.
func TestBuildSyncRequest_StoppedUnpaidNotAutoRegisteredPending_NoNames(t *testing.T) {
	withUnpaid(t, true)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, stoppedSettings(map[string]string{enroll.KeyAutoRegistered: ""}))
	req := buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(sharedBlock))
	dev := req.devices[0]
	for _, k := range []string{"name", "store_name", "users", "lan_address", "till_settings", "city", "shop_details"} {
		if _, has := dev[k]; has {
			t.Errorf("report carries %q", k)
		}
	}
	if dev["usage_facts_stopped"] != true {
		t.Error("marker missing")
	}
	// once acknowledged (or paid) the till's normal report rules apply again
	seedSettings(t, s, map[string]string{enroll.KeyLastStopAck: "acked:" + stampA})
	req = buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(sharedBlock))
	if _, has := req.devices[0]["users"]; !has {
		t.Error("an acknowledged stop still strips a claimed till's report")
	}
}

// M1 (i): a paid stopped till the cloud never acks forces a POST over a 304
// at most once per process start per stamp; the floor schedule does the rest.
func TestTick_StopNeverAcked_ForcesOver304OncePerStamp(t *testing.T) {
	resetStopForced(t)
	now := fakeClock(t)
	cloud, srv := newCheckinCloud(3)
	defer srv.Close()
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	reportingTill(t, db)
	seedSettings(t, s, map[string]string{enroll.KeyStopped: "true", enroll.KeyStoppedAt: stampA})
	for i := 0; i < 6; i++ {
		mustTick(t, srv.URL, db, Hooks{})
	}
	// tick 1: GET 200 posts; tick 2: the one forced POST; ticks 3-6: 304s.
	if got := cloud.posts(); got != 2 {
		t.Fatalf("POSTs after 6 ticks = %d, want 2", got)
	}
	// the ten-minute floor still carries the marker
	*now = now.Add(checkinFloor)
	mustTick(t, srv.URL, db, Hooks{})
	if got := cloud.posts(); got != 3 {
		t.Fatalf("POSTs after the floor = %d, want 3", got)
	}
	// a new stop (new stamp) earns its own forced POST
	seedSettings(t, s, map[string]string{enroll.KeyStoppedAt: stampB})
	mustTick(t, srv.URL, db, Hooks{}) // the stamp is not in the report: a 304 forced once
	mustTick(t, srv.URL, db, Hooks{})
	if got := cloud.posts(); got != 4 {
		t.Fatalf("POSTs for a second stamp = %d, want 4", got)
	}
}

// M1 (ii): the start-up allowance for a pending stop ends 30 days after the
// stamp; an unparseable stamp is expired.
func TestStartupCheckinAllowed_StopAllowanceExpires(t *testing.T) {
	useRealSyncGate(t)
	pinVersion(t, "0.30.20")
	ago := func(d time.Duration, layout string) string { return time.Now().UTC().Add(-d).Format(layout) }
	for _, tc := range []struct {
		name  string
		stamp string
		want  bool
	}{
		{"29 days, nano", ago(29*24*time.Hour, time.RFC3339Nano), true},
		{"29 days, whole seconds", ago(29*24*time.Hour, time.RFC3339), true},
		{"31 days", ago(31*24*time.Hour, time.RFC3339Nano), false},
		{"unparseable", "stamp-a", false},
		{"legacy, no stamp (first seen now)", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testDB(t)
			s := data.NewSettingsRepo(db)
			seedSettings(t, s, noticeAt(enroll.NoticeVersion))
			seedSettings(t, s, map[string]string{enroll.KeyAutoRegistered: "true", enroll.KeyStopped: "true", enroll.KeyStoppedAt: tc.stamp})
			if got := startupCheckinAllowed(context.Background(), testCfg("http://x"), s); got != tc.want {
				t.Fatalf("startupCheckinAllowed = %v, want %v", got, tc.want)
			}
		})
	}
}

// M1 (ii) end to end: an unpaid stopped till past the allowance makes no
// start-up check-in.
func TestTick_StopPending_ExpiredAllowance_NoStartupCheckin(t *testing.T) {
	cloud, srv, db, _ := startupFixture(t, http.StatusPaymentRequired)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, stoppedSettings(map[string]string{enroll.KeyStoppedAt: time.Now().UTC().Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)}))
	seedUnpaidMarkers(t, db, "0.30.20", unpaidCheckinDay(startupDay))
	armStartup()
	_, _ = tick(context.Background(), testCfg(srv.URL), db, Hooks{})
	if n := cloud.count(reqSyncPost); n != 0 {
		t.Fatalf("POSTs = %d, want none", n)
	}
}

// M2: a transport failure of the forced start-up check-in does not spend the
// start's attempt: a later tick of the same start delivers the stop.
func TestTick_StopPending_TransportErrorRearmsStartup(t *testing.T) {
	cloud, srv, db, _ := startupFixture(t, http.StatusPaymentRequired)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, stoppedSettings(nil))
	seedUnpaidMarkers(t, db, "0.30.20", unpaidCheckinDay(startupDay))
	down := httptest.NewServer(http.NotFoundHandler())
	downURL := down.URL
	down.Close()
	armStartup()
	if _, err := tick(context.Background(), testCfg(downURL), db, Hooks{}); err == nil {
		t.Fatal("expected a transport error")
	}
	if n := cloud.count(reqSyncPost); n != 0 {
		t.Fatalf("POSTs while down = %d", n)
	}
	_, _ = tick(context.Background(), testCfg(srv.URL), db, Hooks{})
	if n := cloud.count(reqSyncPost); n != 1 {
		t.Fatalf("POSTs after the network came back = %d, want 1", n)
	}
	_, _ = tick(context.Background(), testCfg(srv.URL), db, Hooks{})
	if n := cloud.count(reqSyncPost); n != 1 {
		t.Fatalf("a delivered start-up check-in repeated: %d", n)
	}
}

// L3: an ack in a body over cloudErrorMaxBytes still counts.
func TestPushSync_AckInLargeBodyStillCounts(t *testing.T) {
	withUnpaid(t, true)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, stoppedSettings(nil))
	pad := make([]byte, cloudErrorMaxBytes+10)
	for i := range pad {
		pad[i] = 'x'
	}
	body := `{"data":{"directives":[],"pad":"` + string(pad) + `","usage_facts_stopped_ack":true},"error":null}`
	srv := ackServer(t, 200, body, nil)
	cfg := testCfg(srv.URL)
	req := buildSyncRequest(context.Background(), cfg, s, Hooks{})
	if _, err := pushSync(context.Background(), cfg, s, req); err != nil {
		t.Fatal(err)
	}
	if enroll.StopReportPending(context.Background(), s) {
		t.Fatal("an ack in a large body was ignored")
	}
}

// resetStopForced clears the per-process "forced once" memory for a test.
func resetStopForced(t *testing.T) {
	t.Helper()
	stopForcedStamp.Store(nil)
	t.Cleanup(func() { stopForcedStamp.Store(nil) })
}

// Round 2 M-A: a stopped, unpaid, NOT auto-registered till whose stop is
// already acknowledged but whose tier-2 withdrawal is pending checks in at
// start under the objection allowance; that report is the allow-list too.
func TestBuildSyncRequest_StoppedUnpaidAckedStopWithdrawalPending_NoNames(t *testing.T) {
	withUnpaid(t, true)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, stoppedSettings(map[string]string{
		enroll.KeyAutoRegistered: "", enroll.KeyLastStopAck: "acked:" + stampA,
		shopdetails.KeySharing: shopdetails.SharingOff, shopdetails.KeyWithdrawPending: "true",
	}))
	req := buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(withdrawBlock))
	dev := req.devices[0]
	for _, k := range []string{"name", "store_name", "users", "lan_address", "till_settings", "city"} {
		if _, has := dev[k]; has {
			t.Errorf("report carries %q", k)
		}
	}
	if !shopdetails.IsWithdrawal(dev[shopDetailsField]) {
		t.Errorf("the pending withdrawal did not go out: %v", dev[shopDetailsField])
	}
}

// Round 2 M-B: a stop with no stamp (written before the stamp existed, or by
// an older additional till) is stamped with the first-seen time (main till only, while the stamp is empty),
// so the 30-day bound runs from then; the ack compares that same stamp.
func TestStartupCheckinAllowed_LegacyStopBackfillsStamp(t *testing.T) {
	useRealSyncGate(t)
	pinVersion(t, "0.30.20")
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, map[string]string{enroll.KeyAutoRegistered: "true", enroll.KeyStopped: "true", enroll.KeyStoppedAt: ""})
	if !startupCheckinAllowed(context.Background(), testCfg("http://x"), s) {
		t.Fatal("legacy stop not allowed a start-up check-in")
	}
	v, _, _ := s.Get(context.Background(), enroll.KeyStoppedAt)
	at, err := time.Parse(time.RFC3339Nano, v)
	if err != nil || time.Since(at) > time.Minute {
		t.Fatalf("stamp not backfilled with now: %q (%v)", v, err)
	}
	// once acked against the stamp that was sent, the stop is settled and no
	// later evaluation re-stamps or re-opens it.
	seedSettings(t, s, map[string]string{enroll.KeyLastStopAck: "acked:" + v})
	if startupCheckinAllowed(context.Background(), testCfg("http://x"), s) {
		t.Fatal("acked stop still allowed")
	}
	if v2, _, _ := s.Get(context.Background(), enroll.KeyStoppedAt); v2 != v {
		t.Fatalf("stamp rewritten: %q -> %q", v, v2)
	}
}

// Round 3 M: registration.stopped_at is a shop-scope key the main till writes
// through and admin pulls overwrite on an additional till, so only the main
// till backfills it (the stamp reaches the others by sync).
func TestStartupCheckinAllowed_AdditionalTillDoesNotBackfillStamp(t *testing.T) {
	useRealSyncGate(t)
	pinVersion(t, "0.30.20")
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, map[string]string{
		enroll.KeyAutoRegistered: "true", enroll.KeyStopped: "true", enroll.KeyStoppedAt: "",
		"sync.primary_url": "http://main.local:8080",
	})
	_ = startupCheckinAllowed(context.Background(), testCfg("http://x"), s)
	if v, _, _ := s.Get(context.Background(), enroll.KeyStoppedAt); v != "" {
		t.Fatalf("an additional till wrote registration.stopped_at = %q", v)
	}
}
