package unsignedsales

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/testsupport"
)

func sampleRows() []data.UnsignedSaleRow {
	return []data.UnsignedSaleRow{
		{SaleID: "s1", ReceiptNo: "R-1", SoldAt: "2026-06-15T09:00:00Z", Total: money.FromMinor(1250), Currency: "EUR", ReasonCode: "backend", Reason: "signer did not answer", OutageID: "o1"},
		{SaleID: "s2", ReceiptNo: "+1", SoldAt: "2026-06-15T10:00:00Z", Total: money.FromMinor(-50), Currency: "EUR", ReasonCode: "offline", Reason: "=cmd|' /C calc'!A0", ExportedAt: "2026-06-16T08:00:00Z"},
	}
}

func TestCSV_ColumnsRowsBOMAndFormulaInjection(t *testing.T) {
	var buf bytes.Buffer
	cw, err := WriteCSVHeader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteCSVRows(cw, sampleRows()); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.HasPrefix(out, "\xef\xbb\xbf") {
		t.Fatal("CSV must start with a UTF-8 BOM")
	}
	recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(out, "\xef\xbb\xbf"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"sale_id", "receipt_no", "sold_at", "total_minor", "currency", "reason_code", "reason", "outage_id", "exported_at", "sent_at"},
		{"s1", "R-1", "2026-06-15T09:00:00Z", "1250", "EUR", "backend", "signer did not answer", "o1", "", ""},
		{"s2", "'+1", "2026-06-15T10:00:00Z", "-50", "EUR", "offline", "'=cmd|' /C calc'!A0", "", "2026-06-16T08:00:00Z", ""},
	}
	if len(recs) != len(want) {
		t.Fatalf("got %d records, want %d", len(recs), len(want))
	}
	for i := range want {
		if strings.Join(recs[i], "\x00") != strings.Join(want[i], "\x00") {
			t.Errorf("record %d = %q, want %q", i, recs[i], want[i])
		}
	}
}

func TestPayload_JSONShape(t *testing.T) {
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	b, err := MarshalPayload(BuildPayload("batch-1", sampleRows()[:1], now))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"version":"unsigned_sales.v1","generated_at":"2026-06-20T12:00:00Z","batch_id":"batch-1","sales":[{"sale_id":"s1","receipt_no":"R-1","sold_at":"2026-06-15T09:00:00Z","total_minor":1250,"currency":"EUR","reason_code":"backend","reason":"signer did not answer","outage_id":"o1","exported_at":"","sent_at":""}]}`
	if string(b) != want {
		t.Fatalf("payload =\n%s\nwant\n%s", b, want)
	}
}

func TestValidateDestination_HTTPSOnlyAndSSRFRefusals(t *testing.T) {
	bad := []string{
		"http://example.com/x", "ftp://example.com", "", "https://", "https://user:pw@example.com/",
		"https://127.0.0.1/x", "https://localhost/x", "https://[::1]/x", "https://10.1.2.3/x",
		"https://192.168.0.5/x", "https://172.16.0.1/x", "https://169.254.169.254/latest", "https://0.0.0.0/",
		"https://printer.local/x", "https://100.64.0.1/x", "https://[::ffff:127.0.0.1]/x",
	}
	for _, u := range bad {
		if _, err := ValidateDestination(u, false); err == nil {
			t.Errorf("%q must be refused", u)
		}
	}
	host, err := ValidateDestination("https://example.com:8443/path?q=1", false)
	if err != nil || host != "example.com:8443" {
		t.Fatalf("host = %q err %v", host, err)
	}
	// A UT_DEV_MODE=true may use a loopback https destination; plain http is still refused.
	if _, err := ValidateDestination("https://127.0.0.1:9/x", true); err != nil {
		t.Errorf("UT_DEV_MODE=true must allow loopback: %v", err)
	}
	if _, err := ValidateDestination("http://127.0.0.1/x", true); err == nil {
		t.Error("http must be refused even in a UT_DEV_MODE=true")
	}
	if !BlockedIP(netip.MustParseAddr("fe80::1")) || BlockedIP(netip.MustParseAddr("93.184.216.34")) {
		t.Error("BlockedIP classification wrong")
	}
}

func TestHTTPSink_DialRefusesPrivateAddressEvenForAHostname(t *testing.T) {
	// The dialer's Control hook is what stops a public-looking name that
	// resolves to a private address; exercise it through a real dial.
	sink, err := NewHTTPSink("https://example.invalid/x", false)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	sink.url = srv.URL // 127.0.0.1: passes name checks only if validation were skipped
	err = sink.Send(context.Background(), Batch{ID: "b", Payload: Payload{Version: Version}})
	if Code(err) != "blocked_destination" {
		t.Fatalf("Send to a loopback address = %v (code %q), want blocked_destination", err, Code(err))
	}
}

func TestHTTPSink_TLSIsVerified(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	sink, err := NewHTTPSink(srv.URL, true) // UT_DEV_MODE=true: loopback allowed, TLS still verified
	if err != nil {
		t.Fatal(err)
	}
	if got := Code(sink.Send(context.Background(), Batch{ID: "b"})); got != "tls" {
		t.Fatalf("self-signed certificate must be refused with code tls, got %q", got)
	}
}

func TestHTTPSink_OnlyA2xxIsSuccessIdempotencyKeyAndNoRedirect(t *testing.T) {
	var gotKey, gotCT string
	var gotBody []byte
	status := http.StatusOK
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotCT = r.Header.Get("Idempotency-Key"), r.Header.Get("Content-Type")
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		gotBody = buf.Bytes()
		if status == http.StatusFound {
			w.Header().Set("Location", "https://example.com/elsewhere")
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	sink := &HTTPSink{url: srv.URL, client: srv.Client()}
	b := Batch{ID: "batch-9", Payload: BuildPayload("batch-9", sampleRows(), time.Now())}
	if err := sink.Send(context.Background(), b); err != nil {
		t.Fatalf("200 must be success: %v", err)
	}
	if gotKey != "batch-9" || gotCT != "application/json" {
		t.Fatalf("headers key=%q ct=%q", gotKey, gotCT)
	}
	var p Payload
	if err := json.Unmarshal(gotBody, &p); err != nil || p.Version != Version || len(p.Sales) != 2 {
		t.Fatalf("body = %s (%v)", gotBody, err)
	}
	for _, st := range []int{http.StatusInternalServerError, http.StatusBadRequest, http.StatusMovedPermanently} {
		status = st
		err := sink.Send(context.Background(), b)
		if err == nil {
			t.Fatalf("status %d must not count as sent", st)
		}
	}
	status = http.StatusInternalServerError
	if got := Code(sink.Send(context.Background(), b)); got != "http_500" {
		t.Fatalf("code = %q, want http_500", got)
	}
}

func TestBackoff_DoublesAndIsCapped(t *testing.T) {
	cases := map[int]time.Duration{0: time.Minute, 1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute, 6: 32 * time.Minute, 7: time.Hour, 50: time.Hour}
	for n, want := range cases {
		if got := Backoff(n); got != want {
			t.Errorf("Backoff(%d) = %v, want %v", n, got, want)
		}
	}
}

// --- sender, against a real migrated database --------------------------------

type senderEnv struct {
	repo *data.POSRepo
	s    *Sender
	sink *TestSink
	now  time.Time
	set  Setup
	on   bool
}

func newSenderEnv(t *testing.T) *senderEnv {
	t.Helper()
	d, err := db.Open(testsupport.MigratedDBFile(t, "unsignedsales.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	e := &senderEnv{repo: data.NewPOSRepo(d.DB), sink: &TestSink{}, now: time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC), on: true}
	e.set = Setup{Mode: ModeAuto, Destination: "https://example.com/in"}
	e.s = &Sender{
		Repo:    e.repo,
		Enabled: func() bool { return e.on },
		Load:    func(context.Context) (Setup, error) { return e.set, nil },
		NewSink: func(string) (UnsignedSalesSink, error) { return e.sink, nil },
		Now:     func() time.Time { return e.now },
	}
	for i, id := range []string{"a", "b", "c"} {
		at := time.Date(2026, 6, 15, 9, i, 0, 0, time.UTC).Format(time.RFC3339)
		if _, err := d.DB.Exec(`INSERT INTO sales(id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, completed_at, local_date)
VALUES(?, ?, 'completed', 'sale', 'GBP', 100, 0, 0, 100, ?, ?, '2026-06-15')`, id, "R-"+id, at, at); err != nil {
			t.Fatal(err)
		}
		if err := e.repo.InsertAudit(context.Background(), nil, "", "sale", id, "unsigned_fiscal_signing", map[string]any{"reason": "x", "outcome": "backend"}, at, ""); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestSender_NothingIsSentWithoutDestinationOrModeOrSwitch(t *testing.T) {
	e := newSenderEnv(t)
	ctx := context.Background()
	for name, mut := range map[string]func(){
		"empty destination": func() { e.set = Setup{Mode: ModeAuto} },
		"mode off":          func() { e.set = Setup{Mode: ModeOff, Destination: "https://example.com/in"} },
		"no mode":           func() { e.set = Setup{Destination: "https://example.com/in"} },
		"feature switch":    func() { e.set = Setup{Mode: ModeAuto, Destination: "https://example.com/in"}; e.on = false },
	} {
		e.on = true
		mut()
		for _, manual := range []bool{false, true} {
			if _, err := e.s.Run(ctx, manual); err != nil {
				t.Fatal(err)
			}
		}
		if len(e.sink.Batches) != 0 {
			t.Fatalf("%s: %d batches were sent, want none", name, len(e.sink.Batches))
		}
		if st, _ := e.repo.UnsignedSendStats(ctx, MaxAttempts); st.Pending+st.Sent != 0 {
			t.Fatalf("%s: queue touched: %+v", name, st)
		}
	}
}

func TestSender_ManualModeSendsOnlyOnSendNow(t *testing.T) {
	e := newSenderEnv(t)
	e.set.Mode = ModeManual
	res, _ := e.s.Run(context.Background(), false)
	if res.Skipped != "not_auto" || len(e.sink.Batches) != 0 {
		t.Fatalf("the background tick must not send in manual mode: %+v", res)
	}
	res, err := e.s.Run(context.Background(), true)
	if err != nil || res.Sent != 3 || len(e.sink.Batches) != 1 || len(e.sink.Batches[0].Payload.Sales) != 3 {
		t.Fatalf("Send now: %+v err %v batches %d", res, err, len(e.sink.Batches))
	}
	if e.sink.Batches[0].Payload.Version != "unsigned_sales.v1" {
		t.Fatalf("version = %q", e.sink.Batches[0].Payload.Version)
	}
}

func TestSender_RetryBackoffSameBatchIDAndSentOnlyOnSuccess(t *testing.T) {
	e := newSenderEnv(t)
	ctx := context.Background()
	fail := &TestSink{Err: &SendError{Code: "http_503"}}
	e.s.NewSink = func(string) (UnsignedSalesSink, error) { return fail, nil }
	res, _ := e.s.Run(ctx, false)
	if !res.Failed || res.ErrCode != "http_503" || res.Sent != 0 {
		t.Fatalf("first run = %+v", res)
	}
	if st, _ := e.repo.UnsignedSendStats(ctx, MaxAttempts); st.Sent != 0 || st.Pending != 3 || st.LastErrCode != "http_503" {
		t.Fatalf("a failed send must not mark anything sent: %+v", st)
	}
	// Inside the back-off window nothing is tried again.
	e.sink = &TestSink{}
	e.s.NewSink = func(string) (UnsignedSalesSink, error) { return e.sink, nil }
	e.now = e.now.Add(30 * time.Second)
	if res, _ = e.s.Run(ctx, false); res.Sent != 0 || len(e.sink.Batches) != 0 {
		t.Fatalf("retried inside the back-off window: %+v", res)
	}
	// After the first back-off (1 minute) it retries with the SAME batch.
	e.now = e.now.Add(2 * time.Minute)
	res, _ = e.s.Run(ctx, false)
	if res.Sent != 3 || len(e.sink.Batches) != 1 {
		t.Fatalf("retry = %+v", res)
	}
	firstID := e.sink.Batches[0].ID
	if e.sink.Batches[0].Payload.BatchID != firstID {
		t.Fatal("the payload must carry the batch id")
	}
	// Nothing more to send afterwards, and no new batch repeats the sales.
	if res, _ = e.s.Run(ctx, false); res.Sent != 0 || len(e.sink.Batches) != 1 {
		t.Fatalf("sent sales were sent again: %+v", res)
	}
}

func TestSender_IdempotencyKeyIsTheSameAcrossRetries(t *testing.T) {
	e := newSenderEnv(t)
	ctx := context.Background()
	var ids []string
	rec := &recordingFail{ids: &ids, failures: 2}
	e.s.NewSink = func(string) (UnsignedSalesSink, error) { return rec, nil }
	for i := 0; i < 3; i++ {
		_, _ = e.s.Run(ctx, false)
		e.now = e.now.Add(2 * time.Hour)
	}
	if len(ids) != 3 || ids[0] != ids[1] || ids[1] != ids[2] || ids[0] == "" {
		t.Fatalf("batch ids across retries = %v, want three equal", ids)
	}
}

type recordingFail struct {
	ids      *[]string
	failures int
}

func (r *recordingFail) Send(_ context.Context, b Batch) error {
	*r.ids = append(*r.ids, b.ID)
	if r.failures > 0 {
		r.failures--
		return errors.New("boom")
	}
	return nil
}

func TestSender_RetriesAreBoundedAndSendNowStartsFresh(t *testing.T) {
	e := newSenderEnv(t)
	ctx := context.Background()
	fail := &TestSink{Err: &SendError{Code: "timeout"}}
	e.s.NewSink = func(string) (UnsignedSalesSink, error) { return fail, nil }
	calls := 0
	e.s.NewSink = func(string) (UnsignedSalesSink, error) { calls++; return fail, nil }
	for i := 0; i < MaxAttempts+4; i++ {
		_, _ = e.s.Run(ctx, false)
		e.now = e.now.Add(2 * time.Hour)
	}
	if st, _ := e.repo.UnsignedSendStats(ctx, MaxAttempts); st.GivenUp != 3 || st.Pending != 0 {
		t.Fatalf("after %d failures the sales must be given up: %+v", MaxAttempts, st)
	}
	// MaxAttempts failed sends of the one batch, then no more.
	sends := 0
	counting := &countSink{n: &sends}
	e.s.NewSink = func(string) (UnsignedSalesSink, error) { return counting, nil }
	_, _ = e.s.Run(ctx, false)
	if sends != 0 {
		t.Fatalf("a given-up batch was sent again by the background tick (%d)", sends)
	}
	res, _ := e.s.Run(ctx, true) // Send now gives it a fresh set of attempts
	if sends != 1 || res.Failed {
		t.Fatalf("Send now must retry once more: sends=%d res=%+v", sends, res)
	}
}

type countSink struct{ n *int }

func (c *countSink) Send(context.Context, Batch) error { *c.n++; return nil }

func TestSender_ABlockedDestinationSendsNothing(t *testing.T) {
	e := newSenderEnv(t)
	e.s.NewSink = func(dest string) (UnsignedSalesSink, error) { return NewHTTPSink(dest, false) }
	e.set.Destination = "https://10.0.0.5/in"
	res, err := e.s.Run(context.Background(), true)
	if err != nil || !res.Failed || res.ErrCode != "blocked_destination" {
		t.Fatalf("res = %+v err %v", res, err)
	}
}

func TestSender_HangingSinkIsBoundedByTheTimeoutAndHoldsNoDBTransaction(t *testing.T) {
	e := newSenderEnv(t)
	hang := &TestSink{Block: make(chan struct{})}
	e.s.NewSink = func(string) (UnsignedSalesSink, error) { return hang, nil }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Result, 1)
	go func() { r, _ := e.s.Run(ctx, false); done <- r }()
	// While the send hangs, the database stays usable (a sale is not blocked).
	time.Sleep(200 * time.Millisecond)
	finished := make(chan error, 1)
	go func() {
		finished <- e.repo.InsertAudit(context.Background(), nil, "", "sale", "z", "x", map[string]any{}, time.Now().UTC().Format(time.RFC3339), "")
	}()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a write was blocked while the sink hung")
	}
	cancel()
	select {
	case r := <-done:
		if !r.Failed || r.ErrCode != "timeout" {
			t.Fatalf("a cancelled hang must end as a failed timeout, got %+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the sender did not stop on cancel")
	}
}

// Reviewer finding 6: the no-redirect rule is tested through NewHTTPSink's OWN
// client (its CheckRedirect), trusting only the test server's certificate.
func TestNewHTTPSink_NeverFollowsARedirect(t *testing.T) {
	var landed int
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { landed++; w.WriteHeader(200) }))
	defer target.Close()
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	sink, err := NewHTTPSink(redirector.URL, true) // dev allowance: loopback
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(redirector.Certificate())
	tr, ok := netaccess.BaseTransport(sink.client.Transport).(*http.Transport)
	if !ok {
		t.Fatal("sink transport is not an *http.Transport")
	}
	tr.TLSClientConfig.RootCAs = pool
	err = sink.Send(context.Background(), Batch{ID: "b", Payload: Payload{Version: Version}})
	if err == nil || Code(err) != "http_307" {
		t.Fatalf("a 307 must be a failure with code http_307, got %v", err)
	}
	if landed != 0 {
		t.Fatalf("the redirect was followed (%d request(s) reached the target)", landed)
	}
}
