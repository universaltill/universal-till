package cloudsync

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/dayrecords"
)

// dayCloud is the archive route: GET says whether day packages are taken,
// POST answers with status.
type dayCloud struct {
	mu      sync.Mutex
	enabled bool
	ownDays []map[string]string
	status  int
	gets    int
	posts   []reportArchiveUpload
}

func (c *dayCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.URL.Path != reportArchivePath || r.Header.Get("Authorization") != "Bearer tok-1" {
		w.WriteHeader(http.StatusTeapot)
		return
	}
	if r.Method == http.MethodGet {
		c.gets++
		if r.URL.Query().Get("store_id") != "store-1" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"coverage": []any{}, "day_records": map[string]any{"enabled": c.enabled, "own_days": c.ownDays}}})
		return
	}
	var u reportArchiveUpload
	_ = json.NewDecoder(r.Body).Decode(&u)
	c.posts = append(c.posts, u)
	w.WriteHeader(c.status)
	_, _ = w.Write([]byte(`{"data":{"created":true},"error":null}`))
}

func dayFixture(t *testing.T, enabled bool) (*dayCloud, *sql.DB, func()) {
	t.Helper()
	prev := dayRecordsIntervalNS.Load()
	dayRecordsIntervalNS.Store(0)
	dayRecordsLastNS.Store(0)
	t.Cleanup(func() { dayRecordsIntervalNS.Store(prev); dayRecordsLastNS.Store(0) })
	c := &dayCloud{enabled: enabled, status: http.StatusOK}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	d := openMigratedDB(t, "days.db").DB
	return c, d, func() { pushDayRecords(context.Background(), testCfg(srv.URL), d) }
}

func signedSale(t *testing.T, d *sql.DB, id, day string) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, completed_at, local_date)
		 VALUES ('ID','R-ID','completed','sale','EUR',1000,0,160,1000,'DAYT10:00:00Z','DAYT10:00:00Z','DAY')`,
		`INSERT INTO fiscal_tse_signatures (sale_id, transaction_number, signature_counter, serial_number, start_time, log_time, signature, signature_algorithm)
		 VALUES ('ID',1,2,'SER','a','b','SIG','ecdsa')`,
	} {
		if _, err := d.Exec(strings.NewReplacer("ID", id, "DAY", day).Replace(q)); err != nil {
			t.Fatal(err)
		}
	}
}

func daysAgo(n int) string { return time.Now().AddDate(0, 0, -n).Format(time.DateOnly) }

func TestDayRecords_SendsEachFinishedDayOnce(t *testing.T) {
	c, d, push := dayFixture(t, true)
	signedSale(t, d, "a", daysAgo(40))
	signedSale(t, d, "b", daysAgo(2))
	signedSale(t, d, "today", daysAgo(0))
	push()
	if len(c.posts) != 2 {
		t.Fatalf("posts = %d, want the two finished days", len(c.posts))
	}
	p := c.posts[0]
	if p.Kind != "day_records" || p.StoreID != "store-1" || p.TillID != "" || !strings.HasPrefix(p.Period, daysAgo(40)+"T-") {
		t.Fatalf("upload = %s %s %q %s", p.Kind, p.StoreID, p.TillID, p.Period)
	}
	var env struct {
		ZIP string `json:"zip_base64"`
	}
	_ = json.Unmarshal(p.Content, &env)
	raw, _ := base64.StdEncoding.DecodeString(env.ZIP)
	if _, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatalf("content is not a ZIP: %v", err)
	}
	push()
	if len(c.posts) != 2 {
		t.Fatalf("unchanged days were sent again: %d posts", len(c.posts))
	}
	// A late change on a recent day goes up as a second version.
	signedSale(t, d, "late", daysAgo(2))
	push()
	if len(c.posts) != 3 || c.posts[2].Period == c.posts[1].Period {
		t.Fatalf("a changed day must go up as a new version: %d posts", len(c.posts))
	}
}

func TestDayRecords_ALossOnTheTillIsNotSent(t *testing.T) {
	c, d, push := dayFixture(t, true)
	signedSale(t, d, "a", daysAgo(2))
	signedSale(t, d, "b", daysAgo(2))
	push()
	if _, err := d.Exec(`DELETE FROM fiscal_tse_signatures WHERE sale_id='b'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM sales WHERE id='b'`); err != nil {
		t.Fatal(err)
	}
	push()
	if len(c.posts) != 1 {
		t.Fatalf("posts = %d: a day with fewer sales than before must not go up", len(c.posts))
	}
}

func TestDayRecords_NothingWithoutCloudYesOrSignedSales(t *testing.T) {
	c, d, push := dayFixture(t, false)
	push()
	if c.gets != 0 {
		t.Error("a till without signed sales must not even ask")
	}
	signedSale(t, d, "a", daysAgo(2))
	push()
	if c.gets != 1 || len(c.posts) != 0 {
		t.Errorf("switch off: gets = %d posts = %d, want 1 and 0", c.gets, len(c.posts))
	}
}

func TestDayRecords_OnlyTheMainTillSends(t *testing.T) {
	c, d, push := dayFixture(t, true)
	signedSale(t, d, "a", daysAgo(2))
	if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES ('sync.primary_url','http://main:8080')
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`); err != nil {
		t.Fatal(err)
	}
	push()
	if c.gets != 0 || len(c.posts) != 0 {
		t.Errorf("a joined till asked %d times and sent %d", c.gets, len(c.posts))
	}
}

func TestDayRecords_ARefusalStopsTheRoundAndTriesAgain(t *testing.T) {
	c, d, push := dayFixture(t, true)
	signedSale(t, d, "a", daysAgo(3))
	signedSale(t, d, "b", daysAgo(2))
	for _, status := range []int{402, 403, 404, 500} {
		c.posts, c.status = nil, status
		push()
		if len(c.posts) != 1 {
			t.Errorf("%d: posts = %d, want the round to stop", status, len(c.posts))
		}
	}
	c.posts, c.status = nil, http.StatusBadRequest
	push()
	if len(c.posts) != 2 {
		t.Errorf("400: posts = %d, want the next day to be tried", len(c.posts))
	}
	c.posts, c.status = nil, http.StatusOK
	push()
	if len(c.posts) != 2 {
		t.Errorf("after a yes: posts = %d, want both days", len(c.posts))
	}
}

func TestDayRecords_AskedAtMostOncePerInterval(t *testing.T) {
	c, d, push := dayFixture(t, true)
	dayRecordsIntervalNS.Store(int64(time.Hour))
	signedSale(t, d, "a", daysAgo(2))
	push()
	push()
	if c.gets != 1 {
		t.Errorf("gets = %d, want 1", c.gets)
	}
}

// Days the cloud can never take must not hold back the days after them, and
// one round of a till that catches up stays bounded.
func TestDayRecords_BadDaysDoNotBlockAndARoundIsBounded(t *testing.T) {
	c, d, push := dayFixture(t, true)
	for i := range 15 {
		signedSale(t, d, "s"+strconv.Itoa(i), daysAgo(60-i))
	}
	c.status = http.StatusBadRequest
	push()
	if len(c.posts) != 15 {
		t.Errorf("refused days: tried %d, want all 15", len(c.posts))
	}
	c.posts, c.status = nil, http.StatusOK
	push()
	if len(c.posts) != dayRecordsBatch {
		t.Errorf("one round sent %d days, want %d", len(c.posts), dayRecordsBatch)
	}
	push()
	if len(c.posts) != 15 {
		t.Errorf("after two rounds %d days, want 15", len(c.posts))
	}
}

// ut-docs#8977: the export files of the signing service use the same door.
func TestArchiveTakesAndSendRecords(t *testing.T) {
	c, d, _ := dayFixture(t, true)
	srv := httptest.NewServer(c)
	defer srv.Close()
	cfg := testCfg(srv.URL)
	ctx := context.Background()
	if ok, err := ArchiveTakesRecords(ctx, cfg, d); err != nil || !ok {
		t.Fatalf("takes = %v, %v", ok, err)
	}
	p := dayrecords.Package{Period: "2026-01-15T-0123456789abcdef", SHA256: "s", ZIP: []byte("z")}
	if err := SendRecords(ctx, cfg, "closing_export", p); err != nil {
		t.Fatal(err)
	}
	if len(c.posts) != 1 || c.posts[0].Kind != "closing_export" || c.posts[0].Period != p.Period || c.posts[0].StoreID != "store-1" {
		t.Fatalf("posts = %+v", c.posts)
	}
	if err := SendRecords(ctx, cfg, "closing_export", dayrecords.Package{ZIP: make([]byte, 6_000_000)}); !errors.Is(err, ErrRecordsRefused) || len(c.posts) != 1 {
		t.Errorf("too large: %v", err)
	}
	c.status = http.StatusBadRequest
	if err := SendRecords(ctx, cfg, "closing_export", p); !errors.Is(err, ErrRecordsRefused) {
		t.Errorf("refused: %v", err)
	}
	c.status = http.StatusBadGateway
	if err := SendRecords(ctx, cfg, "closing_export", p); err == nil || errors.Is(err, ErrRecordsRefused) {
		t.Errorf("server trouble: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES ('sync.primary_url', 'http://main') ON CONFLICT(key) DO UPDATE SET value = excluded.value`); err != nil {
		t.Fatal(err)
	}
	if ok, err := ArchiveTakesRecords(ctx, cfg, d); err != nil || ok {
		t.Errorf("an additional till: %v, %v", ok, err)
	}
}
