package pages

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// countingTransport counts the requests that really leave the till.
type countingTransport struct{ n atomic.Int64 }

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return http.DefaultTransport.RoundTrip(r)
}

func countingClient(timeout time.Duration) (*http.Client, *countingTransport) {
	ct := &countingTransport{}
	return &http.Client{Timeout: timeout, Transport: ct}, ct
}

// testAskGate is the production gate with the link chip pinned to "not gone":
// a test till has no link, which the chip would read as gone.
func testAskGate(d *common.Deps) *orderNoAskGate {
	g := newOrderNoAskGate(d)
	g.gone = func(context.Context) bool { return false }
	return g
}

// closeMainDay archives an end-of-day close on the main till (the point where
// the shared sequence may switch on, ADR-0259 Q4).
func closeMainDay(t *testing.T, mdp *common.Deps, daysAgo int) {
	t.Helper()
	at := time.Now().AddDate(0, 0, -daysAgo)
	ok, err := data.NewPOSRepo(mdp.Db).ArchiveReport(context.Background(), "eod", "close-"+at.Format("20060102"), []byte(`{}`), "", "", at)
	if err != nil || !ok {
		t.Fatalf("archive close: ok=%v err=%v", ok, err)
	}
}

// ADR-0259: an additional till asks the main till for its order number.
func TestRemoteOrderNoAsk_MainIssuesRetryIsStableOfflineIsLetter(t *testing.T) {
	ctx := context.Background()
	mux, mdp := newSyncSalesTestDeps(t)
	registerSyncOrderNo(mux, mdp)
	tills := data.NewTillsRepo(mdp.Db)
	id, err := tills.InsertTill(ctx, "Replica 1", hashBearer("token-abc"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	rdp := newRecordsReplicaDeps(t)
	recordsPointAt(t, rdp, srv.URL)
	client, dials := countingClient(2 * time.Second)
	gate := testAskGate(rdp)

	// Not every till reports the capability yet: the replica keeps its block.
	if mode, no := remoteOrderNoAsk(ctx, rdp, client, gate, "sale-1", ""); mode != data.OrderNoLegacy || no != "" {
		t.Fatalf("before the capability: mode %v no %q, want legacy", mode, no)
	}
	if err := tills.RecordTillCapabilities(ctx, id, []string{data.OrderNoLocationCap}, time.Now()); err != nil {
		t.Fatal(err)
	}
	// The sequence starts at the main till's day close, never mid-day.
	closeMainDay(t, mdp, 1)
	mode, no := remoteOrderNoAsk(ctx, rdp, client, gate, "sale-1", "")
	if mode != data.OrderNoRemote || no != "1" {
		t.Fatalf("mode %v no %q, want remote 1", mode, no)
	}
	if _, again := remoteOrderNoAsk(ctx, rdp, client, gate, "sale-1", ""); again != "1" {
		t.Fatalf("a retry of the same sale gave %q, want 1", again)
	}
	if _, next := remoteOrderNoAsk(ctx, rdp, client, gate, "sale-2", ""); next != "2" {
		t.Fatalf("next sale gave %q, want 2", next)
	}
	// Main gone: the till continues with its letter, never waits.
	srv.Close()
	start := time.Now()
	if mode, _ := remoteOrderNoAsk(ctx, rdp, client, gate, "sale-3", ""); mode != data.OrderNoOffline {
		t.Fatalf("offline mode = %v, want letter numbers", mode)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("the offline answer must not wait for the full client timeout")
	}
	// The failed ask is remembered: the next sale does not dial again.
	before := dials.n.Load()
	if mode, _ := remoteOrderNoAsk(ctx, rdp, client, gate, "sale-4", ""); mode != data.OrderNoOffline {
		t.Fatalf("second offline mode = %v, want letter numbers", mode)
	}
	if got := dials.n.Load(); got != before {
		t.Fatalf("the second offline sale dialled the main till (%d -> %d requests)", before, got)
	}
}

// ADR-0259 D3/D4/D5: the main till's own sales and an additional till's asks
// draw from one ascending sequence; a reply lost after the main till issued
// costs that number (never reused) and never fails the sale.
func TestRemoteOrderNoAsk_SharedSequenceAcrossTillsAndLostReply(t *testing.T) {
	ctx := context.Background()
	mux, mdp := newSyncSalesTestDeps(t)
	registerSyncOrderNo(mux, mdp)
	tills := data.NewTillsRepo(mdp.Db)
	id, err := tills.InsertTill(ctx, "Replica 1", hashBearer("token-abc"))
	if err != nil {
		t.Fatal(err)
	}
	if err := tills.RecordTillCapabilities(ctx, id, []string{data.OrderNoLocationCap}, time.Now()); err != nil {
		t.Fatal(err)
	}
	closeMainDay(t, mdp, 1)

	// lost: the main till still issues, but its reply never reaches the replica.
	var lost atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !lost.Load() {
			mux.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(httptest.NewRecorder(), r)
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)

	rdp := newRecordsReplicaDeps(t)
	recordsPointAt(t, rdp, srv.URL)
	if err := rdp.Settings.Set(ctx, orderNoTimeoutKey, "200"); err != nil {
		t.Fatal(err)
	}
	gate := testAskGate(rdp)
	client := &http.Client{Timeout: 5 * time.Second}
	main := data.NewPOSRepo(mdp.Db)

	mainOwn := func(sale, want string) {
		t.Helper()
		if no, err := main.AllocateOrderNo(ctx, nil, sale, "", data.OrderNoLegacy, ""); err != nil || no != want {
			t.Fatalf("main sale %s = %q, %v, want %q", sale, no, err, want)
		}
	}
	ask := func(sale string) (data.OrderNoMode, string) {
		return remoteOrderNoAsk(ctx, rdp, client, gate, sale, "")
	}

	// One ascending sequence across both tills.
	mainOwn("main-1", "1")
	if mode, no := ask("r-1"); mode != data.OrderNoRemote || no != "2" {
		t.Fatalf("replica ask = %v %q, want remote 2", mode, no)
	}
	mainOwn("main-2", "3")

	// The reply is lost after the main till issued: a mode, never an error,
	// and within about the timeout.
	lost.Store(true)
	start := time.Now()
	if mode, _ := ask("r-lost"); mode != data.OrderNoOffline {
		t.Fatalf("lost reply: mode %v, want offline letter numbers", mode)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("lost reply took %v, want about the 200ms timeout", took)
	}
	// The forwarded request spent 4 on the main till: its own next sale gets 5.
	mainOwn("main-3", "5")
	// The number stays tied to the sale id.
	if no, err := main.IssueLocationDisplayNo(ctx, nil, "r-lost", ""); err != nil || no != "4" {
		t.Fatalf("lost sale's number = %q, %v, want 4 (spent, not reissued)", no, err)
	}

	// Back in contact: the replica asks again and 4 is not handed out twice.
	lost.Store(false)
	rdp.MarkMainContact(time.Now())
	if mode, no := ask("r-5"); mode != data.OrderNoRemote || no != "6" {
		t.Fatalf("after contact = %v %q, want remote 6", mode, no)
	}
}

// AC1/AC2 on the route: 409 until the main till's day close, then 200.
func TestOrderNoRoute_NotActiveUntilMainTillCloses(t *testing.T) {
	ctx := context.Background()
	mux, mdp := newSyncSalesTestDeps(t)
	registerSyncOrderNo(mux, mdp)
	tills := data.NewTillsRepo(mdp.Db)
	id, err := tills.InsertTill(ctx, "Replica 1", hashBearer("token-abc"))
	if err != nil {
		t.Fatal(err)
	}
	post := func(sale string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/sync/order-no", strings.NewReader(`{"sale_id":"`+sale+`"}`))
		req.Header.Set("Authorization", "Bearer token-abc")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	if c := post("s1"); c != http.StatusConflict {
		t.Fatalf("no capability: %d, want 409", c)
	}
	_ = tills.RecordTillCapabilities(ctx, id, []string{data.OrderNoLocationCap}, time.Now())
	if c := post("s2"); c != http.StatusConflict {
		t.Fatalf("capability arrived mid-day: %d, want 409 until the close", c)
	}
	closeMainDay(t, mdp, 1)
	if c := post("s3"); c != http.StatusOK {
		t.Fatalf("after the close: %d, want 200", c)
	}
}

// remoteRig is a main till that already issues (capable till, a close) and an
// additional till pointing at it through a hit-counting, switchable front.
type remoteRig struct {
	rdp  *common.Deps
	hits atomic.Int64
	down atomic.Bool
	srv  *httptest.Server
}

func newRemoteRig(t *testing.T) *remoteRig {
	t.Helper()
	ctx := context.Background()
	mux, mdp := newSyncSalesTestDeps(t)
	registerSyncOrderNo(mux, mdp)
	id, err := data.NewTillsRepo(mdp.Db).InsertTill(ctx, "Replica 1", hashBearer("token-abc"))
	if err != nil {
		t.Fatal(err)
	}
	_ = data.NewTillsRepo(mdp.Db).RecordTillCapabilities(ctx, id, []string{data.OrderNoLocationCap}, time.Now())
	closeMainDay(t, mdp, 1)
	g := &remoteRig{}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.hits.Add(1)
		if g.down.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(g.srv.Close)
	g.rdp = recordsPointAt(t, newRecordsReplicaDeps(t), g.srv.URL)
	return g
}

// AC8: a main till known to be gone is not asked and not waited for.
func TestRemoteOrderNoAsk_SkipsWhileMainTillGone(t *testing.T) {
	ctx := context.Background()
	g := newRemoteRig(t)
	gate := testAskGate(g.rdp)
	gate.gone = func(context.Context) bool { return true }
	client := &http.Client{Timeout: 2 * time.Second}

	start := time.Now()
	if mode, _ := remoteOrderNoAsk(ctx, g.rdp, client, gate, "s1", ""); mode != data.OrderNoLegacy {
		t.Fatalf("flag unset: mode %v, want legacy", mode)
	}
	if err := g.rdp.Settings.Set(ctx, orderNoActiveKey, "1"); err != nil {
		t.Fatal(err)
	}
	if mode, _ := remoteOrderNoAsk(ctx, g.rdp, client, gate, "s2", ""); mode != data.OrderNoOffline {
		t.Fatalf("flag 1: mode %v, want offline letter", mode)
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("skipped asks took %v, want well under 100ms", time.Since(start))
	}
	if g.hits.Load() != 0 {
		t.Fatalf("main till was asked %d times while gone, want 0", g.hits.Load())
	}
}

// AC9: a black-hole main costs one timeout, not one per sale.
func TestRemoteOrderNoAsk_NoSecondWaitAfterTimeout(t *testing.T) {
	ctx := context.Background()
	var hits atomic.Int64
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	rdp := recordsPointAt(t, newRecordsReplicaDeps(t), srv.URL)
	if err := rdp.Settings.Set(ctx, orderNoTimeoutKey, "200"); err != nil {
		t.Fatal(err)
	}
	gate := testAskGate(rdp)
	client := &http.Client{Timeout: 5 * time.Second}

	if mode, _ := remoteOrderNoAsk(ctx, rdp, client, gate, "s1", ""); mode != data.OrderNoLegacy {
		t.Fatalf("first ask: mode %v, want legacy", mode)
	}
	start := time.Now()
	remoteOrderNoAsk(ctx, rdp, client, gate, "s2", "")
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("second sale waited %v, want an immediate answer", time.Since(start))
	}
	if hits.Load() != 1 {
		t.Fatalf("server saw %d asks, want 1", hits.Load())
	}
}

// AC10 (and D5): any contact clears "known down"; the next sale asks again.
func TestRemoteOrderNoAsk_AsksAgainAfterContact(t *testing.T) {
	ctx := context.Background()
	g := newRemoteRig(t)
	gate := testAskGate(g.rdp)
	client := &http.Client{Timeout: 2 * time.Second}

	g.down.Store(true)
	remoteOrderNoAsk(ctx, g.rdp, client, gate, "s1", "")
	remoteOrderNoAsk(ctx, g.rdp, client, gate, "s2", "")
	if g.hits.Load() != 1 {
		t.Fatalf("hits while down = %d, want 1 (second skipped)", g.hits.Load())
	}
	g.down.Store(false)
	g.rdp.MarkMainContact(time.Now())
	mode, no := remoteOrderNoAsk(ctx, g.rdp, client, gate, "s3", "")
	if mode != data.OrderNoRemote || no != "1" {
		t.Fatalf("after contact: mode %v no %q, want remote 1", mode, no)
	}
}

// AC11: at most one Redial per 5 s, however many asks are skipped.
func TestRemoteOrderNoAsk_RedialAtMostEvery5s(t *testing.T) {
	ctx := context.Background()
	g := newRemoteRig(t)
	gate := testAskGate(g.rdp)
	now := time.Now()
	gate.now = func() time.Time { return now }
	gate.gone = func(context.Context) bool { return true }
	var redials int
	gate.redial = func() { redials++ }
	client := &http.Client{Timeout: 2 * time.Second}

	start := now
	for _, off := range []time.Duration{0, 2 * time.Second, 4 * time.Second} {
		now = start.Add(off)
		remoteOrderNoAsk(ctx, g.rdp, client, gate, "s", "")
	}
	if redials != 1 {
		t.Fatalf("redials in 5s = %d, want 1", redials)
	}
	now = start.Add(5 * time.Second)
	remoteOrderNoAsk(ctx, g.rdp, client, gate, "s", "")
	if redials != 2 {
		t.Fatalf("redials after 5s = %d, want 2", redials)
	}
	if g.hits.Load() != 0 {
		t.Fatalf("asked %d times while gone, want 0", g.hits.Load())
	}
}

// AC12: no bearer (rejoin) keeps today's behaviour: legacy block, no ask, no redial.
func TestRemoteOrderNoAsk_RejoinNeverAsksNorRedials(t *testing.T) {
	ctx := context.Background()
	g := newRemoteRig(t)
	if err := g.rdp.Settings.Set(ctx, "sync.bearer", ""); err != nil {
		t.Fatal(err)
	}
	gate := testAskGate(g.rdp)
	gate.gone = func(context.Context) bool { return true }
	redials := 0
	gate.redial = func() { redials++ }
	client := &http.Client{Timeout: 2 * time.Second}
	if mode, no := remoteOrderNoAsk(ctx, g.rdp, client, gate, "s1", ""); mode != data.OrderNoLegacy || no != "" {
		t.Fatalf("rejoin: mode %v no %q, want legacy", mode, no)
	}
	if redials != 0 || g.hits.Load() != 0 {
		t.Fatalf("rejoin redials=%d hits=%d, want 0 and 0", redials, g.hits.Load())
	}
}

// Found 3: a working order-number answer counts as contact with the main till.
func TestRemoteOrderNoAsk_SuccessMarksMainContact(t *testing.T) {
	ctx := context.Background()
	g := newRemoteRig(t)
	gate := testAskGate(g.rdp)
	if !g.rdp.MainContact().IsZero() {
		t.Fatal("contact must start zero")
	}
	client := &http.Client{Timeout: 2 * time.Second}
	if mode, _ := remoteOrderNoAsk(ctx, g.rdp, client, gate, "s1", ""); mode != data.OrderNoRemote {
		t.Fatalf("mode %v, want remote", mode)
	}
	if g.rdp.MainContact().IsZero() {
		t.Fatal("a 200 answer must mark main-till contact")
	}
}

// Found 2: a ping without the capability header clears what was stored, so a
// rolled-back till stops counting as capable; an oversized header is ignored.
func TestSyncPing_NoCapabilityHeaderClearsCaps(t *testing.T) {
	ctx := context.Background()
	mux, mdp := newSyncSalesTestDeps(t)
	registerSyncAPI(mux, mdp)
	tills := data.NewTillsRepo(mdp.Db)
	id, err := tills.InsertTill(ctx, "Replica 1", hashBearer("token-abc"))
	if err != nil {
		t.Fatal(err)
	}
	ping := func(header string, set bool) {
		req := httptest.NewRequest(http.MethodGet, "/api/sync/ping", nil)
		req.Header.Set("Authorization", "Bearer token-abc")
		if set {
			req.Header.Set(orderNoCapsHeader, header)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			body, _ := io.ReadAll(rec.Body)
			t.Fatalf("ping = %d %s", rec.Code, body)
		}
	}
	caps := func() string {
		var c string
		if err := mdp.Db.QueryRowContext(ctx, `SELECT caps FROM till_capabilities WHERE till_id = ?`, id).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	ping(data.OrderNoLocationCap, true)
	if caps() != data.OrderNoLocationCap {
		t.Fatalf("caps = %q after a capable ping", caps())
	}
	ping(strings.Repeat("x ", 17), true)
	if caps() != data.OrderNoLocationCap {
		t.Fatalf("an oversized header changed caps to %q", caps())
	}
	ping("", false)
	if caps() != "" {
		t.Fatalf("caps = %q after a ping with no header, want empty", caps())
	}
}

// ut-docs#8210: the 200 reply carries the till number the main till granted
// an additional till whose receipt prefix has none; a numbered till gets none.
func TestSyncOrderNo_ReplyCarriesTillNo(t *testing.T) {
	ctx := context.Background()
	mux, mdp := newSyncSalesTestDeps(t)
	registerSyncOrderNo(mux, mdp)
	tills := data.NewTillsRepo(mdp.Db)
	mID, err := tills.InsertTill(ctx, "Replacement", hashBearer("token-m"))
	if err != nil {
		t.Fatal(err)
	}
	nID, err := tills.InsertTill(ctx, "Numbered", hashBearer("token-n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mdp.Db.ExecContext(ctx, `UPDATE tills SET receipt_prefix = 'M1a2b3c4d-' WHERE id = ?`, mID); err != nil {
		t.Fatal(err)
	}
	if _, err := mdp.Db.ExecContext(ctx, `UPDATE tills SET receipt_prefix = 'T3-' WHERE id = ?`, nID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{mID, nID} {
		_ = tills.RecordTillCapabilities(ctx, id, []string{data.OrderNoLocationCap}, time.Now())
	}
	closeMainDay(t, mdp, 1)
	post := func(token string) map[string]any {
		req := httptest.NewRequest(http.MethodPost, "/api/sync/order-no", strings.NewReader(`{"sale_id":"s-`+token+`"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", token, rec.Code, rec.Body)
		}
		var out struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Data
	}
	m := post("token-m")
	if n, _ := m["till_no"].(float64); n < 2 {
		t.Fatalf("M- till reply %v: want till_no >= 2", m)
	}
	if again := post("token-m"); again["till_no"] != m["till_no"] {
		t.Fatalf("second ask %v, first %v: want the same number", again, m)
	}
	if n := post("token-n"); n["till_no"] != nil {
		t.Fatalf("numbered till reply %v: want no till_no", n)
	}
}

func TestRemoteOrderNoAsk_StoresTillNo(t *testing.T) {
	ctx := context.Background()
	rdp := newRecordsReplicaDeps(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"display_no":"7","till_no":6},"error":null}`)
	}))
	t.Cleanup(srv.Close)
	recordsPointAt(t, rdp, srv.URL)
	client, _ := countingClient(2 * time.Second)
	mode, no := remoteOrderNoAsk(ctx, rdp, client, testAskGate(rdp), "sale-1", "")
	if mode != data.OrderNoRemote || no != "7" {
		t.Fatalf("mode %v no %q", mode, no)
	}
	if v, _, _ := rdp.Settings.Get(ctx, data.OrderNoTillNoKey); v != "6" {
		t.Fatalf("stored till no %q, want 6", v)
	}
	if !strings.HasPrefix(data.OrderNoTillNoKey, "sync.") {
		t.Fatal("the key must be in the per-till sync. family (never admin-synced)")
	}
}
