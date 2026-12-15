package cloudsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#574 (ADR-0040 card 4, ADR-0147 §2/§3): a till uploads its
// un-acked report_archive rows to POST /v1/stores/report-archives —
// since ut-docs#4438 every till, an additional till under its own till_id.

// archiveCloud answers each POST with the next status from statuses (the
// last one repeats; empty = 200) and records the decoded body.
type archiveCloud struct {
	mu       sync.Mutex
	statuses []int
	// respond, when set, decides status and error code per POST (ut-docs#8072);
	// nil means the statuses queue.
	respond func(body map[string]any) (int, string)
	posts   []map[string]any
	raws    [][]byte
}

func (c *archiveCloud) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		c.mu.Lock()
		c.posts = append(c.posts, body)
		c.raws = append(c.raws, raw)
		status := http.StatusOK
		if len(c.statuses) > 0 {
			status = c.statuses[0]
			if len(c.statuses) > 1 {
				c.statuses = c.statuses[1:]
			}
		}
		respond := c.respond
		c.mu.Unlock()
		code := ""
		if respond != nil {
			status, code = respond(body)
		}
		if r.URL.Path != reportArchivePath {
			status = http.StatusNotFound
		}
		w.WriteHeader(status)
		if code != "" {
			_, _ = w.Write([]byte(`{"data":null,"error":{"code":"` + code + `","message":"x"}}`))
			return
		}
		if status == http.StatusPaymentRequired {
			_, _ = w.Write([]byte(`{"data":null,"error":{"code":"subscription_inactive","message":"x"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"ok":true},"error":null}`))
	})
}

func (c *archiveCloud) setStatuses(s ...int) { c.mu.Lock(); c.statuses = s; c.mu.Unlock() }
func (c *archiveCloud) count() int           { c.mu.Lock(); defer c.mu.Unlock(); return len(c.posts) }
func (c *archiveCloud) post(i int) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.posts[i]
}

func noArchiveThrottle(t *testing.T) {
	t.Helper()
	prev := reportArchiveIntervalNS.Load()
	reportArchiveIntervalNS.Store(0)
	reportArchiveLastNS.Store(0)
	t.Cleanup(func() {
		reportArchiveIntervalNS.Store(prev)
		reportArchiveLastNS.Store(0)
	})
}

type archiveFixture struct {
	db     *sql.DB
	repo   *data.POSRepo
	ids    []string
	closes []time.Time
}

// seedArchiveFixture archives n eod closes on consecutive days (oldest
// first) and sets the retention mode.
func seedArchiveFixture(t *testing.T, name, mode string, n int) archiveFixture {
	t.Helper()
	d := openMigratedDB(t, name)
	ctx := context.Background()
	repo := data.NewPOSRepo(d.DB)
	f := archiveFixture{db: d.DB, repo: repo}
	base := time.Date(2026, 9, 1, 21, 15, 0, 0, time.FixedZone("CEST", 2*3600))
	for i := range n {
		at := base.AddDate(0, 0, i)
		period := at.Format(time.RFC3339)
		if _, err := repo.ArchiveReport(ctx, "eod", period, []byte(fmt.Sprintf(`{"z":%d}`, i+1)), "", "", at); err != nil {
			t.Fatal(err)
		}
		row, ok, err := repo.GetArchivedReport(ctx, "eod", period)
		if err != nil || !ok {
			t.Fatalf("read back %s: %v", period, err)
		}
		f.ids = append(f.ids, row.ID)
		f.closes = append(f.closes, at)
	}
	if mode != "" {
		if err := data.NewSettingsRepo(d.DB).Set(ctx, data.ReportRetentionModeKey, mode); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func unacked(t *testing.T, f archiveFixture) int {
	t.Helper()
	n, err := f.repo.CountUnackedReportArchives(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func refusedAt(t *testing.T, db *sql.DB) string {
	t.Helper()
	v, _, err := data.NewSettingsRepo(db).Get(context.Background(), data.ReportArchiveCloudRefusedAtKey)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestReportArchiveWirePeriod(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"2026-09-30T23:15:00+02:00", "2026-09-30T23-15-00p02-00", true},
		{"2026-09-30T23:15:00Z", "2026-09-30T23-15-00Z", true},
		{"2026-09-30T23:15:00.5-05:00", "2026-09-30T23-15-00_5-05-00", true},
		{"2026-09-30", "2026-09-30", true}, // pre-ADR-0066 period unchanged
		{"2026-08", "2026-08", true},
		{"", "", false},
		{"2026 09 30", "", false},            // space is not in the identifier alphabet
		{"2026/09/30", "", false},            // nor is a slash
		{strings.Repeat("9", 65), "", false}, // > 64 chars
		{strings.Repeat("9", 64), strings.Repeat("9", 64), true},
	}
	for _, c := range cases {
		got, ok := reportArchiveWirePeriod(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("reportArchiveWirePeriod(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
	// One-to-one on RFC3339: two closes on one day never collide.
	a, _ := reportArchiveWirePeriod("2026-09-30T08:00:00+02:00")
	b, _ := reportArchiveWirePeriod("2026-09-30T20:00:00+02:00")
	if a == b {
		t.Fatalf("two closes on one day collided: %q", a)
	}
}

func TestPushReportArchives_TillModeNeverPostsAndClearsRefusal(t *testing.T) {
	for _, mode := range []string{"", "till", "bogus"} {
		t.Run("mode="+mode, func(t *testing.T) {
			noArchiveThrottle(t)
			cloud := &archiveCloud{}
			srv := httptest.NewServer(cloud.handler())
			defer srv.Close()
			f := seedArchiveFixture(t, "ra-till.db", mode, 2)
			if err := data.NewSettingsRepo(f.db).Set(context.Background(), data.ReportArchiveCloudRefusedAtKey, "2026-10-01T00:00:00Z"); err != nil {
				t.Fatal(err)
			}
			pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
			if cloud.count() != 0 {
				t.Fatalf("mode %q posted %d report archives", mode, cloud.count())
			}
			if v := refusedAt(t, f.db); v != "" {
				t.Fatalf("mode %q left the refusal state %q", mode, v)
			}
		})
	}
}

func TestPushReportArchives_AcksOn200OldestFirst(t *testing.T) {
	for _, mode := range []string{"cloud", "both"} {
		t.Run(mode, func(t *testing.T) {
			noArchiveThrottle(t)
			cloud := &archiveCloud{}
			srv := httptest.NewServer(cloud.handler())
			defer srv.Close()
			f := seedArchiveFixture(t, "ra-ok.db", mode, 2)

			pushReportArchives(context.Background(), testCfg(srv.URL), f.db)

			if cloud.count() != 2 {
				t.Fatalf("posts = %d, want 2", cloud.count())
			}
			first := cloud.post(0)
			if first["store_id"] != "store-1" || first["kind"] != "eod" {
				t.Fatalf("body = %v", first)
			}
			if first["period"] != "2026-09-01T21-15-00p02-00" {
				t.Fatalf("period = %v, want the wire form of the oldest close", first["period"])
			}
			content, ok := first["content"].(map[string]any)
			if !ok || content["z"] != float64(1) {
				t.Fatalf("content = %#v, want the raw JSON object of content_json", first["content"])
			}
			if unacked(t, f) != 0 {
				t.Fatalf("un-acked after 200 = %d, want 0", unacked(t, f))
			}
			// The till's own row keeps its original period.
			if has, _ := f.repo.HasArchivedReport(context.Background(), "eod", f.closes[0].Format(time.RFC3339)); !has {
				t.Fatal("local period was rewritten")
			}
			// Nothing left: the next round sends nothing.
			pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
			if cloud.count() != 2 {
				t.Fatalf("acked rows re-sent: %d posts", cloud.count())
			}
		})
	}
}

func TestPushReportArchives_402RecordsRefusalUntilNext200(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{statuses: []int{http.StatusPaymentRequired}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-402.db", "cloud", 3)
	ctx := context.Background()

	pushReportArchives(ctx, testCfg(srv.URL), f.db)
	if cloud.count() != 1 {
		t.Fatalf("402 must stop the round: %d posts", cloud.count())
	}
	if unacked(t, f) != 3 {
		t.Fatalf("402 acked something: %d un-acked", unacked(t, f))
	}
	v := refusedAt(t, f.db)
	if _, err := time.Parse(time.RFC3339, v); err != nil {
		t.Fatalf("refusal state = %q, want an RFC3339 time: %v", v, err)
	}

	cloud.setStatuses(http.StatusOK)
	pushReportArchives(ctx, testCfg(srv.URL), f.db)
	if unacked(t, f) != 0 {
		t.Fatalf("after 200: %d un-acked", unacked(t, f))
	}
	if v := refusedAt(t, f.db); v != "" {
		t.Fatalf("a 200 left the refusal state %q", v)
	}
}

func TestPushReportArchives_RejectedRowSkippedNextAcked(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{statuses: []int{http.StatusBadRequest, http.StatusOK}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-400.db", "both", 2)

	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != 2 {
		t.Fatalf("a 400 must skip that row and try the next: %d posts", cloud.count())
	}
	rows, err := f.repo.ListUnackedReportArchives(context.Background(), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != f.ids[0] {
		t.Fatalf("un-acked = %+v, want only the rejected oldest row", rows)
	}
}

func TestPushReportArchives_ServerErrorStopsRound(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{statuses: []int{http.StatusInternalServerError}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-500.db", "cloud", 3)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != 1 {
		t.Fatalf("500 must stop the round: %d posts", cloud.count())
	}
	if unacked(t, f) != 3 || refusedAt(t, f.db) != "" {
		t.Fatalf("500: un-acked=%d refusal=%q, want 3 and none", unacked(t, f), refusedAt(t, f.db))
	}
}

// A period that still fails the identifier check after mapping is never
// sent: logged, left local and un-acked, and it does not hold later rows up.
func TestPushReportArchives_InvalidWirePeriodSkipped(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-bad.db", "cloud", 1)
	if _, err := f.db.Exec(`UPDATE report_archive SET period = '2026 09 01' WHERE id = ?`, f.ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.ArchiveReport(context.Background(), "monthly", "2026-09", []byte(`{}`), "", "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != 1 || cloud.post(0)["kind"] != "monthly" {
		t.Fatalf("posts = %d, want only the valid monthly row", cloud.count())
	}
	rows, _ := f.repo.ListUnackedReportArchives(context.Background(), "", 10)
	if len(rows) != 1 || rows[0].ID != f.ids[0] {
		t.Fatalf("un-acked = %+v, want the invalid-period row kept", rows)
	}
}

func TestPushReportArchives_BatchBounded(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-batch.db", "cloud", reportArchiveBatch+1)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != reportArchiveBatch {
		t.Fatalf("one round sent %d, want the batch bound %d", cloud.count(), reportArchiveBatch)
	}
	if unacked(t, f) != 1 {
		t.Fatalf("un-acked = %d, want 1 left for the next round", unacked(t, f))
	}
}

func TestPushReportArchives_Throttled(t *testing.T) {
	noArchiveThrottle(t)
	reportArchiveIntervalNS.Store(int64(10 * time.Minute))
	cloud := &archiveCloud{statuses: []int{http.StatusInternalServerError, http.StatusOK}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-throttle.db", "cloud", 2)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != 1 {
		t.Fatalf("a round inside the throttle window posted: %d posts", cloud.count())
	}
}

// ut-docs#4438 (ADR-0147 amendment 2): every till uploads its own Z chain.
// The main till sends no till_id (its cloud rows, blob keys and wire
// contract are unchanged); an additional till sends its own
// discovery.ReportedTillID, so two tills closing in the same second land on
// distinct cloud rows.
func TestTickReportArchives_EveryTillUploadsItsOwnChain(t *testing.T) {
	t.Run("main till uploads without till_id", func(t *testing.T) {
		noArchiveThrottle(t)
		noAggThrottle(t)
		cloud := &fakeCloud{}
		srv := httptest.NewServer(cloud.handler())
		defer srv.Close()
		f := seedArchiveFixture(t, "ra-tick-main.db", "cloud", 2)
		if err := Tick(context.Background(), testCfg(srv.URL), f.db, Hooks{}); err != nil {
			t.Fatalf("tick: %v", err)
		}
		if len(cloud.reportArchives) != 2 {
			t.Fatalf("report archives = %d, want 2", len(cloud.reportArchives))
		}
		for _, body := range cloud.reportArchives {
			if v, has := body["till_id"]; has {
				t.Fatalf("main till sent till_id %v; its wire contract must stay unchanged", v)
			}
		}
	})
	t.Run("replica uploads with its own till_id and is acked", func(t *testing.T) {
		noArchiveThrottle(t)
		noAggThrottle(t)
		cloud := &fakeCloud{}
		srv := httptest.NewServer(cloud.handler())
		defer srv.Close()
		f := seedArchiveFixture(t, "ra-tick-replica.db", "cloud", 2)
		setReplica(t, f.db, "till-r1")
		if err := Tick(context.Background(), testCfg(srv.URL), f.db, Hooks{}); err != nil {
			t.Fatalf("tick: %v", err)
		}
		if len(cloud.reportArchives) != 2 {
			t.Fatalf("replica uploaded %d report archives, want 2", len(cloud.reportArchives))
		}
		for _, body := range cloud.reportArchives {
			if body["till_id"] != "till-r1" || body["store_id"] != "store-1" {
				t.Fatalf("replica body = %v, want till_id=till-r1 store_id=store-1", body)
			}
		}
		if unacked(t, f) != 0 {
			t.Fatalf("replica rows not acked: %d un-acked", unacked(t, f))
		}
	})
	t.Run("replica in till mode never uploads", func(t *testing.T) {
		noArchiveThrottle(t)
		noAggThrottle(t)
		cloud := &fakeCloud{}
		srv := httptest.NewServer(cloud.handler())
		defer srv.Close()
		f := seedArchiveFixture(t, "ra-tick-replica-till.db", "till", 2)
		setReplica(t, f.db, "till-r1")
		if err := Tick(context.Background(), testCfg(srv.URL), f.db, Hooks{}); err != nil {
			t.Fatalf("tick: %v", err)
		}
		if len(cloud.reportArchives) != 0 {
			t.Fatalf("replica in till mode uploaded %d report archives", len(cloud.reportArchives))
		}
	})
}

// setReplica makes db an additional till joined to a main till, known to it
// as tillID (sync.till_id, what discovery.ReportedTillID reports).
func setReplica(t *testing.T, db *sql.DB, tillID string) {
	t.Helper()
	s := data.NewSettingsRepo(db)
	if err := s.Set(context.Background(), "sync.primary_url", "http://10.0.0.2:8080"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(context.Background(), "sync.till_id", tillID); err != nil {
		t.Fatal(err)
	}
}

// A replica whose till id can't be a cloud key never uploads without one:
// an empty till_id would file its Z chain as the main till's. Its rows stay
// local and un-acked (so they are never prune-eligible on the ack).
func TestPushReportArchives_ReplicaWithInvalidTillIDSendsNothing(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-replica-badid.db", "cloud", 2)
	setReplica(t, f.db, "till:r1/../x")
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != 0 {
		t.Fatalf("posts = %d, want 0 for an invalid till id", cloud.count())
	}
	if unacked(t, f) != 2 {
		t.Fatalf("un-acked = %d, want 2", unacked(t, f))
	}
}

// Review finding 2: a replica whose roster id has not arrived yet (join in
// progress) waits for it instead of falling back to its LAN id — that would
// split its Z chain across two cloud till_ids.
func TestPushReportArchives_ReplicaWithoutRosterIDWaits(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-replica-noid.db", "cloud", 2)
	if err := data.NewSettingsRepo(f.db).Set(context.Background(), "sync.primary_url", "http://10.0.0.2:8080"); err != nil {
		t.Fatal(err)
	}
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != 0 || unacked(t, f) != 2 {
		t.Fatalf("posts = %d, un-acked = %d; want 0 and 2 until sync.till_id is set", cloud.count(), unacked(t, f))
	}
}

// A replica's 402 is its own refusal state (the per-till key), cleared by
// its own next accepted upload — the same outcomes as the main till.
func TestPushReportArchives_ReplicaRecordsItsOwnRefusal(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{}
	cloud.setStatuses(http.StatusPaymentRequired)
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-replica-402.db", "cloud", 2)
	setReplica(t, f.db, "till-r1")
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if refusedAt(t, f.db) == "" {
		t.Fatal("replica 402 not recorded")
	}
	if cloud.count() != 1 || cloud.post(0)["till_id"] != "till-r1" {
		t.Fatalf("posts = %d, want 1 carrying till_id", cloud.count())
	}
	cloud.setStatuses(http.StatusOK)
	reportArchiveLastNS.Store(0)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if refusedAt(t, f.db) != "" {
		t.Fatal("replica refusal not cleared by its next 200")
	}
	if unacked(t, f) != 0 {
		t.Fatalf("un-acked = %d, want 0", unacked(t, f))
	}
}

// Review finding 2: a row whose content_json is not valid JSON (or empty)
// can't be sent as the raw content value — it is skipped and stays local
// and un-acked, and the next row still uploads.
func TestPushReportArchives_InvalidContentSkipped(t *testing.T) {
	for _, bad := range []string{`{not json`, ``} {
		t.Run(fmt.Sprintf("%q", bad), func(t *testing.T) {
			noArchiveThrottle(t)
			cloud := &archiveCloud{}
			srv := httptest.NewServer(cloud.handler())
			defer srv.Close()
			f := seedArchiveFixture(t, "ra-badjson.db", "cloud", 2)
			if _, err := f.db.Exec(`UPDATE report_archive SET content_json = ? WHERE id = ?`, bad, f.ids[0]); err != nil {
				t.Fatal(err)
			}
			pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
			if cloud.count() != 1 {
				t.Fatalf("posts = %d, want 1 (only the valid row)", cloud.count())
			}
			rows, _ := f.repo.ListUnackedReportArchives(context.Background(), "", 10)
			if len(rows) != 1 || rows[0].ID != f.ids[0] {
				t.Fatalf("un-acked = %+v, want only the invalid-content row kept", rows)
			}
		})
	}
}

// ---- ut-docs#8072: 409 content_conflict parks, 403 not_main_till is a state ----

func parkedCount(t *testing.T, f archiveFixture) int {
	t.Helper()
	n, err := f.repo.CountParkedReportArchives(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func notMainAt(t *testing.T, db *sql.DB) string {
	t.Helper()
	v, _, err := data.NewSettingsRepo(db).Get(context.Background(), data.ReportArchiveNotMainAtKey)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// periodOf is the wire period of seeded close i.
func periodOf(t *testing.T, f archiveFixture, i int) string {
	t.Helper()
	w, ok := reportArchiveWirePeriod(f.closes[i].Format(time.RFC3339))
	if !ok {
		t.Fatal("wire period")
	}
	return w
}

func TestPushReportArchives_409ConflictParksRowNextAcked(t *testing.T) {
	noArchiveThrottle(t)
	first := true
	cloud := &archiveCloud{respond: func(map[string]any) (int, string) {
		if first {
			first = false
			return http.StatusConflict, "content_conflict"
		}
		return http.StatusOK, ""
	}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-409.db", "cloud", 2)

	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != 2 {
		t.Fatalf("posts = %d, want 2 (409 parks, next row still sent)", cloud.count())
	}
	if parkedCount(t, f) != 1 || unacked(t, f) != 1 {
		t.Fatalf("parked=%d unacked=%d, want 1/1", parkedCount(t, f), unacked(t, f))
	}
	var present int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM report_archive WHERE id = ?`, f.ids[0]).Scan(&present); err != nil || present != 1 {
		t.Fatalf("the parked row must stay local: %d err=%v", present, err)
	}
	reportArchiveLastNS.Store(0)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != 2 {
		t.Fatalf("round 2 re-sent a parked row: %d posts", cloud.count())
	}
}

func TestPushReportArchives_ParkedRowsFreeTheBatch(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-409batch.db", "cloud", 60)
	conflict := map[string]bool{}
	for i := range reportArchiveBatch {
		conflict[periodOf(t, f, i)] = true
	}
	cloud.respond = func(body map[string]any) (int, string) {
		if conflict[fmt.Sprint(body["period"])] {
			return http.StatusConflict, "content_conflict"
		}
		return http.StatusOK, ""
	}
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	reportArchiveLastNS.Store(0)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if parkedCount(t, f) != 50 || unacked(t, f) != 50 {
		t.Fatalf("parked=%d unacked=%d, want 50/50: rows 51-60 must be acked within two rounds", parkedCount(t, f), unacked(t, f))
	}
}

func TestPushReportArchives_409OtherCodeSkippedNotParked(t *testing.T) {
	for _, code := range []string{"other", ""} {
		t.Run("code="+code, func(t *testing.T) {
			noArchiveThrottle(t)
			cloud := &archiveCloud{respond: func(map[string]any) (int, string) { return http.StatusConflict, code }}
			srv := httptest.NewServer(cloud.handler())
			defer srv.Close()
			f := seedArchiveFixture(t, "ra-409other.db", "cloud", 1)
			pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
			reportArchiveLastNS.Store(0)
			pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
			if cloud.count() != 2 || parkedCount(t, f) != 0 {
				t.Fatalf("posts=%d parked=%d, want 2 posts (re-sent) and none parked", cloud.count(), parkedCount(t, f))
			}
		})
	}
}

func TestPushReportArchives_403NotMainRecordsStateAndStops(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{respond: func(map[string]any) (int, string) { return http.StatusForbidden, "not_main_till" }}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-403.db", "cloud", 3)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != 1 {
		t.Fatalf("posts = %d, want 1 (403 stops the round)", cloud.count())
	}
	if notMainAt(t, f.db) == "" {
		t.Fatal("not-main state not recorded")
	}
	if parkedCount(t, f) != 0 || unacked(t, f) != 3 {
		t.Fatalf("parked=%d unacked=%d, want 0/3", parkedCount(t, f), unacked(t, f))
	}
}

func TestPushReportArchives_NotMainClearsOn200AndOnSlotChange(t *testing.T) {
	t.Run("200 clears", func(t *testing.T) {
		noArchiveThrottle(t)
		cloud := &archiveCloud{respond: func(map[string]any) (int, string) { return http.StatusForbidden, "not_main_till" }}
		srv := httptest.NewServer(cloud.handler())
		defer srv.Close()
		f := seedArchiveFixture(t, "ra-403a.db", "cloud", 1)
		pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
		if notMainAt(t, f.db) == "" {
			t.Fatal("state not recorded")
		}
		cloud.mu.Lock()
		cloud.respond = nil
		cloud.mu.Unlock()
		reportArchiveLastNS.Store(0)
		pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
		if notMainAt(t, f.db) != "" || unacked(t, f) != 0 {
			t.Fatalf("state=%q unacked=%d, want cleared and acked", notMainAt(t, f.db), unacked(t, f))
		}
	})
	t.Run("409 content_conflict clears", func(t *testing.T) {
		// A 409 on the main-till slot means the cloud now accepts this
		// device as main (review finding 1, ut-docs#8072): the not-main
		// chip must go even when every pending row parks.
		noArchiveThrottle(t)
		cloud := &archiveCloud{respond: func(map[string]any) (int, string) { return http.StatusForbidden, "not_main_till" }}
		srv := httptest.NewServer(cloud.handler())
		defer srv.Close()
		f := seedArchiveFixture(t, "ra-403c.db", "cloud", 1)
		pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
		if notMainAt(t, f.db) == "" {
			t.Fatal("state not recorded")
		}
		cloud.mu.Lock()
		cloud.respond = func(map[string]any) (int, string) { return http.StatusConflict, "content_conflict" }
		cloud.mu.Unlock()
		reportArchiveLastNS.Store(0)
		pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
		if notMainAt(t, f.db) != "" || parkedCount(t, f) != 1 {
			t.Fatalf("state=%q parked=%d, want cleared and 1 parked", notMainAt(t, f.db), parkedCount(t, f))
		}
	})
	t.Run("slot change clears before the send", func(t *testing.T) {
		noArchiveThrottle(t)
		cloud := &archiveCloud{respond: func(map[string]any) (int, string) { return http.StatusForbidden, "not_main_till" }}
		srv := httptest.NewServer(cloud.handler())
		defer srv.Close()
		f := seedArchiveFixture(t, "ra-403b.db", "cloud", 1)
		pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
		if notMainAt(t, f.db) == "" {
			t.Fatal("state not recorded")
		}
		setReplica(t, f.db, "till-r1")
		cloud.mu.Lock()
		// A 503, not a 200: only the slot change may clear the state here
		// (tester fix, ut-docs#8072 — with a 200 the 2xx clear hid this branch).
		cloud.respond = func(map[string]any) (int, string) { return http.StatusServiceUnavailable, "" }
		cloud.mu.Unlock()
		reportArchiveLastNS.Store(0)
		pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
		if notMainAt(t, f.db) != "" {
			t.Fatal("a joined till uploads under its own till_id: the stale state must go")
		}
		last := cloud.post(cloud.count() - 1)
		if last["till_id"] != "till-r1" {
			t.Fatalf("last POST body = %v, want till_id=till-r1", last)
		}
	})
}

func TestPushReportArchives_403OtherCodeStopsNoState(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{respond: func(map[string]any) (int, string) { return http.StatusForbidden, "something_else" }}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-403c.db", "cloud", 3)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != 1 || notMainAt(t, f.db) != "" || parkedCount(t, f) != 0 {
		t.Fatalf("posts=%d state=%q parked=%d, want 1 post, no state, nothing parked", cloud.count(), notMainAt(t, f.db), parkedCount(t, f))
	}
}

func TestPushReportArchives_ParkedRowReleasedOnceOnSlotChange(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{respond: func(map[string]any) (int, string) { return http.StatusConflict, "content_conflict" }}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-release.db", "cloud", 1)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if parkedCount(t, f) != 1 || cloud.count() != 1 {
		t.Fatalf("parked=%d posts=%d", parkedCount(t, f), cloud.count())
	}
	setReplica(t, f.db, "till-r1")
	reportArchiveLastNS.Store(0)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != 2 || cloud.post(1)["till_id"] != "till-r1" {
		t.Fatalf("posts=%d, want the parked row sent once under the new slot", cloud.count())
	}
	reportArchiveLastNS.Store(0)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if cloud.count() != 2 || parkedCount(t, f) != 1 {
		t.Fatalf("posts=%d parked=%d, want re-parked under the new slot and not sent again", cloud.count(), parkedCount(t, f))
	}
}

func TestPushReportArchives_TillModeKeepsParkMarks(t *testing.T) {
	noArchiveThrottle(t)
	cloud := &archiveCloud{respond: func(map[string]any) (int, string) { return http.StatusConflict, "content_conflict" }}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedArchiveFixture(t, "ra-tillmode.db", "cloud", 1)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if err := data.NewSettingsRepo(f.db).Set(context.Background(), data.ReportRetentionModeKey, "till"); err != nil {
		t.Fatal(err)
	}
	reportArchiveLastNS.Store(0)
	pushReportArchives(context.Background(), testCfg(srv.URL), f.db)
	if parkedCount(t, f) != 1 {
		t.Fatalf("parked = %d, want the park mark kept in till mode", parkedCount(t, f))
	}
}
