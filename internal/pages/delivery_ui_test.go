package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
)

// ut-docs#7486 (T3 of epic #6988): the till's delivery strip, board and
// kitchen rows, rendered per state (ux.md section 3).

func newDeliveryUITestEnv(t *testing.T) *caEnv {
	t.Helper()
	e := newDeliveryEnv(t)
	registerDeliveryUI(e.mux, e.d)
	registerKitchenDisplay(e.mux, e.d)
	now := time.Now()
	deliveryUINow = func() time.Time { return now }
	t.Cleanup(func() { deliveryUINow = time.Now })
	e.checkedIn(now.Add(-time.Minute))
	return e
}

func (e *caEnv) checkedIn(at time.Time) {
	e.t.Helper()
	if err := e.d.Settings.Set(context.Background(), enroll.KeyLastCheckinAt, at.UTC().Format(time.RFC3339)); err != nil {
		e.t.Fatal(err)
	}
}

func (e *caEnv) get(path string, u auth.User) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(http.MethodGet, path, u, nil, htmx)
}

// cardHTML is the markup of one board card (or "" when absent).
func cardHTML(body, id string) string {
	i := strings.Index(body, `id="delivery-order-`+id+`"`)
	if i < 0 {
		return ""
	}
	rest := body[i:]
	if j := strings.Index(rest, "</article>"); j >= 0 {
		return rest[:j]
	}
	return rest
}

// columnHTML is the markup of one board column.
func columnHTML(body, col string) string {
	i := strings.Index(body, `data-col="`+col+`"`)
	if i < 0 {
		return ""
	}
	rest := body[i+1:]
	for _, end := range []string{`data-col="`, `class="delivery-ended"`} {
		if j := strings.Index(rest, end); j >= 0 {
			rest = rest[:j]
		}
	}
	return rest
}

func setStatusChanged(t *testing.T, e *caEnv, id string, at time.Time) {
	t.Helper()
	if _, err := e.d.Db.Exec(`UPDATE channel_orders SET status_changed_at=? WHERE id=?`, at.UTC().Format(time.RFC3339), id); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryBoard_ColumnsPerStateAndEndedList(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	nw := e.deliveryOrder("n1", "new", nil)
	acc := e.deliveryOrder("a1", "accepted", nil)
	prep := e.deliveryOrder("p1", "preparing", nil)
	rdy := e.deliveryOrder("r1", "ready", nil)
	col := e.deliveryOrder("c1", "collected", nil)
	oldCol := e.deliveryOrder("c2", "collected", nil)
	canc := e.deliveryOrder("x1", "cancelled", nil)
	rej := e.deliveryOrder("j1", "rejected", nil)
	setStatusChanged(t, e, col, time.Now().Add(-5*time.Minute))
	setStatusChanged(t, e, oldCol, time.Now().Add(-30*time.Minute))
	for _, id := range []string{canc, rej} {
		setStatusChanged(t, e, id, time.Now().Add(-10*time.Minute))
	}

	rec := e.get("/channel-orders?view=delivery", cashier)
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("a cashier opens the board: %d %.400s", rec.Code, body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	if !strings.Contains(body, `hx-history="false"`) {
		t.Fatal("the board must be kept out of the htmx history cache")
	}
	want := map[string][]string{"new": {nw}, "preparing": {acc, prep}, "ready": {rdy}, "collected": {col}}
	for c, ids := range want {
		h := columnHTML(body, c)
		for _, id := range ids {
			if !strings.Contains(h, `data-order-id="`+id+`"`) {
				t.Errorf("column %s lacks %s", c, id)
			}
		}
	}
	if strings.Contains(columnHTML(body, "collected"), oldCol) {
		t.Error("a collected order older than 20 min belongs to Ended")
	}
	ended := body[strings.Index(body, "delivery-ended-list"):]
	for _, id := range []string{oldCol, canc, rej} {
		if !strings.Contains(ended, `data-order-id="`+id+`"`) {
			t.Errorf("Ended lacks %s", id)
		}
	}
	// Accepted folds into Preparing with its own chip.
	if !strings.Contains(cardHTML(body, acc), "Accepted") || !strings.Contains(cardHTML(body, acc), "Start preparing") {
		t.Errorf("accepted card: %s", cardHTML(body, acc))
	}
	// A cashier cannot see Reports, so the "All orders" link is not offered.
	if strings.Contains(body, `data-testid="delivery-tab-all"`) {
		t.Error("All orders link shown to a cashier")
	}
	if rec := e.get("/channel-orders", cashier); rec.Code != http.StatusForbidden {
		t.Fatalf("the all-orders list keeps its Reports gate: %d", rec.Code)
	}
}

func TestDeliveryBoard_NewCardAcceptRejectAndNote(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	id := e.deliveryOrder("n1", "new", nil)
	body := e.get("/channel-orders?view=delivery", manager).Body.String()
	card := cardHTML(body, id)
	if !strings.Contains(card, "Accept, ready in 15 min") {
		t.Fatalf("accept button with the order's minutes: %s", card)
	}
	if !strings.Contains(card, `&#34;prep_minutes&#34;:15`) && !strings.Contains(card, `"prep_minutes":15`) {
		t.Fatalf("accept posts prep_minutes 15: %s", card)
	}
	var reasons []string
	for _, m := range regexp.MustCompile(`data-delivery-reason="([a-z_]+)"`).FindAllStringSubmatch(card, -1) {
		reasons = append(reasons, m[1])
	}
	if strings.Join(reasons, ",") != "busy,item_unavailable,closing_early,other" {
		t.Fatalf("reject reasons = %v (staff reasons only, never cloud-only ones)", reasons)
	}
	if !strings.Contains(card, "can&#39;t be undone") {
		t.Fatal("the reject panel says it is final")
	}
	// The note box comes before the items, is dir=auto and the order says it
	// is never accepted automatically.
	ni, li := strings.Index(card, `data-testid="delivery-note"`), strings.Index(card, `class="delivery-lines"`)
	if ni < 0 || li < 0 || ni > li {
		t.Fatalf("note box must precede the items: note=%d lines=%d", ni, li)
	}
	if !strings.Contains(card, `<p class="delivery-note-body" dir="auto">No nuts</p>`) || !strings.Contains(card, "Never accepted automatically") {
		t.Fatalf("note box: %s", card)
	}
	if !strings.Contains(card, `data-testid="delivery-has-note"`) {
		t.Fatal("Has note pill missing")
	}
	// The note is never in an attribute (title/aria-label) or a URL.
	for _, re := range []string{`title="[^"]*No nuts`, `aria-label="[^"]*No nuts`, `href="[^"]*No`} {
		if regexp.MustCompile(re).MatchString(body) {
			t.Fatalf("note leaked into %s", re)
		}
	}
	// Presets 15/20/30/45; 15 is pressed.
	if !strings.Contains(card, `aria-pressed="true" data-delivery-preset="15"`) || !strings.Contains(card, `data-delivery-preset="45"`) {
		t.Fatalf("presets: %s", card)
	}
	// No text field anywhere on the board (no on-screen keyboard).
	frag := e.get("/ui/delivery/board", manager).Body.String()
	if regexp.MustCompile(`<input(?: [^>]*)? type="(text|number)"|<textarea`).MatchString(frag) {
		t.Fatal("the board must not carry a text field")
	}
	if strings.Contains(frag, "autofocus") {
		t.Fatal("nothing steals focus on load")
	}
}

func TestDeliveryBoard_CountdownStates(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	now := deliveryUINow()
	at := func(d time.Duration) func(*data.ChannelOrderInput) {
		return func(in *data.ChannelOrderInput) { in.Delivery.AcceptBy = now.Add(d).UTC().Format(time.RFC3339) }
	}
	plenty := e.deliveryOrder("n1", "new", at(5*time.Minute))
	urgent := e.deliveryOrder("n2", "new", at(30*time.Second))
	up := e.deliveryOrder("n3", "new", at(-10*time.Second))
	none := e.deliveryOrder("n4", "new", func(in *data.ChannelOrderInput) { in.Delivery.AcceptBy = "" })
	body := e.get("/ui/delivery/board", manager).Body.String()

	if c := cardHTML(body, plenty); !strings.Contains(c, "04:59 left") && !strings.Contains(c, "05:00 left") || strings.Contains(c, "is-urgent") {
		t.Errorf("plenty of time: %s", c)
	}
	if c := cardHTML(body, urgent); !strings.Contains(c, "is-urgent") || !strings.Contains(c, "Less than a minute left") || strings.Contains(c, "data-countdown-urgent hidden") {
		t.Errorf("under a minute: urgent text + icon: %s", c)
	}
	c := cardHTML(body, up)
	if !strings.Contains(c, "Time is up") || !strings.Contains(c, `data-delivery-action="accept"`) {
		t.Errorf("time is up, Accept stays: %s", c)
	}
	if c := cardHTML(body, none); !strings.Contains(c, "Accept as soon as you can") || strings.Contains(c, "data-accept-by-ms") {
		t.Errorf("no deadline: %s", c)
	}
	if !strings.Contains(body, `data-server-now-ms="`+ms(now.UnixMilli())+`"`) {
		t.Fatal("the board carries the server's now for the client countdown")
	}
	if !strings.Contains(body, `hx-trigger="every 5s,`) {
		t.Fatal("the board polls every 5 s while an order waits")
	}
}

func ms(n int64) string { return strconv.FormatInt(n, 10) }

func TestDeliveryBoard_WrongTillClockShowsTheCloudDeadline(t *testing.T) {
	// The page is built on the till's clock but the countdown the browser
	// draws comes from accept_by and the server's now in the payload; with the
	// till 30 min fast the payload still carries the cloud's accept_by as
	// given (the client test, e2e/unit/delivery-countdown_test.js, proves the
	// arithmetic against a skewed browser clock).
	e := newDeliveryUITestEnv(t)
	acceptBy := time.Now().Add(3 * time.Minute).UTC().Truncate(time.Second)
	id := e.deliveryOrder("n1", "new", func(in *data.ChannelOrderInput) { in.Delivery.AcceptBy = acceptBy.Format(time.RFC3339) })
	skewed := time.Now().Add(30 * time.Minute)
	deliveryUINow = func() time.Time { return skewed }
	body := e.get("/ui/delivery/board", manager).Body.String()
	if !strings.Contains(cardHTML(body, id), `data-accept-by-ms="`+ms(acceptBy.UnixMilli())+`"`) {
		t.Fatalf("accept_by must be passed as given: %s", cardHTML(body, id))
	}
	if !strings.Contains(body, `data-server-now-ms="`+ms(skewed.UnixMilli())+`"`) {
		t.Fatal("server now missing")
	}
}

func TestDeliveryBoard_PickupCodeScheduledAndReadyBy(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	rdy := e.deliveryOrder("r1", "ready", func(in *data.ChannelOrderInput) { in.Delivery.PickupCode = "A7" })
	later := time.Now().Add(3 * time.Hour)
	sched := e.deliveryOrder("s1", "accepted", func(in *data.ChannelOrderInput) {
		in.Delivery.ScheduledStartAt = later.UTC().Format(time.RFC3339)
	})
	acc := e.deliveryOrder("a1", "accepted", nil)
	setStatusChanged(t, e, acc, time.Now())
	body := e.get("/ui/delivery/board", manager).Body.String()
	if c := cardHTML(body, rdy); !strings.Contains(c, `<strong class="delivery-pickup-code" dir="ltr">A7</strong>`) || !strings.Contains(c, "Handed over") {
		t.Errorf("ready card: %s", c)
	}
	c := cardHTML(body, sched)
	if !strings.Contains(c, "Starts at") || strings.Contains(c, `data-delivery-action="preparing"`) {
		t.Errorf("scheduled, not due: Starts at and no Start preparing: %s", c)
	}
	if c := cardHTML(body, acc); !strings.Contains(c, "Ready by") {
		t.Errorf("accepted card shows Ready by: %s", c)
	}
}

func TestDeliveryBoard_NoteErasedOnNextPoll(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	id := e.deliveryOrder("p1", "preparing", nil)
	if b := e.get("/ui/delivery/board", manager).Body.String(); !strings.Contains(cardHTML(b, id), "No nuts") {
		t.Fatal("note shown while kept")
	}
	if _, err := e.d.Db.Exec(`UPDATE channel_orders SET note='', note_erased_at=?, note_erased_by='job_cap' WHERE id=?`, time.Now().UTC().Format(time.RFC3339), id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Db.Exec(`UPDATE channel_order_lines SET note=''`); err != nil {
		t.Fatal(err)
	}
	c := cardHTML(e.get("/ui/delivery/board", manager).Body.String(), id)
	if strings.Contains(c, "No nuts") || strings.Contains(c, `data-testid="delivery-note"`) || !strings.Contains(c, "Note deleted after 24 h") {
		t.Fatalf("erased note: %s", c)
	}
	// Erased by another rule: no retention figure is claimed.
	if _, err := e.d.Db.Exec(`UPDATE channel_orders SET note_erased_by='redact' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if c := cardHTML(e.get("/ui/delivery/board", manager).Body.String(), id); !strings.Contains(c, "Note deleted.") {
		t.Fatalf("erased by redact: %s", c)
	}
}

func TestDeliveryBoard_SecondaryTillIsReadOnly(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	id := e.deliveryOrder("n1", "new", nil)
	if _, err := e.d.Db.Exec(`INSERT INTO settings(key,value) VALUES('sync.primary_url','http://main.local:8080')`); err != nil {
		t.Fatal(err)
	}
	body := e.get("/ui/delivery/board", manager).Body.String()
	c := cardHTML(body, id)
	if strings.Contains(c, "hx-post") || !strings.Contains(c, "Answer delivery orders on the main till.") {
		t.Fatalf("secondary card: %s", c)
	}
	rec := e.do(http.MethodPost, "/ui/delivery/orders/"+id+"/actions", manager, url.Values{"action": {"accept"}}, htmx)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "main till") {
		t.Fatalf("tap on a secondary: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDeliveryBoard_BlockedOfflineSendingRefusedLateCancel(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	sending := e.deliveryOrder("n1", "new", nil)
	stale := e.deliveryOrder("n2", "new", nil)
	refused := e.deliveryOrder("n3", "new", nil)
	late := e.deliveryOrder("x1", "cancelled", func(in *data.ChannelOrderInput) {})
	if _, err := e.d.Db.Exec(`UPDATE channel_orders SET late_cancel=1, status_changed_at=? WHERE id=?`, time.Now().UTC().Format(time.RFC3339), late); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{sending, stale, refused} {
		if rec := e.do(http.MethodPost, "/ui/delivery/orders/"+id+"/actions", manager, url.Values{"action": {"accept"}, "prep_minutes": {"20"}}, htmx); rec.Code != 200 {
			t.Fatalf("accept: %d %s", rec.Code, rec.Body.String())
		}
	}
	if _, err := e.d.Db.Exec(`UPDATE channel_order_actions SET created_at=? WHERE order_id=?`, time.Now().Add(-2*time.Minute).UTC().Format(time.RFC3339), stale); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Db.Exec(`UPDATE channel_order_actions SET state='refused', result_code='window_expired' WHERE order_id=?`, refused); err != nil {
		t.Fatal(err)
	}
	body := e.get("/ui/delivery/board", manager).Body.String()
	if c := cardHTML(body, sending); !strings.Contains(c, "Sending…") || strings.Contains(c, "not answering") {
		t.Errorf("sending: %s", c)
	}
	if c := cardHTML(body, stale); !strings.Contains(c, "The platform is not answering.") || !strings.Contains(c, "Contact the platform") {
		t.Errorf("not answering after 60 s: %s", c)
	}
	if c := cardHTML(body, refused); !strings.Contains(c, "Not accepted by the platform") || !strings.Contains(c, "no longer accepts") || !strings.Contains(c, `data-delivery-action="retry"`) {
		t.Errorf("refused: %s", c)
	}
	if !strings.Contains(body, "The platform cancelled this after you accepted.") {
		t.Error("late cancel line missing")
	}
	if strings.Contains(body, `data-testid="delivery-offline"`) {
		t.Error("a till that checked in a minute ago is not offline")
	}

	// Silent for 11 minutes: the offline banner (buttons stay).
	e.checkedIn(time.Now().Add(-11 * time.Minute))
	body = e.get("/ui/delivery/board", manager).Body.String()
	if !strings.Contains(body, `data-testid="delivery-offline"`) || !strings.Contains(body, "The platform can expire an order while offline.") {
		t.Fatal("offline banner missing")
	}

	// Blocked actions: every button gone, the reason said.
	if _, err := data.NewChannelOrderActionsRepo(e.d.Db).BlockPending(context.Background(), "main_till_required"); err != nil {
		t.Fatal(err)
	}
	body = e.get("/ui/delivery/board", manager).Body.String()
	if strings.Contains(body, `data-delivery-action="accept"`) || !strings.Contains(body, `data-testid="delivery-blocked"`) {
		t.Fatalf("blocked board: %.3000s", body)
	}
}

func TestDeliveryBoard_ContractStateWritebackAndExpiredByPlatform(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	pend := e.deliveryOrder("a1", "accepted", nil)
	failed := e.deliveryOrder("a2", "accepted", nil)
	exp := e.deliveryOrder("n1", "new", nil)
	deliveryContractStateOf = func(o data.ChannelOrder) deliveryContractState {
		switch o.ID {
		case pend:
			return deliveryContractState{Writeback: "pending"}
		case failed:
			return deliveryContractState{Writeback: "failed"}
		case exp:
			return deliveryContractState{ExpiredByPlatform: true}
		}
		return deliveryContractState{}
	}
	t.Cleanup(func() {
		deliveryContractStateOf = func(data.ChannelOrder) deliveryContractState { return deliveryContractState{} }
	})
	body := e.get("/ui/delivery/board", manager).Body.String()
	if c := cardHTML(body, pend); !strings.Contains(c, "Sending…") {
		t.Errorf("writeback pending: %s", c)
	}
	if c := cardHTML(body, failed); !strings.Contains(c, "Needs attention") {
		t.Errorf("writeback failed: %s", c)
	}
	if strings.Contains(columnHTML(body, "new"), exp) {
		t.Fatal("an order the platform expired leaves New")
	}
	ended := body[strings.Index(body, "delivery-ended-list"):]
	if !strings.Contains(ended, exp) || !strings.Contains(ended, "Expired: handled by the platform") {
		t.Fatalf("expired by platform in Ended: %s", ended)
	}
}

func TestDeliveryUIAction_QueuesAndTriggersRefresh(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	id := e.deliveryOrder("n1", "new", nil)
	rec := e.do(http.MethodPost, "/ui/delivery/orders/"+id+"/actions", cashier, url.Values{"action": {"reject"}, "reason": {"busy"}}, htmx)
	if rec.Code != 200 || rec.Header().Get("HX-Trigger") != "delivery-changed" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
	if n := e.count(`SELECT COUNT(*) FROM channel_order_actions WHERE order_id=? AND action='reject' AND reject_reason='busy' AND state='pending'`, id); n != 1 {
		t.Fatalf("outbox rows = %d", n)
	}
	// A cloud-only reason is refused like any bad shape.
	id2 := e.deliveryOrder("n2", "new", nil)
	rec = e.do(http.MethodPost, "/ui/delivery/orders/"+id2+"/actions", cashier, url.Values{"action": {"reject"}, "reason": {"deadline_expired"}}, htmx)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `role="alert"`) {
		t.Fatalf("cloud-only reason: %d %s", rec.Code, rec.Body.String())
	}
	// A step the order cannot take: 409 with words, an HTML fragment htmx swaps.
	rdy := e.deliveryOrder("r1", "ready", nil)
	rec = e.do(http.MethodPost, "/ui/delivery/orders/"+rdy+"/actions", cashier, url.Values{"action": {"accept"}}, htmx)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "This order already moved on.") || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("invalid transition: %d %s", rec.Code, rec.Body.String())
	}
	// Cross-site: refused, nothing queued.
	req := httptest.NewRequest(http.MethodPost, "/ui/delivery/orders/"+id2+"/actions", strings.NewReader("action=accept"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rr := httptest.NewRecorder()
	e.mux.ServeHTTP(rr, auth.WithUser(req, manager))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("cross-site: %d", rr.Code)
	}
	if n := e.count(`SELECT COUNT(*) FROM channel_order_actions WHERE order_id=?`, id2); n != 0 {
		t.Fatalf("rows = %d", n)
	}
}

func TestDeliveryStrip_States(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	// Nothing at all: an empty root that polls slowly.
	rec := e.get("/ui/delivery/strip", cashier)
	body := rec.Body.String()
	if rec.Code != 200 || strings.Contains(body, `data-testid="delivery-strip"`) || !strings.Contains(body, `hx-trigger="every 30s,`) {
		t.Fatalf("empty strip: %d %s", rec.Code, body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("strip must be no-store")
	}

	id := e.deliveryOrder("n1", "new", nil)
	body = e.get("/ui/delivery/strip", cashier).Body.String()
	for _, want := range []string{`data-testid="delivery-strip"`, "New delivery order", "#n1", `hx-trigger="every 5s,`,
		`data-testid="delivery-strip-has-note"`, `href="/channel-orders?view=delivery#delivery-order-` + id + `"`, "Mute"} {
		if !strings.Contains(body, want) {
			t.Fatalf("strip lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, "No nuts") {
		t.Fatal("the strip never shows note text")
	}
	if strings.Contains(body, "aria-live") {
		t.Fatal("the re-rendered strip is not itself a live region (delivery.js announces thresholds)")
	}
	e.deliveryOrder("n2", "new", nil)
	if body = e.get("/ui/delivery/strip", cashier).Body.String(); !strings.Contains(body, "2 delivery orders waiting") {
		t.Fatalf("two waiting: %s", body)
	}

	// Sound off on this till: no Mute button, data-sound off.
	if err := e.d.Settings.Set(context.Background(), deliverySoundKey, "off"); err != nil {
		t.Fatal(err)
	}
	if body = e.get("/ui/delivery/strip", cashier).Body.String(); strings.Contains(body, "data-delivery-mute") || !strings.Contains(body, `data-sound="off"`) {
		t.Fatalf("sound off: %s", body)
	}
}

func TestDeliveryStrip_SilentTillShowsEvenWithNoOrderWaiting(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	e.deliveryOrder("c1", "collected", nil)
	if body := e.get("/ui/delivery/strip", manager).Body.String(); strings.Contains(body, `data-testid="delivery-strip"`) {
		t.Fatalf("a till that checked in is quiet: %s", body)
	}
	e.checkedIn(time.Now().Add(-15 * time.Minute))
	body := e.get("/ui/delivery/strip", manager).Body.String()
	if !strings.Contains(body, `data-testid="delivery-strip-silent"`) || !strings.Contains(body, "Last heard from the platform") {
		t.Fatalf("silent strip: %s", body)
	}
}

func TestDeliveryStrip_TillWithoutDeliveryNeverShowsSilent(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	e.checkedIn(time.Now().Add(-3 * time.Hour))
	if body := e.get("/ui/delivery/strip", manager).Body.String(); strings.Contains(body, `data-testid="delivery-strip"`) {
		t.Fatalf("no delivery orders ever: no strip: %s", body)
	}
}

func TestDeliveryUI_NoteNeverInTheLog(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	buf := captureLog(t)
	id := e.deliveryOrder("n1", "new", nil)
	e.get("/ui/delivery/strip", manager)
	e.get("/ui/delivery/board", manager)
	e.get("/channel-orders?view=delivery", manager)
	e.do(http.MethodPost, "/ui/delivery/orders/"+id+"/actions", manager, url.Values{"action": {"accept"}}, htmx)
	e.do(http.MethodPost, "/ui/delivery/orders/"+id+"/actions", manager, url.Values{"action": {"bogus"}}, htmx)
	if strings.Contains(buf.String(), "No nuts") {
		t.Fatalf("note text logged: %s", buf.String())
	}
}

func TestDeliveryKDS_AcceptedOrdersOnlyWithKitchenButtons(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	st, err := data.NewPOSRepo(e.d.Db).CreateKitchenStation(context.Background(), "Grill", "display", "")
	if err != nil {
		t.Fatal(err)
	}
	nw := e.deliveryOrder("n1", "new", nil)
	acc := e.deliveryOrder("a1", "accepted", nil)
	rdy := e.deliveryOrder("r1", "ready", nil)
	rec := e.get("/ui/kitchen-display/"+st, manager)
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, body)
	}
	if strings.Contains(body, `data-order-id="`+nw+`"`) {
		t.Fatal("a new order never reaches the kitchen screen")
	}
	if !strings.Contains(body, `id="delivery-row-`+acc+`"`) || !strings.Contains(body, `id="delivery-row-`+rdy+`"`) {
		t.Fatalf("kitchen rows: %s", body)
	}
	row := body[strings.Index(body, `id="delivery-row-`+acc+`"`):]
	row = row[:strings.Index(row, "</tr>")]
	if !strings.Contains(row, "Start preparing") || !strings.Contains(row, "Order ready") || strings.Contains(row, `data-delivery-action="accept"`) {
		t.Fatalf("kitchen row buttons: %s", row)
	}
	if !strings.Contains(row, "No nuts") {
		t.Fatal("the kitchen needs the note")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("rows with notes are no-store")
	}
	if !strings.Contains(body, "delivery-changed from:body") {
		t.Fatal("the kitchen list refreshes after a delivery tap")
	}
}

func TestDeliveryUI_SwitchOnlyWithDeliveryOrders(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	if body := e.get("/channel-orders", manager).Body.String(); strings.Contains(body, `data-testid="delivery-tab-delivery"`) {
		t.Fatal("no delivery orders: the page is exactly today's")
	}
	e.deliveryOrder("n1", "new", nil)
	body := e.get("/channel-orders", manager).Body.String()
	if !strings.Contains(body, `data-testid="delivery-tab-delivery"`) || !strings.Contains(body, `data-testid="delivery-tab-all"`) {
		t.Fatalf("switch missing: %.2000s", body)
	}
}

func TestDeliveryUI_EmptyBoard(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	if body := e.get("/ui/delivery/board", manager).Body.String(); !strings.Contains(body, `data-testid="delivery-board-empty"`) {
		t.Fatalf("empty board: %s", body)
	}
}

// The strip mount lives in base.html after #notices-strip; the self-order
// kiosk's customer pages are standalone documents that never include it.
func TestDeliveryStrip_MountInLayoutNeverOnSelfOrderPages(t *testing.T) {
	chdirRoot(t)
	base, err := os.ReadFile("web/ui/layouts/base.html")
	if err != nil {
		t.Fatal(err)
	}
	b := string(base)
	ni, di := strings.Index(b, `id="notices-strip"`), strings.Index(b, `id="delivery-strip"`)
	if ni < 0 || di < ni {
		t.Fatal("#delivery-strip must follow #notices-strip in base.html")
	}
	for _, p := range []string{"web/ui/pages/self_order.html", "web/ui/pages/self_order_shop.html"} {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		if strings.Contains(s, "delivery-strip") || strings.Contains(s, "delivery.js") || strings.Contains(s, `template "base"`) {
			t.Fatalf("%s must not carry the delivery strip", p)
		}
	}
}
