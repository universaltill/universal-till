package server

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	appdb "github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/diskspace"
	"github.com/universaltill/universal-till/internal/housekeeping"
	"github.com/universaltill/universal-till/internal/issuereport"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/stagedupload"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// syncBuffer is a mutex-guarded buffer so a background goroutine's logger can
// be read by the test without a data race.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Revocation checking only exists when a marketplace endpoint is configured —
// without one there is nothing to poll.
func TestNewBackgroundJobs_RevocationCheckerGatedOnEndpoint(t *testing.T) {
	logger := log.New(io.Discard, "", 0)

	noEndpoint := NewBackgroundJobs(nil, nil, &config.Config{}, logger, nil)
	if noEndpoint.revocationChecker != nil {
		t.Fatal("revocation checker created without a marketplace endpoint")
	}
	if noEndpoint.telemetryClient == nil {
		t.Fatal("telemetry client should always be constructed")
	}

	cfg := &config.Config{}
	cfg.Marketplace.EndpointURL = "http://127.0.0.1:1"
	withEndpoint := NewBackgroundJobs(nil, nil, cfg, logger, nil)
	if withEndpoint.revocationChecker == nil {
		t.Fatal("revocation checker missing despite a configured endpoint")
	}
}

// Context cancellation stops the scheduler loops: with a permanently failing
// marketplace the revocation poll keeps firing, until cancel.
func TestBackgroundJobsStart_CancelStopsLoops(t *testing.T) {
	requests := make(chan struct{}, 256)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requests <- struct{}{}:
		default:
		}
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	bj := &BackgroundJobs{
		revocationChecker:  plugins.NewRevocationChecker(nil, srv.URL, nil),
		cfg:                &config.Config{},
		logger:             log.New(io.Discard, "", 0),
		telemetryInterval:  time.Hour,
		revocationInterval: 20 * time.Millisecond,
	}
	bj.Start(ctx, &wg)

	select {
	case <-requests:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler never reached the marketplace")
	}

	// Before cancel: wg must NOT already be at zero (a missing wg.Add on any
	// of the 2 job goroutines would let Wait return instantly, vacuously
	// "passing" the check below without ever tracking them).
	if waitWithin(&wg, 150*time.Millisecond) {
		t.Fatal("wg.Wait() returned before ctx was even cancelled — job goroutines not tracked")
	}

	cancel()

	// Deterministic proof the 2 job goroutines actually exited (not just a
	// timing-based inference from silence on the requests channel below).
	if !waitWithin(&wg, 5*time.Second) {
		t.Fatal("BackgroundJobs goroutines did not join wg within 5s of context cancel")
	}

	time.Sleep(100 * time.Millisecond) // let in-flight attempts finish
	for {                              // drain everything that raced the cancel
		select {
		case <-requests:
			continue
		default:
		}
		break
	}
	time.Sleep(200 * time.Millisecond)
	select {
	case <-requests:
		t.Fatal("scheduler kept polling after context cancel")
	default:
	}
}

// The telemetry tick logs failures instead of crashing the scheduler — proven
// with a real TelemetryClient over a closed DB.
func TestBackgroundJobsStart_TelemetryFailureIsLoggedNotFatal(t *testing.T) {
	d, err := appdb.Open(testsupport.MigratedDBFile(t, "telemetry.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB := d.DB
	d.Close() // every query now fails

	logBuf := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	bj := &BackgroundJobs{
		telemetryClient: plugins.NewTelemetryClient(sqlDB, func() plugins.TelemetryIdentity {
			return plugins.TelemetryIdentity{EndpointURL: "http://127.0.0.1:1", DeviceID: "dev", MerchantID: "merchant", StoreID: "store", Token: "tok"}
		}),
		cfg:                &config.Config{},
		logger:             log.New(logBuf, "", 0),
		telemetryInterval:  20 * time.Millisecond,
		revocationInterval: time.Hour,
	}
	bj.Start(ctx, &sync.WaitGroup{})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(logBuf.String(), "telemetry report failed") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("telemetry failure never logged; log was:\n%s", logBuf.String())
}

// The revocation tick polls the marketplace's revocation feed when configured.
func TestBackgroundJobsStart_RevocationTickPollsFeed(t *testing.T) {
	requests := make(chan string, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requests <- r.URL.Path:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"revocations":[]}`))
	}))
	t.Cleanup(srv.Close)

	logBuf := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	bj := &BackgroundJobs{
		revocationChecker:  plugins.NewRevocationChecker(nil, srv.URL, nil),
		cfg:                &config.Config{},
		logger:             log.New(logBuf, "", 0),
		telemetryInterval:  time.Hour,
		revocationInterval: 20 * time.Millisecond,
	}
	bj.Start(ctx, &sync.WaitGroup{})

	select {
	case path := <-requests:
		if path != "/v1/revocations" {
			t.Fatalf("revocation poll hit %q, want /v1/revocations", path)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("revocation feed never polled")
	}
	if !strings.Contains(logBuf.String(), "checking for revoked plugins") {
		t.Fatalf("revocation check not logged; log was:\n%s", logBuf.String())
	}
}

// stubBrowser swaps startBrowser for a channel-reporting stub for the duration
// of the test — a real browser must never be spawned from a test run.
func stubBrowser(t *testing.T) chan string {
	t.Helper()
	urls := make(chan string, 4)
	old := startBrowser
	startBrowser = func(u string) {
		select {
		case urls <- u:
		default:
		}
	}
	t.Cleanup(func() { startBrowser = old })
	return urls
}

// Start serves the handler on the configured (here: ephemeral) port, opens the
// operator's browser at the address actually bound once accepting, leaves the
// shared cfg untouched (ut-docs#2990), and shuts down cleanly (returning nil)
// when the context is cancelled.
func TestStart_ServesOpensBrowserAndShutsDown(t *testing.T) {
	t.Setenv("UT_OPEN_BROWSER", "true")
	urls := stubBrowser(t)

	cfg := &config.Config{ListenAddr: "127.0.0.1:0"}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "till-ok")
	})
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	var wg sync.WaitGroup
	go func() { errCh <- Start(ctx, cfg, handler, nil, nil, nil, nil, &wg) }()

	var url string
	select {
	case url = <-urls:
	case <-time.After(10 * time.Second):
		t.Fatal("browser open never triggered")
	}

	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "till-ok" {
		t.Fatalf("GET %s -> %d %q, want 200 till-ok", url, resp.StatusCode, body)
	}

	// Before cancel: wg must NOT already be at zero — the shutdown goroutine
	// is alive but parked on <-ctx.Done(), so a missing wg.Add there would
	// let this vacuously "pass" without ever tracking it.
	if waitWithin(&wg, 150*time.Millisecond) {
		t.Fatal("wg.Wait() returned before ctx was even cancelled — shutdown goroutine not tracked")
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Start returned %v on graceful shutdown, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return after context cancel")
	}
	// Start's own graceful-shutdown goroutine (srv.Shutdown + supervisor.Shutdown)
	// must have fully finished by now too, not just be "probably done" —
	// net/http's Shutdown contract only guarantees Serve returns once listeners
	// close, so without wg tracking that goroutine, this could otherwise race.
	if !waitWithin(&wg, 2*time.Second) {
		t.Fatal("wg did not reach zero within 2s of Start returning — shutdown goroutine not joined")
	}
	// The browser must have been sent to the port actually bound (an
	// ephemeral one), not the :0 we asked for.
	if url == "http://127.0.0.1:0" || !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatalf("browser opened %q, want the bound 127.0.0.1:<port> address", url)
	}
	// ut-docs#2990: Start must not write the bound address back into the
	// shared config. Background goroutines started before Start (the cloud
	// link, via enroll.Effective) copy *cfg concurrently, so a write here is
	// a data race on every boot.
	if cfg.ListenAddr != "127.0.0.1:0" {
		t.Fatalf("Start rewrote cfg.ListenAddr to %q; the shared config must stay read-only", cfg.ListenAddr)
	}
}

// ut-docs#2990: goroutines started before Start read the shared config while
// Start binds. Under -race this fails if Start writes any field of *cfg.
func TestStart_DoesNotWriteSharedConfigWhileOthersReadIt(t *testing.T) {
	t.Setenv("UT_OPEN_BROWSER", "false")
	cfg := &config.Config{ListenAddr: "127.0.0.1:0"}
	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-stop:
				return
			default:
				c := *cfg // what enroll.Effective does per call
				_ = c
				runtime.Gosched()
			}
		}
	}()
	errCh := make(chan error, 1)
	var wg sync.WaitGroup
	go func() {
		errCh <- Start(ctx, cfg, http.NotFoundHandler(), nil, nil, nil, nil, &wg)
	}()
	time.Sleep(200 * time.Millisecond)
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Start: %v", err)
	}
	close(stop)
	<-readerDone
	wg.Wait()
	if cfg.ListenAddr != "127.0.0.1:0" {
		t.Fatalf("Start rewrote cfg.ListenAddr to %q", cfg.ListenAddr)
	}
}

// An unbindable address surfaces as an error, not a hang.
func TestStart_ReturnsErrorOnBadAddr(t *testing.T) {
	t.Setenv("UT_OPEN_BROWSER", "false")
	cfg := &config.Config{ListenAddr: "not-a-listen-addr"}
	err := Start(context.Background(), cfg, http.NewServeMux(), nil, nil, nil, nil, &sync.WaitGroup{})
	if err == nil {
		t.Fatal("Start succeeded on an unbindable address")
	}
}

// waitWithin reports whether wg.Wait() returns within d.
func waitWithin(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// With a DB configured, Start kicks off the related-items rebuild at startup
// (tills reboot daily — the strip must be fresh without waiting 24h).
func TestStart_WithDBRunsRelatedItemsRebuild(t *testing.T) {
	t.Setenv("UT_OPEN_BROWSER", "false")
	logBuf := &syncBuffer{}
	oldOut := log.Writer()
	log.SetOutput(logBuf)
	t.Cleanup(func() { log.SetOutput(oldOut) })

	dbPath := testsupport.MigratedDBFile(t, "till.db")
	d, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { d.Close() })

	cfg := &config.Config{ListenAddr: "127.0.0.1:0", DBPath: dbPath}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	var wg sync.WaitGroup
	go func() { errCh <- Start(ctx, cfg, http.NewServeMux(), nil, d.DB, nil, nil, &wg) }()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(logBuf.String(), "[RelatedItems] rebuilt") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(logBuf.String(), "[RelatedItems] rebuilt") {
		t.Fatalf("related-items rebuild never ran at startup; log:\n%s", logBuf.String())
	}

	// Before cancel: wg must NOT already be at zero — the daily-backup and
	// related-items goroutines are alive, parked on their own tickers, so a
	// missing wg.Add on either would let this vacuously "pass" below.
	if waitWithin(&wg, 150*time.Millisecond) {
		t.Fatal("wg.Wait() returned before ctx was even cancelled — a background goroutine was not tracked")
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Start returned %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return after cancel")
	}
	// The related-items ticker goroutine (which reads db) must have actually
	// exited by now — this test's own t.Cleanup closes d right after, and a
	// straggler reading a closed *sql.DB is exactly the bug class this
	// wg-joining fix exists to prevent.
	if !waitWithin(&wg, 2*time.Second) {
		t.Fatal("wg did not reach zero within 2s of Start returning — a background goroutine was left unjoined")
	}
}

// The daily backup snapshots when no fresh backup exists, then skips while one
// is newer than 24h — and never duplicates.
func TestRunDailyBackup_SnapshotsOnceThenSkipsFresh(t *testing.T) {
	dbPath := testsupport.MigratedDBFile(t, "till.db")
	assetsRoot := filepath.Join(t.TempDir(), "assets")
	d, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { d.Close() })

	runDailyBackup(d.DB, dbPath, assetsRoot)
	list, err := appdb.ListBackups(dbPath)
	if err != nil {
		t.Fatalf("list backups: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("after first run: %d backups, want 1", len(list))
	}

	// Age the backup to 2h old — still fresh (<24h), so the next run must
	// skip. Rename it to an older timestamped name AND backdate its mtime:
	// Snapshot() reuses a same-second filename, so without the rename an
	// always-snapshot regression would be invisible to this test.
	backupDir := filepath.Join(filepath.Dir(dbPath), "backups")
	oldName := "unitill-pos-" + time.Now().UTC().Add(-2*time.Hour).Format("20060102-150405") + ".db"
	if err := os.Rename(filepath.Join(backupDir, list[0].Name), filepath.Join(backupDir, oldName)); err != nil {
		t.Fatalf("rename backup: %v", err)
	}
	aged := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(backupDir, oldName), aged, aged); err != nil {
		t.Fatalf("backdate backup: %v", err)
	}

	runDailyBackup(d.DB, dbPath, assetsRoot) // 2h-old backup exists → must skip
	list, err = appdb.ListBackups(dbPath)
	if err != nil {
		t.Fatalf("list backups: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("after second run: %d backups, want still 1 (fresh one skipped)", len(list))
	}
	if list[0].Name != oldName {
		t.Fatalf("second run replaced the backup (%q -> %q) instead of skipping", oldName, list[0].Name)
	}
}

// openDailyNoPhotosProblems returns the still-open Problems keyed
// ProblemKeyDailyBackupNoPhotos (other ring entries are ignored).
func openDailyNoPhotosProblems() []logging.Problem {
	var out []logging.Problem
	for _, p := range logging.OpenProblems(time.Now(), time.Hour) {
		if p.Key == ProblemKeyDailyBackupNoPhotos {
			out = append(out, p)
		}
	}
	return out
}

// A daily snapshot that was written but could not include the photos
// (ut-docs#3991) is raised as a keyed Problem so it reaches the problems
// feed, the snapshot stays listed, and a later fully successful daily backup
// resolves it.
func TestRunDailyBackup_NoPhotosRaisesThenResolvesProblem(t *testing.T) {
	logging.ResetRecent()
	t.Cleanup(logging.ResetRecent)
	oldSeam := snapshotWithAssets
	t.Cleanup(func() { snapshotWithAssets = oldSeam })

	dbPath := testsupport.MigratedDBFile(t, "till.db")
	assetsRoot := filepath.Join(t.TempDir(), "assets")
	d, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { d.Close() })

	snapshotWithAssets = func(conn *sql.DB, p, _ string) (string, error) {
		path, serr := appdb.Snapshot(conn, p)
		if serr != nil {
			return "", serr
		}
		return path, errors.New("add photos to backup: boom")
	}
	runDailyBackup(d.DB, dbPath, assetsRoot)

	list, err := appdb.ListBackups(dbPath)
	if err != nil || len(list) != 1 {
		t.Fatalf("photo-less snapshot must stay listed: len=%d err=%v", len(list), err)
	}
	if got := openDailyNoPhotosProblems(); len(got) != 1 {
		t.Fatalf("want 1 open %q problem after a photo-less daily backup, got %v", ProblemKeyDailyBackupNoPhotos, got)
	}

	msg := openDailyNoPhotosProblems()[0].Msg
	if !strings.Contains(msg, "boom") || !strings.Contains(msg, logging.Redact(list[0].Name)) || strings.Contains(msg, filepath.Dir(dbPath)) {
		t.Fatalf("problem must carry the cause and the snapshot's file name, not its directory: %q", msg)
	}

	// A second photo-less day must not stack a second open entry: the
	// back-office panel shows only a handful of problems (review finding).
	ageNewestDailyBackup(t, dbPath, 72*time.Hour)
	runDailyBackup(d.DB, dbPath, assetsRoot)
	if list, err = appdb.ListBackups(dbPath); err != nil || len(list) != 2 {
		t.Fatalf("second photo-less run must add a snapshot: len=%d err=%v", len(list), err)
	}
	if got := openDailyNoPhotosProblems(); len(got) != 1 {
		t.Fatalf("want exactly 1 open %q problem after two photo-less days, got %v", ProblemKeyDailyBackupNoPhotos, got)
	}

	ageNewestDailyBackup(t, dbPath, 48*time.Hour)
	snapshotWithAssets = oldSeam // real seam: photos included, no error
	runDailyBackup(d.DB, dbPath, assetsRoot)

	list, err = appdb.ListBackups(dbPath)
	if err != nil || len(list) != 3 {
		t.Fatalf("third run must add a snapshot: len=%d err=%v", len(list), err)
	}
	if got := openDailyNoPhotosProblems(); len(got) != 0 {
		t.Fatalf("a fully successful daily backup must resolve the problem, still open: %v", got)
	}
}

// openDailyProblems returns the still-open Problems with the given key.
func openDailyProblems(key string) []logging.Problem {
	var out []logging.Problem
	for _, p := range logging.OpenProblems(time.Now(), time.Hour) {
		if p.Key == key {
			out = append(out, p)
		}
	}
	return out
}

// A failing snapshot is logged and raised as a keyed Problem, not fatal
// (ut-docs#3993).
func TestRunDailyBackup_SnapshotFailureLogged(t *testing.T) {
	logging.ResetRecent()
	t.Cleanup(logging.ResetRecent)
	logBuf := &syncBuffer{}
	oldOut := log.Writer()
	log.SetOutput(logBuf)
	t.Cleanup(func() { log.SetOutput(oldOut) })

	dbPath := testsupport.MigratedDBFile(t, "till.db")
	assetsRoot := filepath.Join(t.TempDir(), "assets")
	d, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	d.Close() // snapshot over a closed DB must fail

	runDailyBackup(d.DB, dbPath, assetsRoot)
	if !strings.Contains(logBuf.String(), "[Backup] snapshot failed") {
		t.Fatalf("snapshot failure not logged; log:\n%s", logBuf.String())
	}
	got := openDailyProblems(ProblemKeyDailyBackupFailed)
	if len(got) != 1 || !strings.HasPrefix(got[0].Msg, "[Backup] daily backup failed") {
		t.Fatalf("want 1 open %q problem, got %v", ProblemKeyDailyBackupFailed, got)
	}
}

// After a restart the Problems ring is empty; the still-fresh newest backup
// without photos re-raises the no-photos Problem once, never hourly
// (ut-docs#3993), and a backup that has the photos (or a shop with none)
// resolves it.
func TestRunDailyBackup_FreshNoPhotosReRaisedAfterRestart(t *testing.T) {
	logging.ResetRecent()
	t.Cleanup(logging.ResetRecent)
	oldSeam := snapshotWithAssets
	t.Cleanup(func() { snapshotWithAssets = oldSeam })

	dbPath := testsupport.MigratedDBFile(t, "till.db")
	assetsRoot := filepath.Join(t.TempDir(), "assets")
	if err := os.MkdirAll(filepath.Join(assetsRoot, "items"), 0o755); err != nil {
		t.Fatal(err)
	}
	photo := filepath.Join(assetsRoot, "items", "x.jpg")
	if err := os.WriteFile(photo, []byte("jpg"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { d.Close() })

	snapshotWithAssets = func(conn *sql.DB, p, _ string) (string, error) {
		path, serr := appdb.Snapshot(conn, p)
		if serr != nil {
			return "", serr
		}
		return path, errors.New("add photos to backup: boom")
	}
	runDailyBackup(d.DB, dbPath, assetsRoot)
	if got := openDailyNoPhotosProblems(); len(got) != 1 {
		t.Fatalf("want 1 open problem after photo-less backup, got %v", got)
	}

	logging.ResetRecent() // restart: the in-memory ring is gone
	runDailyBackup(d.DB, dbPath, assetsRoot)
	got := openDailyNoPhotosProblems()
	if len(got) != 1 {
		t.Fatalf("restart with a fresh photo-less backup must re-raise exactly 1 problem, got %v", got)
	}
	// The logger redacts the message, and some timestamped names look like a
	// card number to the redactor, so compare with the redacted name.
	if list, _ := appdb.ListBackups(dbPath); len(list) != 1 || !strings.Contains(got[0].Msg, logging.Redact(list[0].Name)) || strings.Contains(got[0].Msg, filepath.Dir(dbPath)) {
		t.Fatalf("re-raised problem must name the backup file only: %q", got[0].Msg)
	}

	runDailyBackup(d.DB, dbPath, assetsRoot) // the hourly loop must not stack
	if got := openDailyNoPhotosProblems(); len(got) != 1 {
		t.Fatalf("hourly re-check must not stack problems, got %v", got)
	}
	if n := len(logging.Recent()); n != 1 {
		t.Fatalf("hourly re-check must not re-log, ring has %d entries", n)
	}

	// The shop deletes its photos: nothing is lacking any more.
	if err := os.Remove(photo); err != nil {
		t.Fatal(err)
	}
	runDailyBackup(d.DB, dbPath, assetsRoot)
	if got := openDailyNoPhotosProblems(); len(got) != 0 {
		t.Fatalf("no photos left to lack: problem must resolve, got %v", got)
	}

	// Photo back, then a complete (real seam) backup resolves it on re-check.
	if err := os.WriteFile(photo, []byte("jpg"), 0o644); err != nil {
		t.Fatal(err)
	}
	runDailyBackup(d.DB, dbPath, assetsRoot)
	if got := openDailyNoPhotosProblems(); len(got) != 1 {
		t.Fatalf("want re-raise, got %v", got)
	}
	ageNewestDailyBackup(t, dbPath, 48*time.Hour)
	snapshotWithAssets = oldSeam
	runDailyBackup(d.DB, dbPath, assetsRoot)
	logging.ResetRecent()
	runDailyBackup(d.DB, dbPath, assetsRoot) // fresh, has the table
	if got := openDailyNoPhotosProblems(); len(got) != 0 {
		t.Fatalf("fresh backup with photos must not raise, got %v", got)
	}
}

// A fresh photo-less backup of a shop with no photos is not a problem.
func TestRunDailyBackup_FreshNoPhotosShopWithoutPhotos(t *testing.T) {
	logging.ResetRecent()
	t.Cleanup(logging.ResetRecent)
	dbPath := testsupport.MigratedDBFile(t, "till.db")
	assetsRoot := filepath.Join(t.TempDir(), "assets")
	d, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := appdb.Snapshot(d.DB, dbPath); err != nil { // plain, no table
		t.Fatal(err)
	}
	runDailyBackup(d.DB, dbPath, assetsRoot)
	if got := openDailyNoPhotosProblems(); len(got) != 0 {
		t.Fatalf("shop without photos must not raise, got %v", got)
	}
}

// A snapshot that fails entirely raises one keyed Problem (never stacking),
// and a written snapshot or a fresh backup resolves it (ut-docs#3993).
func TestRunDailyBackup_TotalFailureRaisesThenResolves(t *testing.T) {
	logging.ResetRecent()
	t.Cleanup(logging.ResetRecent)
	oldSeam := snapshotWithAssets
	t.Cleanup(func() { snapshotWithAssets = oldSeam })

	dbPath := testsupport.MigratedDBFile(t, "till.db")
	assetsRoot := filepath.Join(t.TempDir(), "assets")
	d, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { d.Close() })

	snapshotWithAssets = func(*sql.DB, string, string) (string, error) {
		return "", errors.New("disk full")
	}
	runDailyBackup(d.DB, dbPath, assetsRoot)
	got := openDailyProblems(ProblemKeyDailyBackupFailed)
	if len(got) != 1 || !strings.Contains(got[0].Msg, "disk full") {
		t.Fatalf("want 1 open failed problem with cause, got %v", got)
	}
	runDailyBackup(d.DB, dbPath, assetsRoot)
	if got := openDailyProblems(ProblemKeyDailyBackupFailed); len(got) != 1 {
		t.Fatalf("two failing runs must leave 1 open problem, got %v", got)
	}

	snapshotWithAssets = oldSeam
	runDailyBackup(d.DB, dbPath, assetsRoot)
	if got := openDailyProblems(ProblemKeyDailyBackupFailed); len(got) != 0 {
		t.Fatalf("a written snapshot must resolve the failure, got %v", got)
	}

	// Fresh backup present (e.g. manual "Back up now") resolves a failure.
	logging.L().WarnProblemf(ProblemKeyDailyBackupFailed, "[Backup] daily backup failed: x")
	runDailyBackup(d.DB, dbPath, assetsRoot)
	if got := openDailyProblems(ProblemKeyDailyBackupFailed); len(got) != 0 {
		t.Fatalf("fresh-skip must resolve the failure, got %v", got)
	}
}

// An address that can't be parsed surfaces the original bind error.
func TestListenWithFallback_UnparseableAddr(t *testing.T) {
	ln, _, err := listenWithFallback("completely bogus")
	if err == nil {
		ln.Close()
		t.Fatal("bound a nonsense address")
	}
}

// When the requested port AND the next 20 are all busy, the OS picks any free
// port — startup still succeeds.
func TestListenWithFallback_LastResortAnyFreePort(t *testing.T) {
	base, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("bind base: %v", err)
	}
	defer base.Close()
	_, portStr, _ := net.SplitHostPort(base.Addr().String())
	basePort, _ := strconv.Atoi(portStr)

	// Occupy base+1..base+20 ourselves; any we can't bind are busy anyway.
	// (Tiny TOCTOU window: a port busy at hold time could free before the
	// call under test and be bound in-range — vanishingly rare on CI, where
	// these ports are almost always free for us to hold.)
	var held []net.Listener
	defer func() {
		for _, l := range held {
			l.Close()
		}
	}()
	for p := basePort + 1; p <= basePort+20; p++ {
		if l, e := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p))); e == nil {
			held = append(held, l)
		}
	}

	ln, addr, err := listenWithFallback(base.Addr().String())
	if err != nil {
		t.Fatalf("last-resort bind failed: %v", err)
	}
	defer ln.Close()
	_, gotPortStr, _ := net.SplitHostPort(addr)
	gotPort, _ := strconv.Atoi(gotPortStr)
	if gotPort >= basePort && gotPort <= basePort+20 {
		t.Fatalf("bound %d inside the busy range %d..%d", gotPort, basePort, basePort+20)
	}
}

func TestShouldOpenBrowser(t *testing.T) {
	cases := []struct {
		name     string
		openEnv  string
		kioskEnv string
		want     bool
	}{
		{"explicit on", "true", "", true},
		{"explicit off", "false", "", false},
		{"garbage value means off", "sideways", "", false},
		{"kiosk suppresses", "", "1", false},
		{"kiosk garbage ignored", "", "sideways", true},
		{"default on", "", "", true},
		{"explicit on wins over kiosk", "1", "1", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("UT_OPEN_BROWSER", tc.openEnv)
			t.Setenv("UT_KIOSK", tc.kioskEnv)
			if got := shouldOpenBrowser(); got != tc.want {
				t.Fatalf("shouldOpenBrowser() = %v, want %v", got, tc.want)
			}
		})
	}
}

// Wildcard bind hosts are normalized to localhost so the opened URL is
// actually reachable from the operator's browser.
func TestOpenSetupPage_NormalizesWildcardHost(t *testing.T) {
	urls := stubBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("bind: %v", err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	openSetupPage(net.JoinHostPort("0.0.0.0", port))

	select {
	case got := <-urls:
		want := "http://localhost:" + port
		if got != want {
			t.Fatalf("opened %q, want %q", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("browser never opened")
	}
}

// A malformed listen address is a silent no-op — never a crash, never a
// browser pointed at garbage.
func TestOpenSetupPage_BadAddrIsNoop(t *testing.T) {
	urls := stubBrowser(t)
	openSetupPage("garbage")
	select {
	case got := <-urls:
		t.Fatalf("browser opened %q for a garbage address", got)
	default:
	}
}

// The browser open waits for the server to start accepting: a listener that
// appears shortly after the call still gets the page opened at the right URL.
func TestOpenSetupPage_WaitsForListener(t *testing.T) {
	urls := stubBrowser(t)
	// Reserve a port, free it, then re-bind it after a delay.
	tmp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("bind: %v", err)
	}
	addr := tmp.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	tmp.Close()

	lateCh := make(chan net.Listener, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		if l, e := net.Listen("tcp", addr); e == nil {
			lateCh <- l
		}
	}()
	t.Cleanup(func() {
		select {
		case l := <-lateCh:
			l.Close()
		default:
		}
	})

	start := time.Now()
	openSetupPage(addr)
	select {
	case got := <-urls:
		want := "http://127.0.0.1:" + port
		if got != want {
			t.Fatalf("opened %q, want %q", got, want)
		}
		if time.Since(start) > 8*time.Second {
			t.Fatalf("open took %v — the accept-wait loop is not working", time.Since(start))
		}
	default:
		t.Fatal("browser never opened")
	}
}

// ut-docs#3092: the hourly backup loop runs housekeeping at most once per
// housekeeping.Interval — a pre-restore copy past its age limit goes on the
// first call; one added later survives until the next interval. With no
// database the statutory floor falls back to GlobalArchiveMinDays (10
// years, ut-docs#3365), so the fixtures are named (and aged) from 2010.
// isolateStagedUploads points the staged-upload sweep at root/tmp, so a
// housekeeping run never deletes from the real system temp dir
// (ut-docs#3955 review).
func isolateStagedUploads(t *testing.T, root string) {
	t.Helper()
	orig := stagedupload.Dir
	stagedupload.Dir = func() string { return filepath.Join(root, "tmp") }
	t.Cleanup(func() { stagedupload.Dir = orig })
}

func TestRunHousekeeping_OncePerInterval(t *testing.T) {
	fakeDisk(t, 1<<40, 1<<40)
	root := t.TempDir()
	origData, origPending := paths.DataDir(), issuereport.PendingDir
	paths.Init(root)
	issuereport.PendingDir = filepath.Join(root, "issue-reports", "pending")
	t.Cleanup(func() { paths.Init(origData); issuereport.PendingDir = origPending })
	isolateStagedUploads(t, root)
	dbPath := filepath.Join(root, "unitill-pos.db")
	dir, err := appdb.BackupDir(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	old := now.Add(-60 * 24 * time.Hour)
	aged := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var s housekeeping.Schedule
	first := aged("pre-restore-20100101-000000.db")
	runHousekeeping(&s, nil, dbPath, now)
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatal("first run kept an expired pre-restore copy")
	}
	second := aged("pre-restore-20100102-000000.db")
	runHousekeeping(&s, nil, dbPath, now.Add(time.Hour))
	if _, err := os.Stat(second); err != nil {
		t.Fatal("ran again within the interval")
	}
	runHousekeeping(&s, nil, dbPath, now.Add(housekeeping.Interval))
	if _, err := os.Stat(second); !os.IsNotExist(err) {
		t.Fatal("did not run after a full interval")
	}
}

// ut-docs#3365: a pre-restore copy is a full former database (sales,
// payments, Z reports, audit log). runHousekeeping keeps every copy inside
// the shop country's archive_min_days floor, resolved from the live DB, even
// past housekeeping.PreRestoreMaxAge; a copy past the floor still goes.
func TestRunHousekeeping_KeepsPreRestoreCopiesInsideStatutoryFloor(t *testing.T) {
	fakeDisk(t, 1<<40, 1<<40)
	root := t.TempDir()
	origData, origPending := paths.DataDir(), issuereport.PendingDir
	paths.Init(root)
	issuereport.PendingDir = filepath.Join(root, "issue-reports", "pending")
	t.Cleanup(func() { paths.Init(origData); issuereport.PendingDir = origPending })
	isolateStagedUploads(t, root)
	dbPath := filepath.Join(root, "unitill-pos.db")
	d, err := appdb.Open(testsupport.MigratedDBFile(t, "hk_floor.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	// A 60-day floor: between PreRestoreMaxAge (30) and the 3650-day
	// fallback, so the test proves the resolved value is the one applied.
	for _, q := range []string{
		`UPDATE country_settings SET archive_min_days = 60 WHERE code = 'GB'`,
		`INSERT INTO settings (key, value) VALUES ('store.country', 'GB')`,
	} {
		if _, err := d.DB.Exec(q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	dir, err := appdb.BackupDir(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	write := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	inside := write("pre-restore-20260819-120000.db")  // 40 days: past maxAge, inside the floor
	outside := write("pre-restore-20260630-120000.db") // 90 days: past both

	var s housekeeping.Schedule
	runHousekeeping(&s, d.DB, dbPath, now)
	if _, err := os.Stat(inside); err != nil {
		t.Error("pre-restore copy inside the statutory floor was removed")
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Error("pre-restore copy past the statutory floor was kept")
	}
}

// ut-docs#3365 review finding: archive_min_days has no upper bound (only
// validateCountrySetting's floor), so a shop configuring an absurdly large
// "never purge" value must not overflow time.Duration (int64 nanoseconds,
// ~106,751 days) to a negative minRetain -- which would flip the floor OFF
// and delete a copy it was meant to protect, exactly backwards from
// "fail safe toward retaining, never toward deleting".
func TestRunHousekeeping_ClampsAbsurdArchiveRetentionInsteadOfOverflowing(t *testing.T) {
	fakeDisk(t, 1<<40, 1<<40)
	root := t.TempDir()
	origData, origPending := paths.DataDir(), issuereport.PendingDir
	paths.Init(root)
	issuereport.PendingDir = filepath.Join(root, "issue-reports", "pending")
	t.Cleanup(func() { paths.Init(origData); issuereport.PendingDir = origPending })
	isolateStagedUploads(t, root)
	dbPath := filepath.Join(root, "unitill-pos.db")
	d, err := appdb.Open(testsupport.MigratedDBFile(t, "hk_floor_overflow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	for _, q := range []string{
		`UPDATE country_settings SET archive_min_days = 999999999 WHERE code = 'GB'`,
		`INSERT INTO settings (key, value) VALUES ('store.country', 'GB')`,
	} {
		if _, err := d.DB.Exec(q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	dir, err := appdb.BackupDir(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	inside := filepath.Join(dir, "pre-restore-20260819-120000.db") // 40 days old
	if err := os.WriteFile(inside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	var s housekeeping.Schedule
	runHousekeeping(&s, d.DB, dbPath, now)
	if _, err := os.Stat(inside); err != nil {
		t.Error("an absurd archive_min_days overflowed minRetain negative and deleted a protected copy")
	}
}

// Before enrolment there is no live device id, so the telemetry identity
// falls back to the configured one, and carries the live store/credential
// read through enroll.Effective (ut-docs#3561).
func TestTelemetryIdentityFallsBackToConfiguredDevice(t *testing.T) {
	cfg := &config.Config{Marketplace: config.MarketplaceConfig{EndpointURL: "http://cloud.test/api", DeviceID: "till-x", StoreID: "store-x", MerchantToken: "tok-x"}}
	id := telemetryIdentity(cfg)
	if id.EndpointURL != "http://cloud.test/api" || id.DeviceID != "till-x" || id.StoreID != "store-x" || id.Token != "tok-x" {
		t.Fatalf("telemetryIdentity = %+v", id)
	}
}

// ageNewestDailyBackup renames and backdates the newest backup so the next
// runDailyBackup no longer sees a fresh (<24h) one and snapshots again.
func ageNewestDailyBackup(t *testing.T, dbPath string, age time.Duration) {
	t.Helper()
	list, err := appdb.ListBackups(dbPath)
	if err != nil || len(list) == 0 {
		t.Fatalf("list backups: len=%d err=%v", len(list), err)
	}
	backupDir := filepath.Join(filepath.Dir(dbPath), "backups")
	when := time.Now().Add(-age)
	name := "unitill-pos-" + when.UTC().Format("20060102-150405") + ".db"
	if err := os.Rename(filepath.Join(backupDir, list[0].Name), filepath.Join(backupDir, name)); err != nil {
		t.Fatalf("rename backup: %v", err)
	}
	if err := os.Chtimes(filepath.Join(backupDir, name), when, when); err != nil {
		t.Fatalf("backdate backup: %v", err)
	}
}

// fakeDisk pins runHousekeeping's free-space probe to free of total bytes
// (ut-docs#3121), and clears the disk.low Problem state around the test.
func fakeDisk(t *testing.T, free, total uint64) *diskspace.Usage {
	t.Helper()
	u := &diskspace.Usage{Free: free, Total: total}
	orig := diskFree
	diskFree = func(string) (diskspace.Usage, error) { return *u, nil }
	logging.ResolveProblems(ProblemKeyDiskLow)
	t.Cleanup(func() {
		diskFree = orig
		logging.ResolveProblems(ProblemKeyDiskLow)
	})
	return u
}

// housekeepingLayout points the data dir, issue reports and staged uploads
// at a fresh temp dir and writes n daily snapshots of size bytes, newest
// first; it returns the DB path and the snapshot paths.
func housekeepingLayout(t *testing.T, now time.Time, n, size int) (string, []string) {
	t.Helper()
	root := t.TempDir()
	origData, origPending := paths.DataDir(), issuereport.PendingDir
	paths.Init(root)
	issuereport.PendingDir = filepath.Join(root, "issue-reports", "pending")
	t.Cleanup(func() { paths.Init(origData); issuereport.PendingDir = origPending })
	isolateStagedUploads(t, root)
	dbPath := filepath.Join(root, "unitill-pos.db")
	dir, err := appdb.BackupDir(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var snaps []string
	for i := 0; i < n; i++ {
		at := now.Add(-time.Duration(i) * 12 * time.Hour) // all inside the 7-day window
		p := filepath.Join(dir, "unitill-pos-"+at.Format("20060102-150405")+".db")
		// Sparse: the snapshots' size is what counts, not their bytes.
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(p, int64(size)); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
		snaps = append(snaps, p)
	}
	return dbPath, snaps
}

func countExisting(paths []string) int {
	n := 0
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			n++
		}
	}
	return n
}

// openDiskLowProblems returns the still-open disk.low Problems.
func openDiskLowProblems() []logging.Problem {
	var out []logging.Problem
	for _, p := range logging.OpenProblems(time.Now(), time.Hour) {
		if p.Key == ProblemKeyDiskLow {
			out = append(out, p)
		}
	}
	return out
}

// ut-docs#3121 AC 2: below the floor, housekeeping runs at the next hourly
// check even inside its daily interval, and prunes to the minimums (newest
// 3 backups); above the floor, inside the interval, nothing is removed.
func TestRunHousekeeping_LowDiskRunsAtOnceWithTheMinimums(t *testing.T) {
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	disk := fakeDisk(t, 1<<40, 1<<40)
	dbPath, snaps := housekeepingLayout(t, now, 10, 10)
	var s housekeeping.Schedule
	runHousekeeping(&s, nil, dbPath, now)
	if got := countExisting(snaps); got != 10 {
		t.Fatalf("roomy disk: %d snapshots left, want all 10", got)
	}
	runHousekeeping(&s, nil, dbPath, now.Add(time.Hour))
	if got := countExisting(snaps); got != 10 {
		t.Fatalf("roomy disk inside the interval: %d snapshots left, want 10", got)
	}
	disk.Free = 100 << 20 // 100 MB free of 1 TB: far below the floor
	runHousekeeping(&s, nil, dbPath, now.Add(2*time.Hour))
	if got := countExisting(snaps); got != housekeeping.MinBackupKeep {
		t.Fatalf("low disk: %d snapshots left, want %d", got, housekeeping.MinBackupKeep)
	}
	for i := 0; i < housekeeping.MinBackupKeep; i++ {
		if _, err := os.Stat(snaps[i]); err != nil {
			t.Errorf("low disk removed snapshot %d, one of the newest", i)
		}
	}
}

// ut-docs#3121 AC 4: every hourly check caps the snapshots at
// BackupSharePercent of the free space they could release, even when the
// daily sweep isn't due.
func TestRunHousekeeping_CapsBackupsEveryHour(t *testing.T) {
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	fakeDisk(t, 1<<40, 1<<40)
	dbPath, snaps := housekeepingLayout(t, now, 10, 100<<20) // 10 × 100 MB
	var s housekeeping.Schedule
	s.Ran(now) // the daily sweep is not due
	// 1000 MB of snapshots, 1024 MB free (above the 500 MB floor): the
	// budget is 25% of 2024 MB = 506 MB, so the newest 5 stay.
	fakeDisk(t, 1<<30, 1<<30)
	runHousekeeping(&s, nil, dbPath, now.Add(time.Hour))
	if got := countExisting(snaps); got != 5 {
		t.Fatalf("%d snapshots left, want 5", got)
	}
}

// ut-docs#3121: a disk still below the floor after the clean-up raises one
// disk.low Problem (not one per hour), resolved once space is back.
func TestRunHousekeeping_DiskLowProblemRaisedOnceThenResolved(t *testing.T) {
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	disk := fakeDisk(t, 100<<20, 1<<40)
	dbPath, _ := housekeepingLayout(t, now, 0, 0)
	var s housekeeping.Schedule
	runHousekeeping(&s, nil, dbPath, now)
	runHousekeeping(&s, nil, dbPath, now.Add(time.Hour))
	if got := openDiskLowProblems(); len(got) != 1 {
		t.Fatalf("want 1 open %q problem while the disk stays low, got %v", ProblemKeyDiskLow, got)
	}
	// A full disk produces many other warnings; once they push the entry
	// out of the Problems ring, the next check raises it again (review).
	for i := 0; i < 60; i++ {
		logging.L().WarnProblemf("test.disk_low_filler", "filler %d", i)
	}
	logging.ResolveProblems("test.disk_low_filler")
	if got := openDiskLowProblems(); len(got) != 0 {
		t.Fatalf("filler should have evicted the entry, still open: %v", got)
	}
	runHousekeeping(&s, nil, dbPath, now.Add(90*time.Minute))
	if got := openDiskLowProblems(); len(got) != 1 {
		t.Fatalf("after eviction: want the %q problem raised again, got %v", ProblemKeyDiskLow, got)
	}
	disk.Free = 1 << 40
	runHousekeeping(&s, nil, dbPath, now.Add(2*time.Hour))
	if got := openDiskLowProblems(); len(got) != 0 {
		t.Fatalf("disk back above the floor: want no open %q problem, got %v", ProblemKeyDiskLow, got)
	}
}

// A platform with no free-space probe never prunes to the minimums or caps
// on a guess.
func TestRunHousekeeping_UnknownFreeSpaceChangesNothing(t *testing.T) {
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	fakeDisk(t, 0, 0)
	diskFree = func(string) (diskspace.Usage, error) { return diskspace.Usage{}, diskspace.ErrUnsupported }
	dbPath, snaps := housekeepingLayout(t, now, 10, 10)
	var s housekeeping.Schedule
	s.Ran(now)
	runHousekeeping(&s, nil, dbPath, now.Add(time.Hour))
	if got := countExisting(snaps); got != 10 {
		t.Fatalf("unknown free space: %d snapshots left, want 10", got)
	}
	if got := openDiskLowProblems(); len(got) != 0 {
		t.Fatalf("unknown free space raised %v", got)
	}
}

// ut-docs#5070: a backup file a manager uploaded (another till's data) is
// not a snapshot of THIS till: it must not stop today's daily backup.
func TestRunDailyBackup_UploadedFileIsNotAFreshBackup(t *testing.T) {
	dbPath := testsupport.MigratedDBFile(t, "till.db")
	assetsRoot := filepath.Join(t.TempDir(), "assets")
	d, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	backupDir, err := appdb.BackupDir(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	uploaded := "unitill-pos-" + time.Now().UTC().Format("20060102-150405") + "-file.db"
	if err := os.WriteFile(filepath.Join(backupDir, uploaded), []byte("uploaded"), 0o644); err != nil {
		t.Fatal(err)
	}
	runDailyBackup(d.DB, dbPath, assetsRoot)
	list, err := appdb.ListBackups(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("%d backups, want the uploaded file plus today's snapshot: %v", len(list), list)
	}
}

// ut-docs#3092 (reopened): a new daily backup prunes every backup older than
// the retention days (default 7, setting backup.retention_days), never the
// new one.
func TestRunDailyBackup_PrunesBackupsOlderThanRetentionDays(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "till.db")
	assetsRoot := filepath.Join(t.TempDir(), "assets")
	d, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	backupDir, err := appdb.BackupDir(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now() // one clock reading: names must not drift between seeds
	seed := func() {
		for i := 2; i <= 15; i++ { // 14 daily backups, 2..15 days old
			at := base.Add(-time.Duration(i) * 24 * time.Hour)
			p := filepath.Join(backupDir, "unitill-pos-"+at.UTC().Format("20060102-150405")+".db")
			if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p, at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	seed()
	runDailyBackup(d.DB, dbPath, assetsRoot)
	list, _ := appdb.ListBackups(dbPath)
	// the new snapshot + backups 2..6 days old (<= 7 days)
	if len(list) != 6 {
		t.Fatalf("default 7 days: %d backups left, want 6", len(list))
	}
	if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES ('backup.retention_days', '30')`); err != nil {
		t.Fatal(err)
	}
	seed()
	// A fresh backup exists now, so force the snapshot path by removing it.
	for _, b := range list {
		if time.Since(b.ModTime) < time.Hour {
			_ = os.Remove(filepath.Join(backupDir, b.Name))
		}
	}
	runDailyBackup(d.DB, dbPath, assetsRoot)
	list, _ = appdb.ListBackups(dbPath)
	if len(list) != 15 {
		t.Fatalf("30 days: %d backups left, want 15 (new + 14 seeded)", len(list))
	}
}

// housekeeping cannot import data (it never touches the database), so the
// default is written twice; this keeps the two equal.
func TestBackupRetentionDefaultsAgree(t *testing.T) {
	if housekeeping.DefaultBackupRetentionDays != data.DefaultBackupRetentionDays {
		t.Fatalf("housekeeping default %d != data default %d", housekeeping.DefaultBackupRetentionDays, data.DefaultBackupRetentionDays)
	}
}

// A retention setting that cannot be used must not make the daily backup prune
// by a guessed window (review of ut-docs#3092: fail toward retaining).
func TestRunDailyBackup_UnusableRetentionSettingPrunesNothing(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "till.db")
	d, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES ('backup.retention_days', 'abc')`); err != nil {
		t.Fatal(err)
	}
	backupDir, _ := appdb.BackupDir(dbPath)
	old := filepath.Join(backupDir, "unitill-pos-20200101-000000.db")
	if err := os.WriteFile(old, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-400 * 24 * time.Hour)
	_ = os.Chtimes(old, at, at)
	runDailyBackup(d.DB, dbPath, filepath.Join(t.TempDir(), "assets"))
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("an old backup was pruned although the setting was unusable: %v", err)
	}
}

// putFutureMtimeBackup writes a backup file named delta from now whose mtime
// is mtimeDelta from now (positive = future) and returns its path.
func putFutureMtimeBackup(t *testing.T, dbPath string, now time.Time, nameDelta, mtimeDelta time.Duration) (string, string) {
	t.Helper()
	dir := filepath.Join(filepath.Dir(dbPath), "backups")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "unitill-pos-" + now.UTC().Add(nameDelta).Format("20060102-150405") + ".db"
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := now.Add(mtimeDelta)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	return name, dir
}

func openDailyTestDB(t *testing.T) (*appdb.DB, string, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "till.db")
	assetsRoot := filepath.Join(t.TempDir(), "assets")
	d, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d, dbPath, assetsRoot
}

// ut-docs#5523: a future-mtime file with a past name is 3 days old, so the
// daily backup must still write a snapshot.
func TestRunDailyBackupFutureMtimePastNameWritesSnapshot(t *testing.T) {
	d, dbPath, assetsRoot := openDailyTestDB(t)
	now := time.Now()
	putFutureMtimeBackup(t, dbPath, now, -72*time.Hour, time.Hour)
	runDailyBackupAt(d.DB, dbPath, assetsRoot, now)
	list, err := appdb.ListBackups(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("%d backups, want 2 (a new snapshot beside the future-mtime one)", len(list))
	}
}

func TestRunDailyBackupOnlyUnknownAgeStillSnapshots(t *testing.T) {
	d, dbPath, assetsRoot := openDailyTestDB(t)
	now := time.Now()
	putFutureMtimeBackup(t, dbPath, now, 2*time.Hour, time.Hour)
	runDailyBackupAt(d.DB, dbPath, assetsRoot, now)
	list, err := appdb.ListBackups(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("%d backups, want 2", len(list))
	}
}

func TestRunDailyBackupFreshCheckSkipsFutureFile(t *testing.T) {
	d, dbPath, assetsRoot := openDailyTestDB(t)
	now := time.Now()
	putFutureMtimeBackup(t, dbPath, now, -2*time.Hour, -2*time.Hour)
	putFutureMtimeBackup(t, dbPath, now, 2*time.Hour, time.Hour)
	runDailyBackupAt(d.DB, dbPath, assetsRoot, now)
	list, err := appdb.ListBackups(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("%d backups, want 2 (fresh real backup -> no new snapshot)", len(list))
	}
}

// Review M2 (ut-docs#3697): the hourly housekeeping check sweeps the
// plugin-records outbox and refreshes its Problem on every till, whatever
// its role, and on every hour (not only when the daily sweep is due).
func TestRunHousekeeping_SweepsPluginRecordsEveryHour_3697(t *testing.T) {
	now := time.Now().UTC()
	fakeDisk(t, 1<<40, 1<<40)
	dbPath, _ := housekeepingLayout(t, now, 0, 0)
	d, err := appdb.Open(testsupport.MigratedDBFile(t, "hk_records.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	var s housekeeping.Schedule
	runHousekeeping(&s, d.DB, dbPath, now) // the daily sweep has now run
	if _, err := data.NewPluginRecordsRepo(d.DB).Enqueue(context.Background(), "p.hk", "entries", "old", []byte(`{}`), now.Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	key := plugins.RecordsProblemKey("p.hk")
	logging.ResolveProblems(key)
	t.Cleanup(func() { logging.ResolveProblems(key) })
	runHousekeeping(&s, d.DB, dbPath, now.Add(time.Hour))
	var st string
	if err := d.DB.QueryRow(`SELECT status FROM plugin_record_outbox WHERE record_id = 'old'`).Scan(&st); err != nil {
		t.Fatal(err)
	}
	if st != "rejected" {
		t.Fatalf("expired row on a till with no main = %s, want rejected", st)
	}
	if !logging.HasOpenProblem(key) {
		t.Fatal("housekeeping must raise the rejected-records Problem")
	}
}

// A plugin database that did not fit: the cause names the free bytes, which
// may not leave an iPhone (Apple reason E174.1). It still shows on the till.
func TestRunDailyBackup_NoRoomCauseStaysOnAnIPhone(t *testing.T) {
	logging.ResetRecent()
	t.Cleanup(logging.ResetRecent)
	oldSeam := snapshotWithAssets
	t.Cleanup(func() { snapshotWithAssets = oldSeam })
	dbPath := testsupport.MigratedDBFile(t, "till.db")
	d, err := appdb.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	noRoom := fmt.Errorf("plugin.db: %w", fmt.Errorf("%w (need about 10 bytes, 7 free)", appdb.ErrBackupNoSpace))
	for name, path := range map[string]string{ProblemKeyDailyBackupNoPhotos: "x.db", ProblemKeyDailyBackupFailed: ""} {
		logging.ResetRecent()
		snapshotWithAssets = func(*sql.DB, string, string) (string, error) { return path, noRoom }
		runDailyBackup(d.DB, dbPath, t.TempDir())
		open := openDailyProblems(name)
		if len(open) != 1 {
			t.Fatalf("%s: %d open problems on the till, want 1", name, len(open))
		}
		if !open[0].OnDevice {
			t.Errorf("%s: may leave an iPhone: %+v", name, open[0])
		}
	}
}
