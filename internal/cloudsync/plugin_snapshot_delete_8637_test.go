package cloudsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// ADR-0270 section 5, contract B2 (ut-docs#8637): when the upload of a
// snapshot the cloud holds is switched off on the main till, the till sends
// ONE delete for it; a later upload re-arms it. No plugin or feature is
// named here.

type delFeed struct {
	mu        sync.Mutex
	puts      int
	dels      []map[string][]string
	delStatus int
	delCode   string
	bodies    int
}

func (f *delFeed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer tok-1" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodPut:
		f.puts++
		_, _ = io.WriteString(w, `{"data":{"stored":true,"stale":false}}`)
	case http.MethodDelete:
		if len(b) > 0 {
			f.bodies++
		}
		f.dels = append(f.dels, r.URL.Query())
		if f.delStatus != 0 {
			w.WriteHeader(f.delStatus)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": f.delCode, "message": "x"}})
			return
		}
		_, _ = io.WriteString(w, `{"data":{"deleted":true}}`)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *delFeed) counts() (puts, dels int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.puts, len(f.dels)
}

func (f *delFeed) setDel(status int, code string) {
	f.mu.Lock()
	f.delStatus, f.delCode = status, code
	f.mu.Unlock()
}

func delServer(t *testing.T, feed *delFeed) string {
	t.Helper()
	cloud := &fakeCloud{entitlement: json.RawMessage(`{"plan":"shop","subscription_status":"active"}`)}
	mux := http.NewServeMux()
	mux.Handle("/v1/stores/plugin-records/snapshot", feed)
	mux.Handle("/", cloud.handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// delSetup wires one declared snapshot per name whose switch the test
// moves ("on"/"off"; missing = unknown). The upload gate follows the switch.
// It returns the switch map setter and a clock the test can move.
type delEnv struct {
	mu  sync.Mutex
	sw  map[string]string
	now time.Time
}

func (e *delEnv) set(name, v string) { e.mu.Lock(); e.sw[name] = v; e.mu.Unlock() }
func (e *delEnv) get(name string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sw[name]
}
func (e *delEnv) advance(d time.Duration) { e.mu.Lock(); e.now = e.now.Add(d); e.mu.Unlock() }

func delSetup(t *testing.T, names ...string) *delEnv {
	t.Helper()
	if len(names) == 0 {
		names = []string{"feed"}
	}
	e := &delEnv{sw: map[string]string{}, now: time.Now()}
	for _, n := range names {
		e.sw[n] = "on"
	}
	SetPluginSnapshotEnv(&PluginSnapshotEnv{
		Allowed: func(_ context.Context, _, n string) bool { return e.get(n) == "on" },
		Version: func(context.Context, string) string { return "1.2.3" },
		Declared: func(context.Context) []data.CloudSnapshotRef {
			var out []data.CloudSnapshotRef
			for _, n := range names {
				out = append(out, data.CloudSnapshotRef{PluginID: snapPlugin, Name: n})
			}
			return out
		},
		SwitchState: func(_ context.Context, _, n string) data.CloudSnapshotSwitch {
			return map[string]data.CloudSnapshotSwitch{"on": data.SnapshotSwitchOn, "off": data.SnapshotSwitchOff, "held": data.SnapshotSwitchOffGrantHeld}[e.get(n)]
		},
	})
	prevNow, prevEvery := pluginSnapshotNow, pluginSnapshotObserveEvery
	pluginSnapshotNow = func() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now }
	pluginSnapshotObserveEvery = 0
	resetPluginSnapshotObserved()
	resetPluginSnapshotHold()
	t.Cleanup(func() {
		SetPluginSnapshotEnv(nil)
		resetPluginSnapshotHold()
		resetPluginSnapshotObserved()
		pluginSnapshotNow, pluginSnapshotObserveEvery = prevNow, prevEvery
	})
	return e
}

func runUpload(t *testing.T, url string, db *sql.DB) {
	t.Helper()
	resetPluginSnapshotHold()
	uploadPluginSnapshots(context.Background(), testCfg(url), db)
}

func TestPluginSnapshotSwitchedOffIsDeletedOnceAndReArmedByAnUpload(t *testing.T) {
	var buf lockedBuf
	t.Cleanup(logging.CaptureForTest(&buf))
	d := openMigratedDB(t, "snapdel.db")
	env := delSetup(t)
	feed := &delFeed{}
	url := delServer(t, feed)

	queueSnap(t, d.DB, "feed", `{"n":"canary-body"}`)
	runUpload(t, url, d.DB)
	if puts, dels := feed.counts(); puts != 1 || dels != 0 {
		t.Fatalf("puts %d dels %d after the first upload", puts, dels)
	}

	env.set("feed", "off")
	runUpload(t, url, d.DB)
	if _, dels := feed.counts(); dels != 1 {
		t.Fatalf("dels %d, want one delete once switched off", dels)
	}
	q := feed.dels[0]
	if len(q) != 3 || q["store_id"][0] != "store-1" || q["plugin_id"][0] != snapPlugin || q["name"][0] != "feed" || feed.bodies != 0 {
		t.Fatalf("delete query %v bodies %d", q, feed.bodies)
	}
	for i := 0; i < 3; i++ {
		runUpload(t, url, d.DB)
	}
	if puts, dels := feed.counts(); puts != 1 || dels != 1 {
		t.Fatalf("later runs: puts %d dels %d, want nothing more", puts, dels)
	}
	if err := Tick(context.Background(), testCfg(url), d.DB, Hooks{}); err != nil {
		t.Fatal(err)
	}
	if _, dels := feed.counts(); dels != 1 {
		t.Fatal("a check-in sent the delete again")
	}

	// Back on, a new put: uploaded again; switched off again: deleted again.
	env.set("feed", "on")
	queueSnap(t, d.DB, "feed", `{"n":2}`)
	runUpload(t, url, d.DB)
	if puts, _ := feed.counts(); puts != 2 {
		t.Fatalf("puts %d: the new put was not uploaded", puts)
	}
	env.set("feed", "off")
	runUpload(t, url, d.DB)
	if _, dels := feed.counts(); dels != 2 {
		t.Fatalf("dels %d: the second switch-off was not deleted", dels)
	}

	logged := buf.String()
	if strings.Contains(logged, snapPlugin) || strings.Contains(logged, "canary") || strings.Contains(logged, "tok-1") {
		t.Fatalf("the log names the plugin, the body or the token:\n%s", logged)
	}
	if !strings.Contains(logged, "plugin snapshot delete") {
		t.Fatalf("the delete is not logged at all:\n%s", logged)
	}
}

// G2: a declared snapshot this till never uploaded (an earlier main till,
// or a restore, may have) is deleted once it is switched off, once.
func TestPluginSnapshotNeverSentButOnIsDeletedOnSwitchOff(t *testing.T) {
	d := openMigratedDB(t, "snapdel-never.db")
	env := delSetup(t)
	feed := &delFeed{}
	url := delServer(t, feed)
	runUpload(t, url, d.DB) // seen on, nothing queued
	env.set("feed", "off")
	runUpload(t, url, d.DB)
	runUpload(t, url, d.DB)
	if puts, dels := feed.counts(); puts != 0 || dels != 1 {
		t.Fatalf("puts %d dels %d, want one delete for the declared snapshot", puts, dels)
	}
}

// First sight (a restored, re-enrolled or replacement main till): off only
// by the plugin's own setting, grant held -> one delete, none later. Off
// without the grant, on, or a satellite -> none.
func TestPluginSnapshotFirstSightOffWithGrantHeld(t *testing.T) {
	t.Run("grant held, setting off", func(t *testing.T) {
		d := openMigratedDB(t, "snapdel-first.db")
		env := delSetup(t)
		env.set("feed", "held")
		feed := &delFeed{}
		url := delServer(t, feed)
		for range 3 {
			runUpload(t, url, d.DB)
		}
		if puts, dels := feed.counts(); puts != 0 || dels != 1 {
			t.Fatalf("puts %d dels %d, want exactly one delete", puts, dels)
		}
	})
	t.Run("setting on", func(t *testing.T) {
		d := openMigratedDB(t, "snapdel-first-on.db")
		delSetup(t)
		feed := &delFeed{}
		url := delServer(t, feed)
		runUpload(t, url, d.DB)
		if _, dels := feed.counts(); dels != 0 {
			t.Fatal("a delete while on")
		}
	})
	t.Run("satellite", func(t *testing.T) {
		d := openMigratedDB(t, "snapdel-first-sat.db")
		env := delSetup(t)
		env.set("feed", "held")
		if err := data.NewSettingsRepo(d.DB).Set(context.Background(), "sync.primary_url", "http://main"); err != nil {
			t.Fatal(err)
		}
		feed := &delFeed{}
		url := delServer(t, feed)
		runUpload(t, url, d.DB)
		if _, dels := feed.counts(); dels != 0 {
			t.Fatal("a satellite till sent a delete")
		}
	})
}

// Never seen on, without the grant (off since the till first looked), or
// unknown: no delete.
func TestPluginSnapshotNeverOnIsNotDeleted(t *testing.T) {
	d := openMigratedDB(t, "snapdel-never-on.db")
	env := delSetup(t, "feed", "unknown")
	env.set("feed", "off")
	env.set("unknown", "")
	feed := &delFeed{}
	url := delServer(t, feed)
	queueSnap(t, d.DB, "feed", `{"n":1}`)
	runUpload(t, url, d.DB)
	if puts, dels := feed.counts(); puts != 0 || dels != 0 {
		t.Fatalf("puts %d dels %d", puts, dels)
	}
}

// G1: off, on, off again before the new put was uploaded: one delete.
// Off, on, the new put accepted: no delete (the upload replaced the copy).
func TestPluginSnapshotOffOnOff(t *testing.T) {
	t.Run("off again before upload", func(t *testing.T) {
		d := openMigratedDB(t, "snapdel-g1.db")
		env := delSetup(t)
		feed := &delFeed{}
		url := delServer(t, feed)
		runUpload(t, url, d.DB)
		// Off and on again between two runs is not seen; off seen, then on
		// with a put queued while the cloud is unreachable for the put.
		env.set("feed", "off")
		feed.setDel(http.StatusServiceUnavailable, "")
		runUpload(t, url, d.DB)
		env.set("feed", "on")
		queueSnap(t, d.DB, "feed", `{"n":2}`)
		env.set("feed", "off")
		feed.setDel(0, "")
		env.advance(time.Hour)
		runUpload(t, url, d.DB)
		if puts, dels := feed.counts(); puts != 0 || dels != 2 {
			t.Fatalf("puts %d dels %d, want the delete retried and answered, no put", puts, dels)
		}
		runUpload(t, url, d.DB)
		if _, dels := feed.counts(); dels != 2 {
			t.Fatal("deleted again")
		}
	})
	t.Run("upload accepted", func(t *testing.T) {
		d := openMigratedDB(t, "snapdel-g1b.db")
		env := delSetup(t)
		feed := &delFeed{}
		url := delServer(t, feed)
		runUpload(t, url, d.DB)
		env.set("feed", "off")
		feed.setDel(http.StatusServiceUnavailable, "")
		runUpload(t, url, d.DB)
		env.set("feed", "on")
		queueSnap(t, d.DB, "feed", `{"n":2}`)
		feed.setDel(0, "")
		env.advance(time.Hour)
		runUpload(t, url, d.DB)
		runUpload(t, url, d.DB)
		if puts, dels := feed.counts(); puts != 1 || dels != 1 {
			t.Fatalf("puts %d dels %d: the accepted put must clear the delete (only the first, failed, delete)", puts, dels)
		}
	})
}

// G3: a delete that stays pending does not hold back another snapshot's
// upload in the same run, and waits for its own retry.
func TestPluginSnapshotFailingDeleteDoesNotBlockUploads(t *testing.T) {
	d := openMigratedDB(t, "snapdel-g3.db")
	env := delSetup(t, "feed", "other")
	feed := &delFeed{}
	url := delServer(t, feed)
	runUpload(t, url, d.DB)
	env.set("feed", "off")
	feed.setDel(http.StatusServiceUnavailable, "")
	queueSnap(t, d.DB, "other", `{"n":1}`)
	runUpload(t, url, d.DB)
	if puts, dels := feed.counts(); puts != 1 || dels != 1 {
		t.Fatalf("puts %d dels %d: the other snapshot must still be uploaded", puts, dels)
	}
	runUpload(t, url, d.DB)
	if _, dels := feed.counts(); dels != 1 {
		t.Fatal("the failed delete was retried before its own backoff")
	}
	env.advance(time.Hour)
	runUpload(t, url, d.DB)
	if _, dels := feed.counts(); dels != 2 {
		t.Fatal("the failed delete was not retried after its backoff")
	}
}

func TestPluginSnapshotUninstallIsDeleted(t *testing.T) {
	d := openMigratedDB(t, "snapdel-uninstall.db")
	env := delSetup(t)
	feed := &delFeed{}
	url := delServer(t, feed)
	queueSnap(t, d.DB, "feed", `{"n":1}`)
	runUpload(t, url, d.DB)
	if err := data.NewCloudSnapshotRepo(d.DB).DeleteForPlugin(context.Background(), snapPlugin, []string{"feed"}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	env.set("feed", "") // uninstalled: no longer declared, state unknown
	runUpload(t, url, d.DB)
	if _, dels := feed.counts(); dels != 1 {
		t.Fatalf("dels %d, want the uninstalled plugin's snapshot deleted", dels)
	}
	runUpload(t, url, d.DB)
	if _, dels := feed.counts(); dels != 1 {
		t.Fatal("deleted twice")
	}
}

func TestPluginSnapshotDeleteNeverFromASatellite(t *testing.T) {
	d := openMigratedDB(t, "snapdel-satellite.db")
	delSetup(t)
	feed := &delFeed{}
	url := delServer(t, feed)
	queueSnap(t, d.DB, "feed", `{"n":1}`)
	runUpload(t, url, d.DB)
	if err := data.NewCloudSnapshotRepo(d.DB).DeleteForPlugin(context.Background(), snapPlugin, []string{"feed"}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := data.NewSettingsRepo(d.DB).Set(context.Background(), "sync.primary_url", "http://main"); err != nil {
		t.Fatal(err)
	}
	runUpload(t, url, d.DB)
	if _, dels := feed.counts(); dels != 0 {
		t.Fatal("a satellite till sent a delete")
	}
}

func TestPluginSnapshotDeleteAnswers(t *testing.T) {
	cases := []struct {
		status    int
		code      string
		retried   bool
		wantFinal bool
	}{
		{http.StatusServiceUnavailable, "", true, false},
		{http.StatusForbidden, "something_new", true, false},
		{http.StatusForbidden, "main_till_required", false, true},
		{http.StatusNotFound, "not_found", false, true},
	}
	for _, c := range cases {
		t.Run(http.StatusText(c.status)+" "+c.code, func(t *testing.T) {
			d := openMigratedDB(t, "snapdel-answer.db")
			env := delSetup(t)
			feed := &delFeed{}
			url := delServer(t, feed)
			queueSnap(t, d.DB, "feed", `{"n":1}`)
			runUpload(t, url, d.DB)
			env.set("feed", "off")
			feed.setDel(c.status, c.code)
			runUpload(t, url, d.DB)
			env.advance(time.Hour)
			runUpload(t, url, d.DB)
			_, dels := feed.counts()
			if c.retried && dels != 2 {
				t.Fatalf("dels %d: a %d must be retried", dels, c.status)
			}
			if c.wantFinal && dels != 1 {
				t.Fatalf("dels %d: a %d %s is final", dels, c.status, c.code)
			}
			if c.retried {
				feed.setDel(0, "")
				env.advance(time.Hour)
				runUpload(t, url, d.DB)
				env.advance(time.Hour)
				runUpload(t, url, d.DB)
				if _, dels := feed.counts(); dels != 3 {
					t.Fatalf("dels %d: once answered, the delete is done", dels)
				}
			}
		})
	}
}

// The switch check reads plugin manifests, so it runs at most every
// pluginSnapshotObserveEvery, not on every 2 s tick; a switch-off is still
// deleted within that time.
func TestPluginSnapshotSwitchIsCheckedAtMostEveryInterval(t *testing.T) {
	d := openMigratedDB(t, "snapdel-every.db")
	env := delSetup(t)
	pluginSnapshotObserveEvery = 30 * time.Second
	var checks atomic.Int32
	e := pluginSnapshotEnv.Load()
	inner := e.SwitchState
	e.SwitchState = func(ctx context.Context, p, n string) data.CloudSnapshotSwitch {
		checks.Add(1)
		return inner(ctx, p, n)
	}
	feed := &delFeed{}
	url := delServer(t, feed)
	runUpload(t, url, d.DB)
	env.set("feed", "off")
	runUpload(t, url, d.DB)
	if got := checks.Load(); got != 1 {
		t.Fatalf("switch checked %d times within the interval, want 1", got)
	}
	if _, dels := feed.counts(); dels != 0 {
		t.Fatal("deleted without a switch check")
	}
	env.advance(31 * time.Second)
	runUpload(t, url, d.DB)
	if _, dels := feed.counts(); checks.Load() != 2 || dels != 1 {
		t.Fatalf("checks %d dels %d after the interval", checks.Load(), dels)
	}
}

// resetPluginSnapshotObserved forgets the last switch check (test helper,
// kept out of the build like resetPluginSnapshotHold).
func resetPluginSnapshotObserved() {
	pluginSnapshotObserved.mu.Lock()
	pluginSnapshotObserved.last = time.Time{}
	pluginSnapshotObserved.mu.Unlock()
}
