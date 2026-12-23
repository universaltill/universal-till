package cloudsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8637 (ADR-0270 section 4): the main till sends its queued plugin
// snapshots at the end of a check-in and, soon after a put, from a loop that
// only reads the local queue. A replica and an unenrolled till never do; a
// failure never fails the check-in. No plugin or feature is named here.

const snapPlugin = "com.example.snapshots"

type snapFeed struct {
	mu      sync.Mutex
	reqs    []snapReq
	status  int
	code    string
	retry   string
	hits    int
	badAuth int
}

type snapReq struct {
	query map[string][]string
	body  string
}

func (f *snapFeed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits++
	if r.Method != http.MethodPut || r.Header.Get("Authorization") != "Bearer tok-1" {
		f.badAuth++
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.status != 0 {
		if f.retry != "" {
			w.Header().Set("Retry-After", f.retry)
		}
		w.WriteHeader(f.status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": f.code, "message": "x"}})
		return
	}
	f.reqs = append(f.reqs, snapReq{query: r.URL.Query(), body: string(b)})
	_, _ = io.WriteString(w, `{"data":{"stored":true,"stale":false}}`)
}

func (f *snapFeed) set(status int, code, retry string) {
	f.mu.Lock()
	f.status, f.code, f.retry = status, code, retry
	f.mu.Unlock()
}

func (f *snapFeed) requests() []snapReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]snapReq(nil), f.reqs...)
}

func (f *snapFeed) hitCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits
}

func snapServer(t *testing.T, feed *snapFeed) string {
	t.Helper()
	cloud := &fakeCloud{entitlement: json.RawMessage(`{"plan":"shop","subscription_status":"active"}`)}
	mux := http.NewServeMux()
	mux.Handle("/v1/stores/plugin-records/snapshot", feed)
	mux.Handle("/", cloud.handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// resetPluginSnapshotHold ends the pause a 429 asked for.
func resetPluginSnapshotHold() {
	pluginSnapshotHold.mu.Lock()
	pluginSnapshotHold.until = time.Time{}
	pluginSnapshotHold.mu.Unlock()
}

// snapSetup opens the gate and clears the shared pause.
func snapSetup(t *testing.T, allowed bool) {
	t.Helper()
	SetPluginSnapshotEnv(&PluginSnapshotEnv{
		Allowed: func(context.Context, string, string) bool { return allowed },
		Version: func(context.Context, string) string { return "1.2.3" },
	})
	resetPluginSnapshotHold()
	t.Cleanup(func() { SetPluginSnapshotEnv(nil); resetPluginSnapshotHold() })
}

func queueSnap(t *testing.T, db *sql.DB, name, body string) {
	t.Helper()
	if _, _, err := data.NewCloudSnapshotRepo(db).Put(context.Background(), snapPlugin, name, []byte(body), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
}

func snapStatus(t *testing.T, db *sql.DB) data.CloudSnapshotStatus {
	t.Helper()
	st, err := data.NewCloudSnapshotRepo(db).Status(context.Background(), snapPlugin)
	if err != nil || len(st) != 1 {
		t.Fatalf("status %+v err %v", st, err)
	}
	return st[0]
}

func TestTickUploadsQueuedPluginSnapshotsOnTheMainTill(t *testing.T) {
	d := openMigratedDB(t, "snapup.db")
	snapSetup(t, true)
	queueSnap(t, d.DB, "feed", `{"n":1}`)
	feed := &snapFeed{}
	url := snapServer(t, feed)
	if err := Tick(context.Background(), testCfg(url), d.DB, Hooks{}); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	reqs := feed.requests()
	if len(reqs) != 1 {
		t.Fatalf("snapshot requests = %d, want 1", len(reqs))
	}
	q := reqs[0].query
	if q["store_id"][0] != "store-1" || q["plugin_id"][0] != snapPlugin || q["name"][0] != "feed" || q["rev"][0] != "1" || q["plugin_version"][0] != "1.2.3" || reqs[0].body != `{"n":1}` {
		t.Fatalf("request %+v", reqs[0])
	}
	if st := snapStatus(t, d.DB); st.Queued != 0 || st.LastSent == "" {
		t.Fatalf("status after an accepted upload: %+v", st)
	}
	// Nothing changed: the next check-in sends nothing.
	if err := Tick(context.Background(), testCfg(url), d.DB, Hooks{}); err != nil {
		t.Fatal(err)
	}
	if len(feed.requests()) != 1 {
		t.Fatal("an unchanged snapshot was uploaded again")
	}
}

func TestPluginSnapshotsNeverLeaveAReplicaOrAnUnenrolledTill(t *testing.T) {
	t.Run("replica", func(t *testing.T) {
		d := openMigratedDB(t, "snapreplica.db")
		snapSetup(t, true)
		queueSnap(t, d.DB, "feed", `{"n":1}`)
		if err := data.NewSettingsRepo(d.DB).Set(context.Background(), "sync.primary_url", "http://main"); err != nil {
			t.Fatal(err)
		}
		feed := &snapFeed{}
		uploadPluginSnapshots(context.Background(), testCfg(snapServer(t, feed)), d.DB)
		if feed.hitCount() != 0 {
			t.Fatal("a replica uploaded a snapshot")
		}
	})
	t.Run("unenrolled", func(t *testing.T) {
		d := openMigratedDB(t, "snapunenrolled.db")
		snapSetup(t, true)
		queueSnap(t, d.DB, "feed", `{"n":1}`)
		feed := &snapFeed{}
		cfg := testCfg(snapServer(t, feed))
		cfg.Marketplace.MerchantToken = ""
		uploadPluginSnapshots(context.Background(), cfg, d.DB)
		if feed.hitCount() != 0 {
			t.Fatal("an unenrolled till uploaded a snapshot")
		}
	})
}

func TestPluginSnapshotGateClosedOrMissingSendsNothing(t *testing.T) {
	for name, set := range map[string]func(){
		"closed": func() {
			SetPluginSnapshotEnv(&PluginSnapshotEnv{Allowed: func(context.Context, string, string) bool { return false }})
		},
		"missing": func() { SetPluginSnapshotEnv(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			d := openMigratedDB(t, "snapgate-"+name+".db")
			snapSetup(t, true)
			set()
			queueSnap(t, d.DB, "feed", `{"n":1}`)
			feed := &snapFeed{}
			if failed := uploadPluginSnapshots(context.Background(), testCfg(snapServer(t, feed)), d.DB); failed {
				t.Fatal("a closed gate is not a failure")
			}
			if feed.hitCount() != 0 {
				t.Fatal("the cloud was called with the gate closed")
			}
			if st := snapStatus(t, d.DB); st.Queued != 1 || st.LastRefusal != data.CloudSnapshotGateClosed {
				t.Fatalf("the row must stay queued, held back: %+v", st)
			}
		})
	}
}

func TestPluginSnapshotRefusalIsRecordedAndNeverFailsTheTick(t *testing.T) {
	d := openMigratedDB(t, "snaprefused.db")
	snapSetup(t, true)
	queueSnap(t, d.DB, "feed", `{"n":1}`)
	feed := &snapFeed{}
	feed.set(http.StatusBadRequest, "invalid_request", "")
	url := snapServer(t, feed)
	if err := Tick(context.Background(), testCfg(url), d.DB, Hooks{}); err != nil {
		t.Fatalf("a refused snapshot failed the check-in: %v", err)
	}
	if st := snapStatus(t, d.DB); st.LastRefusal != "invalid_request" || st.Queued != 1 {
		t.Fatalf("status %+v", st)
	}
	hits := feed.hitCount()
	resetPluginSnapshotHold()
	if err := Tick(context.Background(), testCfg(url), d.DB, Hooks{}); err != nil {
		t.Fatal(err)
	}
	if feed.hitCount() != hits {
		t.Fatal("a rev the cloud refused for its content was sent again")
	}
	// A new put is a new rev: tried again.
	feed.set(0, "", "")
	queueSnap(t, d.DB, "feed", `{"n":2}`)
	uploadPluginSnapshots(context.Background(), testCfg(url), d.DB)
	if reqs := feed.requests(); len(reqs) != 1 || reqs[0].query["rev"][0] != "2" {
		t.Fatalf("the new rev was not sent: %+v", reqs)
	}
}

func TestPluginSnapshotRateLimitPausesEveryPath(t *testing.T) {
	d := openMigratedDB(t, "snaplimited.db")
	snapSetup(t, true)
	queueSnap(t, d.DB, "feed", `{"n":1}`)
	feed := &snapFeed{}
	feed.set(http.StatusTooManyRequests, "rate_limited", "600")
	cfg := testCfg(snapServer(t, feed))
	if failed := uploadPluginSnapshots(context.Background(), cfg, d.DB); !failed {
		t.Fatal("a 429 must report failing")
	}
	if feed.hitCount() != 1 {
		t.Fatalf("hits = %d", feed.hitCount())
	}
	feed.set(0, "", "")
	uploadPluginSnapshots(context.Background(), cfg, d.DB)
	if feed.hitCount() != 1 {
		t.Fatal("the cloud was called again inside its Retry-After")
	}
	if st := snapStatus(t, d.DB); st.Queued != 1 || st.LastRefusal != "" {
		t.Fatalf("a rate-limited row stays queued with no refusal: %+v", st)
	}
	resetPluginSnapshotHold()
	uploadPluginSnapshots(context.Background(), cfg, d.DB)
	if len(feed.requests()) != 1 {
		t.Fatal("not sent once the pause ended")
	}
}

func TestPluginSnapshotLoopSendsSoonAfterAPutAndBacksOff(t *testing.T) {
	if pluginSnapshotInterval > 2*time.Second {
		t.Fatalf("loop interval %v exceeds the 2 s contract", pluginSnapshotInterval)
	}
	d := openMigratedDB(t, "snaploop.db")
	snapSetup(t, true)
	feed := &snapFeed{}
	url := snapServer(t, feed)
	old := pluginSnapshotInterval
	pluginSnapshotInterval = 20 * time.Millisecond
	t.Cleanup(func() { pluginSnapshotInterval = old })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); PluginSnapshotLoop(ctx, testCfg(url), d.DB) }()
	t.Cleanup(func() { cancel(); <-done })

	time.Sleep(100 * time.Millisecond)
	if feed.hitCount() != 0 {
		t.Fatal("an empty queue called the cloud")
	}
	queueSnap(t, d.DB, "feed", `{"n":1}`)
	waitFor(t, "the upload after a put", func() bool { return len(feed.requests()) == 1 })

	// The cloud is down: one attempt, then the loop backs off (30 s) instead
	// of dialling every interval.
	feed.set(http.StatusServiceUnavailable, "", "")
	queueSnap(t, d.DB, "feed", `{"n":2}`)
	waitFor(t, "the failed attempt", func() bool { return feed.hitCount() == 2 })
	time.Sleep(200 * time.Millisecond)
	if feed.hitCount() != 2 {
		t.Fatalf("hits = %d: the loop did not back off after a failure", feed.hitCount())
	}
}
