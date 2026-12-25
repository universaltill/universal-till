package cloudsync

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// Fable's second review of ut-docs#4238: T1 to T4 and the till's half of C2.

// trackTestDay is yesterday: a fixed date would now be past the 14 days an
// open order is listed for (pos.OrderTrackingOpenExpiry).
var trackTestDay = time.Now().UTC().Add(-24 * time.Hour).Format("2006-01-02")

func nowISO(ago time.Duration) string { return time.Now().UTC().Add(-ago).Format(time.RFC3339) }

func (c *changesCloud) times() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.at)
}

// T1: the check-in uses the changes call only where the cloud says the page,
// and with it the route, exists. An older cloud gets the whole list.
func TestOrderTrackingCheckinAsksForChangesOnlyWhereThePageIs(t *testing.T) {
	cloud := &changesCloud{}
	e := startNow(t, cloud, func(d *sql.DB) { seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(0)) })
	e.nudge()
	eventually(t, "the first list", func() bool { _, s := cloud.counts(); return s == 1 })
	if err := data.NewSettingsRepo(e.db).Set(context.Background(), "entitlement.order_tracking_page", "false"); err != nil {
		t.Fatal(err)
	}
	setStatus(t, e.db, "R-1", "ready")
	if err := pushOrderTrackingIfChanged(context.Background(), testCfg(e.url), e.db); err != nil {
		t.Fatal(err)
	}
	if c, s := cloud.counts(); c != 0 || s != 2 {
		t.Errorf("check-in without the page: %d changes calls, %d lists; want 0 and 2", c, s)
	}
}

// T2: the loop's load protections.
func TestOrderTrackingNowKeepsItsPace(t *testing.T) {
	cloud := &changesCloud{}
	e := startNow(t, cloud, func(d *sql.DB) {
		seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(0))
		seedTrackedSale(t, d, "s2", "R-2", "preparing", nowISO(0))
	})
	orderTrackingSettle, orderTrackingGap = 120*time.Millisecond, 400*time.Millisecond
	kicked := time.Now()
	e.nudge()
	eventually(t, "the first list", func() bool { _, s := cloud.counts(); return s == 1 })
	if first := cloud.times()[0]; first.Sub(kicked) < orderTrackingSettle {
		t.Errorf("first call %v after the kick, want at least the settle time %v", first.Sub(kicked), orderTrackingSettle)
	}
	setStatus(t, e.db, "R-1", "ready")
	e.nudge()
	setStatus(t, e.db, "R-2", "ready") // within the settle time: the same call
	e.nudge()
	eventually(t, "the second call", func() bool { c, _ := cloud.counts(); return c >= 1 })
	time.Sleep(100 * time.Millisecond)
	if c, _ := cloud.counts(); c != 1 {
		t.Fatalf("two taps within the settle time made %d calls, want 1", c)
	}
	at := cloud.times()
	if gap := at[1].Sub(at[0]); gap < orderTrackingGap {
		t.Errorf("second call %v after the first, want at least the gap %v", gap, orderTrackingGap)
	}
}

func TestOrderTrackingNowRetriesOnlyWhatMayPass(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		calls  int
	}{
		"401 with a code": {http.StatusUnauthorized, `{"error":{"code":"forbidden_here"}}`, 1},
		"403":             {http.StatusForbidden, `{"error":{"code":"main_till_required"}}`, 1},
		"429":             {http.StatusTooManyRequests, "", 1 + orderTrackingRetries},
		"503":             {http.StatusServiceUnavailable, "", 1 + orderTrackingRetries},
	} {
		t.Run(name, func(t *testing.T) {
			cloud := &changesCloud{}
			e := startNow(t, cloud, func(d *sql.DB) { seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(0)) })
			e.nudge()
			eventually(t, "the first list", func() bool { _, s := cloud.counts(); return s == 1 })
			cloud.mu.Lock()
			cloud.status, cloud.body = tc.status, tc.body
			cloud.mu.Unlock()
			setStatus(t, e.db, "R-1", "ready")
			e.nudge()
			time.Sleep(600 * time.Millisecond)
			if c, s := cloud.counts(); c != tc.calls || s != 1 {
				t.Errorf("%d changes calls and %d lists, want %d and 1", c, s, tc.calls)
			}
		})
	}
}

// An older cloud is asked for the changes call once an hour, not every time;
// a token taken away is sent as removed.
func TestOrderTrackingNowAsksAnOldCloudOnceAndSendsRemovals(t *testing.T) {
	cloud := &changesCloud{old: true}
	e := startNow(t, cloud, func(d *sql.DB) {
		seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(0))
		seedTrackedSale(t, d, "s2", "R-2", "preparing", nowISO(0))
	})
	e.nudge()
	eventually(t, "the first list", func() bool { _, s := cloud.counts(); return s == 1 })
	for i, st := range []string{"ready", "collected"} {
		setStatus(t, e.db, "R-1", st)
		e.nudge()
		eventually(t, "a list", func() bool { _, s := cloud.counts(); return s == 2+i })
	}
	cloud.mu.Lock()
	asked := len(cloud.other)
	cloud.old, cloud.snapshots = false, 0
	cloud.mu.Unlock()
	if asked != 1 {
		t.Errorf("the old cloud was asked for the changes call %d times, want 1", asked)
	}

	e.stop() // startNow writes the waiting times this loop reads
	fresh := &changesCloud{}
	e2 := startNow(t, fresh, func(d *sql.DB) {
		seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(0))
		seedTrackedSale(t, d, "s2", "R-2", "preparing", nowISO(0))
	})
	e2.nudge()
	eventually(t, "the first list", func() bool { _, s := fresh.counts(); return s == 1 })
	tok := ""
	if err := e2.db.QueryRow(`SELECT tracking_token FROM sales WHERE id='s2'`).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	if _, err := e2.db.Exec(`DELETE FROM sales WHERE id='s2'`); err != nil {
		t.Fatal(err)
	}
	e2.nudge()
	eventually(t, "a changes call", func() bool { c, _ := fresh.counts(); return c == 1 })
	fresh.mu.Lock()
	removed := fresh.changes[0]["removed"].([]string)
	fresh.mu.Unlock()
	if !slices.Equal(removed, []string{tok}) {
		t.Errorf("removed = %v, want the order taken away", removed)
	}
	if _, s := fresh.counts(); s != 1 {
		t.Errorf("%d lists, want the removal on the changes call alone", s)
	}
}

// One call gives up at the timeout; the check-in's tracking step does not wait
// behind a hanging cloud either (T4).
func TestOrderTrackingGivesUpOnAHangingCloud(t *testing.T) {
	cloud := &changesCloud{}
	e := startNow(t, cloud, func(d *sql.DB) { seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(0)) })
	timeout, checkin := orderTrackingTimeout, orderTrackingCheckinTimeout
	orderTrackingTimeout, orderTrackingCheckinTimeout = 150*time.Millisecond, 150*time.Millisecond
	t.Cleanup(func() { orderTrackingTimeout, orderTrackingCheckinTimeout = timeout, checkin })
	hang := make(chan struct{})
	cloud.mu.Lock()
	cloud.hang = hang
	cloud.mu.Unlock()
	t.Cleanup(func() { close(hang) })
	e.nudge() // the loop's call now hangs, holding its turn
	// It gives up at the timeout and tries again.
	eventually(t, "the loop's call given up and tried again", func() bool { return len(cloud.times()) >= 2 })
	started := time.Now()
	err := pushOrderTrackingIfChanged(context.Background(), testCfg(e.url), e.db)
	if took := time.Since(started); took > 3*orderTrackingCheckinTimeout {
		t.Errorf("the check-in's tracking step took %v behind a hanging cloud, want about %v", took, orderTrackingCheckinTimeout)
	}
	if err == nil {
		t.Error("the check-in reported success with nothing sent")
	}
}

// Retries are spread, so tills that failed together do not come back together.
func TestOrderTrackingRetryJitter(t *testing.T) {
	seen := map[time.Duration]bool{}
	for range 50 {
		d := retryJitter(time.Second)
		if d < 800*time.Millisecond || d > 1200*time.Millisecond {
			t.Fatalf("jitter %v outside 0.8 to 1.2 s", d)
		}
		seen[d] = true
	}
	if len(seen) < 10 {
		t.Errorf("only %d different waits in 50", len(seen))
	}
}

// T3: a status tap after a full refund (a goodwill refund, the food still
// coming) shows; a voided sale reads "cancelled".
func TestOrderTrackingTapAfterRefundAndVoid(t *testing.T) {
	cloud := &changesCloud{}
	var full, voided string
	e := startNow(t, cloud, func(d *sql.DB) {
		full = seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(time.Hour))
		voided = seedTrackedSale(t, d, "s2", "R-2", "preparing", nowISO(time.Hour))
		if _, err := d.Exec(`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at) VALUES ('r1','R-1R','completed','return','GBP',370,0,0,370,?)`, nowISO(30*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`INSERT INTO sale_links (id, sale_id, original_sale_id, reason) VALUES ('l1','r1','s1','')`); err != nil {
			t.Fatal(err)
		}
	})
	e.nudge()
	eventually(t, "the refund", func() bool { return cloud.statusOf(full) == "cancelled" })
	setStatus(t, e.db, "R-1", "ready")
	if _, err := e.db.Exec(`UPDATE sales SET status='voided', voided_at=? WHERE id='s2'`, nowISO(0)); err != nil {
		t.Fatal(err)
	}
	e.nudge()
	eventually(t, "the tap and the void", func() bool {
		return cloud.statusOf(full) == "ready" && cloud.statusOf(voided) == "cancelled"
	})
}

// C2: the till stops listing an open order 14 days after its last change, as
// the cloud does.
func TestOrderTrackingOpenOrderEndsAfterFourteenDays(t *testing.T) {
	cloud := &changesCloud{}
	var old, recent string
	e := startNow(t, cloud, func(d *sql.DB) {
		old = seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(15*24*time.Hour))
		recent = seedTrackedSale(t, d, "s2", "R-2", "preparing", nowISO(13*24*time.Hour))
		if _, err := d.Exec(`UPDATE sales SET created_at=? WHERE id IN ('s1','s2')`, nowISO(16*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	})
	e.nudge()
	eventually(t, "the first list", func() bool { _, s := cloud.counts(); return s == 1 })
	if cloud.statusOf(old) != nil || cloud.statusOf(recent) != "preparing" {
		t.Errorf("15 days since the last change %v, 13 days %v; want gone and preparing", cloud.statusOf(old), cloud.statusOf(recent))
	}
}

// Round 3 N6: the check-in's deadline holds while it waits for its turn behind
// a quick call that hangs longer than the check-in may wait.
func TestOrderTrackingCheckinDoesNotWaitForTheTurn(t *testing.T) {
	cloud := &changesCloud{}
	e := startNow(t, cloud, func(d *sql.DB) { seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(0)) })
	timeout, checkin := orderTrackingTimeout, orderTrackingCheckinTimeout
	orderTrackingTimeout, orderTrackingCheckinTimeout = 3*time.Second, 150*time.Millisecond
	t.Cleanup(func() { orderTrackingTimeout, orderTrackingCheckinTimeout = timeout, checkin })
	hang := make(chan struct{})
	cloud.mu.Lock()
	cloud.hang = hang
	cloud.mu.Unlock()
	t.Cleanup(func() { close(hang) })
	e.nudge()
	eventually(t, "the loop's call", func() bool { return len(cloud.times()) == 1 })
	started := time.Now()
	_ = pushOrderTrackingIfChanged(context.Background(), testCfg(e.url), e.db)
	if took := time.Since(started); took > time.Second {
		t.Errorf("the check-in waited %v for its turn, want about %v", took, orderTrackingCheckinTimeout)
	}
}

// Round 3 N4: the cloud's main_till_required is remembered, so the till
// prints no QR, and forgotten once a list gets through.
func TestOrderTrackingRemembersMainTillRequired(t *testing.T) {
	cloud := &changesCloud{snapStatus: http.StatusForbidden, snapBody: `{"error":{"code":"main_till_required"}}`}
	e := startNow(t, cloud, func(d *sql.DB) { seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(0)) })
	refused := func() string {
		v, _, _ := data.NewSettingsRepo(e.db).Get(context.Background(), "cloudsync.order_tracking_refused")
		return v
	}
	e.nudge()
	eventually(t, "the refusal remembered", func() bool { return refused() == "main_till_required" })
	cloud.mu.Lock()
	cloud.snapStatus = 0
	cloud.mu.Unlock()
	if err := pushOrderTrackingIfChanged(context.Background(), testCfg(e.url), e.db); err != nil {
		t.Fatal(err)
	}
	if got := refused(); got != "" {
		t.Errorf("after a list got through: %q, want cleared", got)
	}
}

// Round 3 N5: when the cloud kept a newer status than a change carried (the
// till's clock went back), the till sends its whole list at once, and the
// cloud writes that as it is.
func TestOrderTrackingKeptNewerSendsTheWholeList(t *testing.T) {
	cloud := &changesCloud{}
	e := startNow(t, cloud, func(d *sql.DB) { seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(0)) })
	e.nudge()
	eventually(t, "the first list", func() bool { _, s := cloud.counts(); return s == 1 })
	cloud.mu.Lock()
	cloud.keptNewer = 1
	cloud.mu.Unlock()
	setStatus(t, e.db, "R-1", "ready")
	e.nudge()
	eventually(t, "a whole list after kept_newer", func() bool { c, s := cloud.counts(); return c == 1 && s == 2 })
}

// Round 4 F3: only the code main_till_required is remembered, not any 403.
func TestOrderTrackingRemembersOnlyMainTillRequired(t *testing.T) {
	cloud := &changesCloud{snapStatus: http.StatusForbidden, snapBody: `{"error":{"code":"plan_required"}}`}
	e := startNow(t, cloud, func(d *sql.DB) { seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(0)) })
	e.nudge()
	eventually(t, "the refused list", func() bool { _, s := cloud.counts(); return s >= 1 })
	if err := pushOrderTrackingIfChanged(context.Background(), testCfg(e.url), e.db); err == nil {
		t.Fatal("a refused list reported no error")
	}
	if v, _, _ := data.NewSettingsRepo(e.db).Get(context.Background(), "cloudsync.order_tracking_refused"); v != "" {
		t.Errorf("a 403 plan_required remembered as %q, want nothing", v)
	}
}

// Round 4 F3: the refusal on the changes call is remembered as well as the
// one on the whole list.
func TestOrderTrackingRemembersMainTillRequiredOnChanges(t *testing.T) {
	cloud := &changesCloud{}
	e := startNow(t, cloud, func(d *sql.DB) { seedTrackedSale(t, d, "s1", "R-1", "preparing", nowISO(0)) })
	e.nudge()
	eventually(t, "the first list", func() bool { _, s := cloud.counts(); return s == 1 })
	cloud.mu.Lock()
	cloud.status, cloud.body = http.StatusForbidden, `{"error":{"code":"main_till_required"}}`
	cloud.mu.Unlock()
	setStatus(t, e.db, "R-1", "ready")
	e.nudge()
	eventually(t, "the changes call refused and remembered", func() bool {
		v, _, _ := data.NewSettingsRepo(e.db).Get(context.Background(), "cloudsync.order_tracking_refused")
		return v == "main_till_required"
	})
	if c, s := cloud.counts(); c == 0 || s != 1 {
		t.Errorf("changes %d, lists %d: want the refusal from the changes call, no second list", c, s)
	}
}
