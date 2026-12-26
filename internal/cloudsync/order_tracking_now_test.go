package cloudsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#4238: a status change reaches the cloud at once, on its own small
// call, not with the next two-minute check-in.

// changesCloud keeps a store's orders like the real one and counts calls.
type changesCloud struct {
	mu         sync.Mutex
	rows       map[string]map[string]any
	changes    []map[string]any
	snapshots  int
	other      []string
	status     int    // non-zero: the answer to a change
	body       string // with status: the answer's body
	old        bool
	snapStatus int           // non-zero: the answer to a whole list
	snapBody   string        // with snapStatus: the answer's body
	keptNewer  int           // reported in the answer to a change
	at         []time.Time   // when each call came
	hang       chan struct{} // non-nil: every call waits for it, or its caller to give up
}

func (c *changesCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.at = append(c.at, time.Now())
	hang := c.hang
	c.mu.Unlock()
	if hang != nil {
		select {
		case <-hang:
		case <-r.Context().Done():
			return
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var b struct {
		Orders  []map[string]any `json:"orders"`
		Removed []string         `json:"removed"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	switch {
	case r.URL.Path == "/v1/stores/order-tracking-snapshot":
		c.snapshots++
		if c.snapStatus != 0 {
			w.WriteHeader(c.snapStatus)
			_, _ = w.Write([]byte(c.snapBody))
			return
		}
		c.rows = map[string]map[string]any{}
	case r.URL.Path == "/v1/stores/order-tracking-changes" && !c.old:
		c.changes = append(c.changes, map[string]any{"orders": b.Orders, "removed": b.Removed})
		if c.status != 0 {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
			return
		}
	default:
		c.other = append(c.other, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	for _, o := range b.Orders {
		c.rows[o["token"].(string)] = o
	}
	for _, t := range b.Removed {
		delete(c.rows, t)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true, "order_count": len(c.rows), "kept_newer": c.keptNewer}})
}

func (c *changesCloud) counts() (changes, snapshots int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.changes), c.snapshots
}

func (c *changesCloud) statusOf(tok string) any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rows[tok]["status"]
}

type nowEnv struct {
	cloud *changesCloud
	db    *sql.DB
	url   string
	kick  chan struct{}
	stop  func() // ends the loop and waits for it; the cleanup calls it too
}

// startNow runs the loop of a paid main till whose cloud has the page. It sets
// the package's waiting times, so a loop started before must be stopped first.
func startNow(t *testing.T, cloud *changesCloud, seed func(*sql.DB)) *nowEnv {
	t.Helper()
	settle, gap, retry := orderTrackingSettle, orderTrackingGap, orderTrackingRetry
	orderTrackingSettle, orderTrackingGap, orderTrackingRetry = 20*time.Millisecond, 60*time.Millisecond, 20*time.Millisecond
	srv := httptest.NewServer(cloud)
	d := openMigratedDB(t, "now.db").DB
	if err := data.NewSettingsRepo(d).Set(context.Background(), "entitlement.order_tracking_page", "true"); err != nil {
		t.Fatal(err)
	}
	if seed != nil {
		seed(d)
	}
	e := &nowEnv{cloud: cloud, db: d, url: srv.URL, kick: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	StartOrderTracking(ctx, testCfg(srv.URL), d, e.kick, &wg)
	e.stop = func() {
		cancel()
		wg.Wait()
	}
	t.Cleanup(func() {
		e.stop()
		srv.Close()
		orderTrackingSettle, orderTrackingGap, orderTrackingRetry = settle, gap, retry
	})
	return e
}

func (e *nowEnv) nudge() {
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("not within 5 s: %s", what)
}

func setStatus(t *testing.T, d *sql.DB, no, status string) {
	t.Helper()
	if ok, _, err := data.NewPOSRepo(d).ApplyOrderStatus(context.Background(), no, status, "", time.Now().UTC().Format(time.RFC3339), func(string) bool { return true }); err != nil || !ok {
		t.Fatalf("status %s: %v %v", status, ok, err)
	}
}

func TestOrderTrackingNowSendsOnlyTheChange(t *testing.T) {
	var a, b string
	e := startNow(t, &changesCloud{}, func(d *sql.DB) {
		at := time.Now().UTC().Format(time.RFC3339)
		a, b = seedTrackedSale(t, d, "s1", "R-1", "preparing", at), seedTrackedSale(t, d, "s2", "R-2", "preparing", at)
	})
	e.nudge() // the first call after a start has nothing to compare with
	eventually(t, "the whole list once", func() bool { return e.cloud.statusOf(b) == "preparing" })

	setStatus(t, e.db, "R-1", "ready")
	e.nudge()
	eventually(t, "ready in the cloud", func() bool { return e.cloud.statusOf(a) == "ready" })
	changes, snapshots := e.cloud.counts()
	if changes != 1 || snapshots != 1 {
		t.Fatalf("%d changes, %d whole lists; want 1 and 1", changes, snapshots)
	}
	if got := e.cloud.changes[0]["orders"].([]map[string]any); len(got) != 1 || got[0]["token"] != a {
		t.Errorf("change = %v, want the one order that changed", got)
	}
	if len(e.cloud.other) != 0 {
		t.Errorf("other calls: %v, want none (no check-in)", e.cloud.other)
	}

	// The next check-in finds nothing to send.
	if err := pushOrderTrackingIfChanged(context.Background(), testCfg(e.url), e.db); err != nil {
		t.Fatal(err)
	}
	if c, s := e.cloud.counts(); c != 1 || s != 1 {
		t.Errorf("after the check-in: %d changes, %d lists; want no further call", c, s)
	}

	// A sale that is no order any more is taken away.
	if _, err := e.db.Exec(`UPDATE sales SET status='voided' WHERE id='s2'`); err != nil {
		t.Fatal(err)
	}
	e.nudge()
	eventually(t, "the voided order gone", func() bool { return e.cloud.statusOf(b) == nil })
}

func TestOrderTrackingNowCombinesAndStaysIdle(t *testing.T) {
	e := startNow(t, &changesCloud{}, func(d *sql.DB) {
		for i := range 30 {
			no := fmt.Sprintf("R-%d", i)
			seedTrackedSale(t, d, "s"+no, no, "preparing", time.Now().UTC().Format(time.RFC3339))
		}
	})
	time.Sleep(150 * time.Millisecond)
	if c, s := e.cloud.counts(); c+s != 0 {
		t.Fatalf("an idle till made %d calls", c+s)
	}
	e.nudge()
	eventually(t, "the first list", func() bool { _, s := e.cloud.counts(); return s == 1 })
	for i := range 30 {
		setStatus(t, e.db, fmt.Sprintf("R-%d", i), "ready")
		e.nudge()
	}
	eventually(t, "all ready", func() bool {
		e.cloud.mu.Lock()
		defer e.cloud.mu.Unlock()
		for _, r := range e.cloud.rows {
			if r["status"] != "ready" {
				return false
			}
		}
		return true
	})
	if c, _ := e.cloud.counts(); c > 10 {
		t.Errorf("30 changes took %d calls, want them combined", c)
	}
	before, _ := e.cloud.counts()
	e.nudge() // something else changed, no order did
	time.Sleep(150 * time.Millisecond)
	if after, _ := e.cloud.counts(); after != before {
		t.Errorf("a nudge without a changed order made %d calls", after-before)
	}
}

// Older clouds, and one whose rows are not what the till thinks, get the
// whole list.
func TestOrderTrackingNowFallsBackToTheWholeList(t *testing.T) {
	for name, spoil := range map[string]func(*changesCloud){
		"old cloud": func(c *changesCloud) { c.old = true },
		// Review T1: an older cloud answers an unknown till route 401 with
		// no code.
		"old cloud, 401": func(c *changesCloud) { c.status = http.StatusUnauthorized },
		"over the cap":   func(c *changesCloud) { c.status = http.StatusConflict },
		"rows differ":    func(c *changesCloud) { c.rows["ffffffffffffffffffffffffffffffff"] = map[string]any{"status": "new"} },
	} {
		t.Run(name, func(t *testing.T) {
			var a string
			e := startNow(t, &changesCloud{}, func(d *sql.DB) {
				a = seedTrackedSale(t, d, "s1", "R-1", "preparing", time.Now().UTC().Format(time.RFC3339))
			})
			e.nudge()
			eventually(t, "the first list", func() bool { _, s := e.cloud.counts(); return s == 1 })
			e.cloud.mu.Lock()
			spoil(e.cloud)
			e.cloud.mu.Unlock()
			setStatus(t, e.db, "R-1", "ready")
			e.nudge()
			eventually(t, "a second whole list", func() bool { _, s := e.cloud.counts(); return s == 2 && e.cloud.statusOf(a) == "ready" })
			e.cloud.mu.Lock()
			defer e.cloud.mu.Unlock()
			if len(e.cloud.rows) != 1 {
				t.Errorf("cloud holds %d orders, want 1", len(e.cloud.rows))
			}
		})
	}
}

// Only a till that may push does: the main till of a paid shop whose cloud
// serves the page. A replica would delete the main till's rows.
func TestOrderTrackingNowOnlyWhereThePageIs(t *testing.T) {
	for name, kv := range map[string][2]string{
		"replica":       {"sync.primary_url", "http://10.0.0.2:8080"},
		"cloud no page": {"entitlement.order_tracking_page", "false"},
	} {
		t.Run(name, func(t *testing.T) {
			e := startNow(t, &changesCloud{}, func(d *sql.DB) {
				seedTrackedSale(t, d, "s1", "R-1", "ready", time.Now().UTC().Format(time.RFC3339))
				if err := data.NewSettingsRepo(d).Set(context.Background(), kv[0], kv[1]); err != nil {
					t.Fatal(err)
				}
			})
			e.nudge()
			time.Sleep(200 * time.Millisecond)
			if c, s := e.cloud.counts(); c+s != 0 {
				t.Errorf("made %d calls, want none", c+s)
			}
		})
	}
}

// A cloud in trouble gets a few tries, then peace; the check-in delivers.
func TestOrderTrackingNowGivesUpAndLeavesItToTheCheckin(t *testing.T) {
	var a string
	e := startNow(t, &changesCloud{}, func(d *sql.DB) {
		a = seedTrackedSale(t, d, "s1", "R-1", "preparing", time.Now().UTC().Format(time.RFC3339))
	})
	e.nudge()
	eventually(t, "the first list", func() bool { _, s := e.cloud.counts(); return s == 1 })
	e.cloud.mu.Lock()
	e.cloud.status = http.StatusInternalServerError
	e.cloud.mu.Unlock()
	setStatus(t, e.db, "R-1", "ready")
	e.nudge()
	time.Sleep(700 * time.Millisecond)
	if c, _ := e.cloud.counts(); c != 1+orderTrackingRetries {
		t.Errorf("tried %d times, want %d", c, 1+orderTrackingRetries)
	}
	e.cloud.mu.Lock()
	e.cloud.status = 0
	e.cloud.mu.Unlock()
	if err := pushOrderTrackingIfChanged(context.Background(), testCfg(e.url), e.db); err != nil {
		t.Fatal(err)
	}
	if got := e.cloud.statusOf(a); got != "ready" {
		t.Errorf("after the check-in = %v, want ready", got)
	}
}

// An order open for days is not lost when only recent sales are read again.
func TestOrderTrackingNowKeepsOldOpenOrders(t *testing.T) {
	var old, fresh string
	e := startNow(t, &changesCloud{}, func(d *sql.DB) {
		at := time.Now().UTC().Format(time.RFC3339)
		old, fresh = seedTrackedSale(t, d, "s1", "R-1", "preparing", at), seedTrackedSale(t, d, "s2", "R-2", "preparing", at)
		if _, err := d.Exec(`UPDATE sales SET created_at=? WHERE id='s1'`, time.Now().UTC().AddDate(0, 0, -9).Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	})
	e.nudge()
	eventually(t, "the first list", func() bool { return e.cloud.statusOf(old) != nil })
	setStatus(t, e.db, "R-2", "ready")
	e.nudge()
	eventually(t, "ready", func() bool { return e.cloud.statusOf(fresh) == "ready" })
	if e.cloud.statusOf(old) != "preparing" {
		t.Error("the old open order was taken away")
	}
	if err := pushOrderTrackingIfChanged(context.Background(), testCfg(e.url), e.db); err != nil {
		t.Fatal(err)
	}
	if c, s := e.cloud.counts(); c != 1 || s != 1 {
		t.Errorf("the check-in sent again: %d changes, %d lists", c, s)
	}
}

// An order whose money was paid back in full reads "cancelled" on the
// customer's page, from the time of the refund; a part refund changes nothing.
func TestOrderTrackingRefundedOrderIsCancelled(t *testing.T) {
	cloud := &changesCloud{}
	now := time.Now().UTC()
	at := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339) }
	sale := func(d *sql.DB, id, typ, status, tok, created string, total int) {
		t.Helper()
		if _, err := d.Exec(`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, order_status, tracking_token) VALUES (?,?,'completed',?,'GBP',?,0,0,?,?,?,NULLIF(?,''))`,
			id, id, typ, total, total, created, status, tok); err != nil {
			t.Fatal(err)
		}
	}
	refund := func(d *sql.DB, id, original, created string, total int) {
		t.Helper()
		sale(d, id, "return", "", "", created, total)
		if _, err := d.Exec(`INSERT INTO sale_links (id, sale_id, original_sale_id, reason) VALUES (?,?,?,'')`, id+"-l", id, original); err != nil {
			t.Fatal(err)
		}
	}
	e := startNow(t, cloud, func(d *sql.DB) {
		sale(d, "full", "sale", "preparing", "tok-full", at(time.Hour), 500)
		sale(d, "part", "sale", "ready", "tok-part", at(time.Hour), 500)
		sale(d, "done", "sale", "collected", "tok-done", at(time.Hour), 500)
		sale(d, "old", "sale", "preparing", "tok-old", at(5*time.Hour), 500)
		refund(d, "r-part", "part", at(time.Minute), 200)
		refund(d, "r-done", "done", at(time.Minute), 500)
		refund(d, "r-old", "old", at(3*time.Hour), 500)
	})
	if _, err := e.db.Exec(`UPDATE sales SET order_status_updated_at = CASE id WHEN 'old' THEN ? ELSE ? END WHERE sale_type = 'sale'`, at(4*time.Hour), at(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.nudge()
	eventually(t, "the first list", func() bool { return cloud.statusOf("tok-full") == "preparing" })
	if cloud.statusOf("tok-part") != "ready" || cloud.statusOf("tok-done") != "collected" || cloud.statusOf("tok-old") != nil {
		t.Errorf("part %v, collected %v, refunded 3 h ago %v; want ready, collected and gone", cloud.statusOf("tok-part"), cloud.statusOf("tok-done"), cloud.statusOf("tok-old"))
	}
	refund(e.db, "r-1", "full", at(time.Minute), 200)
	refund(e.db, "r-2", "full", at(0), 300)
	e.nudge()
	eventually(t, "the refund", func() bool { return cloud.statusOf("tok-full") == "cancelled" })
	cloud.mu.Lock()
	defer cloud.mu.Unlock()
	if got := cloud.rows["tok-full"]["status_updated_at"]; got != at(0) {
		t.Errorf("cancelled at %v, want the last refund's time %s", got, at(0))
	}
}
