package cloudsync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7617: gate-managed lists out of the state hash, StateSalt /
// ReportPosted hooks, issue-report poll only while open, health.started_at.

func TestStateHashIgnoresGatedKeys(t *testing.T) {
	base := map[string]any{"device_id": "d1", "theme": "light"}
	with := map[string]any{"device_id": "d1", "theme": "light"}
	for _, k := range GatedReportKeys {
		with[k] = []any{"x"}
	}
	a, err := stateHash([]map[string]any{base}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := stateHash([]map[string]any{with}, nil)
	if a != b {
		t.Fatalf("gated keys %v moved the hash", GatedReportKeys)
	}
	want := "categories,modifier_groups,kitchen_stations,option_sets,users,quick_buttons,quick_buttons_total,tax_codes,floor_plan,receipt_logo,printer_setup,item_stations,card_reader_setup,shop_basics,payment_settings,vouchers,low_stock,shop_alerts"
	if got := strings.Join(GatedReportKeys, ","); got != want {
		t.Fatalf("GatedReportKeys = %q, want %q", got, want)
	}
	// A non-gated key still moves it, and so does a different salt.
	other := map[string]any{"device_id": "d1", "theme": "dark"}
	if c, _ := stateHash([]map[string]any{other}, nil); c == a {
		t.Fatal("a real key change must move the hash")
	}
	s1, _ := stateHash([]map[string]any{base}, []byte("v1"))
	s2, _ := stateHash([]map[string]any{base}, []byte("v2"))
	if s1 == s2 || s1 == a {
		t.Fatal("a different salt must give a different hash")
	}
}

func TestStateHashIgnoresStartedAt(t *testing.T) {
	mk := func(s string) map[string]any {
		return map[string]any{"health": map[string]any{"uptime_min": 3, "started_at": s, "db_mb": 4}}
	}
	a, _ := stateHash([]map[string]any{mk("2026-12-01T10:00:00Z")}, nil) // fixed-date:ok pure string/hash fixture, never compared with the real clock
	b, _ := stateHash([]map[string]any{mk("2026-12-01T10:00:01Z")}, nil) // fixed-date:ok pure string/hash fixture, never compared with the real clock
	if a != b {
		t.Fatal("started_at moved the state hash")
	}
}

func TestStartedAtIsWallClockMinusUptime(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 900_000_000, time.UTC)
	want := "2026-12-01T10:30:00Z" // fixed-date:ok pure string/hash fixture, never compared with the real clock
	if got := startedAt(now, 90*time.Minute); got != want {
		t.Fatalf("startedAt = %q, want %q", got, want)
	}
	if again := startedAt(now, 90*time.Minute); again != want {
		t.Fatalf("second report = %q, want identical %q", again, want)
	}
}

func TestHealthCarriesStartedAt(t *testing.T) {
	db := testDB(t)
	origStarted := started
	started = time.Now().Add(-90 * time.Minute)
	t.Cleanup(func() { started = origStarted })
	req := buildSyncRequest(context.Background(), testCfg("http://unused.example"), data.NewSettingsRepo(db), Hooks{})
	h, _ := req.devices[0]["health"].(map[string]any)
	s, _ := h["started_at"].(string)
	got, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("health.started_at = %v, not RFC 3339: %v", h["started_at"], err)
	}
	if d := time.Since(got) - 90*time.Minute; d < -2*time.Second || d > 2*time.Second {
		t.Fatalf("started_at %s is %v off 90 min ago", s, d)
	}
	if _, ok := h["uptime_min"]; !ok {
		t.Fatal("uptime_min must stay for older clouds")
	}
}

// A salt change forces a POST on a 304 tick (a config change reaches the
// cloud promptly); the salt itself is never sent; ReportPosted runs after a
// POST and not after a 304.
func TestStateSaltChangeForcesOnePostAndReportPostedFollowsPosts(t *testing.T) {
	fakeClock(t)
	cloud, srv := newCheckinCloud(1)
	defer srv.Close()
	db := testDB(t)
	salt := "a"
	var posted atomic.Int32
	hooks := Hooks{
		StateSalt:    func(context.Context) []byte { return []byte(salt) },
		ReportPosted: func() { posted.Add(1) },
	}
	mustTick(t, srv.URL, db, hooks)
	if cloud.posts() != 1 || posted.Load() != 1 {
		t.Fatalf("first tick: posts=%d posted=%d, want 1,1", cloud.posts(), posted.Load())
	}
	mustTick(t, srv.URL, db, hooks)
	if cloud.posts() != 1 || posted.Load() != 1 {
		t.Fatalf("304 tick: posts=%d posted=%d, want 1,1 (no ReportPosted on a 304)", cloud.posts(), posted.Load())
	}
	salt = "b"
	mustTick(t, srv.URL, db, hooks)
	if cloud.posts() != 2 || posted.Load() != 2 {
		t.Fatalf("salt change: posts=%d posted=%d, want 2,2", cloud.posts(), posted.Load())
	}
	mustTick(t, srv.URL, db, hooks)
	if cloud.posts() != 2 {
		t.Fatalf("after the salt settles: posts=%d, want 2", cloud.posts())
	}
	cloud.fakeCloud.mu.Lock()
	defer cloud.fakeCloud.mu.Unlock()
	for _, b := range cloud.fakeCloud.syncBodies {
		for k := range b {
			if strings.Contains(k, "salt") {
				t.Fatalf("salt leaked into the body: %v", b)
			}
		}
	}
}

// A failed POST must not call ReportPosted (the gates would mark "sent").
func TestReportPostedNotCalledOnFailedPost(t *testing.T) {
	fakeClock(t)
	cloud, srv := newCheckinCloud(1)
	defer srv.Close()
	cloud.fakeCloud.syncStatus = func(int) int { return http.StatusInternalServerError }
	db := testDB(t)
	var posted atomic.Int32
	_, err := tick(context.Background(), testCfg(srv.URL), db, Hooks{ReportPosted: func() { posted.Add(1) }})
	if err == nil {
		t.Fatal("want the 500 to fail the tick")
	}
	if posted.Load() != 0 {
		t.Fatalf("ReportPosted ran %d times after a failed POST, want 0", posted.Load())
	}
}

func issueServer(t *testing.T, inner http.Handler, pulls *atomic.Int32, state *atomic.Value) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/stores/issue-reports" {
			inner.ServeHTTP(w, r)
			return
		}
		pulls.Add(1)
		st, _ := state.Load().(string)
		_, _ = w.Write([]byte(`{"data":{"total":1,"reports":[{"id":"rep-1","status":"filed","github_issue_state":"` + st + `"}]},"error":null}`))
	}))
}

// With no open report the pull runs once a day (the sweep), not on every
// POST: 49 h of 2-min ticks, a POST each 10 min floor, wantPulls = 3 (the
// first-ever sweep, then one at 24 h and one at 48 h: the sweep repeats).
func TestIssuePullSkippedWithNoOpenReports(t *testing.T) {
	now := fakeClock(t)
	cloud, srv := newCheckinCloud(1)
	defer srv.Close()
	var pulls atomic.Int32
	var st atomic.Value
	isrv := issueServer(t, srv.Config.Handler, &pulls, &st)
	defer isrv.Close()
	d := openMigratedDB(t, "issue_pull_idle.db")
	for i := 0; i < 49*30; i++ { // 49 h at 2 min
		mustTick(t, isrv.URL, d.DB, Hooks{})
		*now = now.Add(2 * time.Minute)
	}
	if cloud.posts() < 200 {
		t.Fatalf("posts = %d; the 10-min floor should give ~294", cloud.posts())
	}
	if got, wantPulls := int(pulls.Load()), 3; got != wantPulls {
		t.Fatalf("pulls = %d, want %d (the daily sweep only, repeating)", got, wantPulls)
	}
}

// An open report keeps its status polled on every POST tick until the cloud
// answers closed_completed; then polling stops.
func TestIssuePullWhileReportOpen(t *testing.T) {
	now := fakeClock(t)
	_, srv := newCheckinCloud(1)
	defer srv.Close()
	var pulls atomic.Int32
	var st atomic.Value
	st.Store("open")
	isrv := issueServer(t, srv.Config.Handler, &pulls, &st)
	defer isrv.Close()
	d := openMigratedDB(t, "issue_pull_open.db")
	repo := data.NewIssueReportsRepo(d.DB)
	if err := repo.SaveSent(context.Background(), data.SentReport{ID: "rep-1", Status: "filed", CapturedAt: *now}); err != nil {
		t.Fatal(err)
	}
	// Burn the first-ever sweep so it does not mask the open-report path.
	mustTick(t, isrv.URL, d.DB, Hooks{})
	base := int(pulls.Load())
	for i := 0; i < 3; i++ { // three floor POSTs, report still open
		*now = now.Add(10 * time.Minute)
		mustTick(t, isrv.URL, d.DB, Hooks{})
	}
	if got, want := int(pulls.Load())-base, 3; got != want {
		t.Fatalf("pulls over 3 POST ticks with an open report = %d, want %d", got, want)
	}
	st.Store("closed_completed")
	*now = now.Add(10 * time.Minute)
	mustTick(t, isrv.URL, d.DB, Hooks{}) // this pull learns the close
	closedAt := int(pulls.Load())
	for i := 0; i < 5; i++ {
		*now = now.Add(10 * time.Minute)
		mustTick(t, isrv.URL, d.DB, Hooks{})
	}
	if got, want := int(pulls.Load())-closedAt, 0; got != want {
		t.Fatalf("pulls after the ticket closed = %d, want %d", got, want)
	}
}

// An applied quick-button directive changes the layout salt mid-tick; the
// same-tick follow-up POST must still fire (its hash includes the salt).
func TestDirectiveLayoutChangeTriggersFollowUp(t *testing.T) {
	fakeClock(t)
	cloud, srv := newCheckinCloud(1)
	defer srv.Close()
	cloud.fakeCloud.directives = []map[string]any{
		{"id": "q1", "type": "set_quick_button_layout", "payload": map[string]any{"barcodes": `["b1","b2"]`}},
	}
	db := testDB(t)
	salt := "layout-1"
	var posted atomic.Int32
	hooks := Hooks{
		StateSalt:    func(context.Context) []byte { return []byte(salt) },
		ReportPosted: func() { posted.Add(1) },
		SetQuickButtonLayout: func(context.Context, []string) (string, error) {
			salt = "layout-2" // the applied directive reordered the sell screen
			return "ok", nil
		},
	}
	mustTick(t, srv.URL, db, hooks)
	if got, want := cloud.posts(), 2; got != want {
		t.Fatalf("posts = %d, want %d (tick POST + same-tick follow-up)", got, want)
	}
	if posted.Load() != 2 {
		t.Fatalf("ReportPosted ran %d times, want 2", posted.Load())
	}
}
