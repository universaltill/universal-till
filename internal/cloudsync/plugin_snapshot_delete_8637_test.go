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

// delSetup wires a gate whose "switched off" answer the test moves. While
// switched off the upload gate is closed too.
func delSetup(t *testing.T) *atomic.Bool {
	t.Helper()
	var off atomic.Bool
	SetPluginSnapshotEnv(&PluginSnapshotEnv{
		Allowed:     func(context.Context, string, string) bool { return !off.Load() },
		Version:     func(context.Context, string) string { return "1.2.3" },
		SwitchedOff: func(context.Context, string, string) bool { return off.Load() },
	})
	resetPluginSnapshotHold()
	t.Cleanup(func() { SetPluginSnapshotEnv(nil); resetPluginSnapshotHold() })
	return &off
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
	off := delSetup(t)
	feed := &delFeed{}
	url := delServer(t, feed)

	queueSnap(t, d.DB, "feed", `{"n":"canary-body"}`)
	runUpload(t, url, d.DB)
	if puts, dels := feed.counts(); puts != 1 || dels != 0 {
		t.Fatalf("puts %d dels %d after the first upload", puts, dels)
	}

	off.Store(true)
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
	off.Store(false)
	queueSnap(t, d.DB, "feed", `{"n":2}`)
	runUpload(t, url, d.DB)
	if puts, _ := feed.counts(); puts != 2 {
		t.Fatalf("puts %d: the new put was not uploaded", puts)
	}
	off.Store(true)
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

func TestPluginSnapshotNeverSentIsNotDeleted(t *testing.T) {
	d := openMigratedDB(t, "snapdel-never.db")
	off := delSetup(t)
	off.Store(true)
	feed := &delFeed{}
	url := delServer(t, feed)
	queueSnap(t, d.DB, "feed", `{"n":1}`)
	runUpload(t, url, d.DB)
	if puts, dels := feed.counts(); puts != 0 || dels != 0 {
		t.Fatalf("puts %d dels %d: a snapshot the cloud never got needs no delete", puts, dels)
	}
}

func TestPluginSnapshotUninstallIsDeleted(t *testing.T) {
	d := openMigratedDB(t, "snapdel-uninstall.db")
	delSetup(t)
	feed := &delFeed{}
	url := delServer(t, feed)
	queueSnap(t, d.DB, "feed", `{"n":1}`)
	runUpload(t, url, d.DB)
	if err := data.NewCloudSnapshotRepo(d.DB).DeleteForPlugin(context.Background(), snapPlugin, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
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
	if err := data.NewCloudSnapshotRepo(d.DB).DeleteForPlugin(context.Background(), snapPlugin, time.Now().UTC()); err != nil {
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
		{http.StatusForbidden, "main_till_required", false, true},
		{http.StatusNotFound, "not_found", false, true},
	}
	for _, c := range cases {
		t.Run(http.StatusText(c.status), func(t *testing.T) {
			d := openMigratedDB(t, "snapdel-answer.db")
			off := delSetup(t)
			feed := &delFeed{}
			url := delServer(t, feed)
			queueSnap(t, d.DB, "feed", `{"n":1}`)
			runUpload(t, url, d.DB)
			off.Store(true)
			feed.setDel(c.status, c.code)
			runUpload(t, url, d.DB)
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
				runUpload(t, url, d.DB)
				runUpload(t, url, d.DB)
				if _, dels := feed.counts(); dels != 3 {
					t.Fatalf("dels %d: once answered, the delete is done", dels)
				}
			}
		})
	}
}
