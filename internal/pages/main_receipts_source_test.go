package pages

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/settings"
)

// ut-docs#3707: the replica side of sales.receipts.main.v1. A bounded,
// timeout-limited GET of the main till's /api/sync/receipts; never on the sale
// path (ADR-0003), one cached answer, any failure is an error the view turns
// into "unavailable".

type fakeMainReceipts struct {
	srv    *httptest.Server
	calls  atomic.Int64
	auth   atomic.Value
	path   atomic.Value
	status int
	delay  atomic.Int64 // nanoseconds; the handler goroutine reads it
	body   string
}

func newFakeMainReceipts(t *testing.T, status int, body string) *fakeMainReceipts {
	t.Helper()
	f := &fakeMainReceipts{status: status, body: body}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		f.auth.Store(r.Header.Get("Authorization"))
		f.path.Store(r.URL.Path)
		if d := time.Duration(f.delay.Load()); d > 0 {
			select {
			case <-time.After(d):
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(f.body))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

const mainReceiptsOK = `{"data":{"receipts":[{"id":"m1","receipt_no":"R-1","lines":[],"payments":[]}],"truncated":false},"error":null}`

func replicaDB(t *testing.T, primary string) *sql.DB {
	t.Helper()
	chdirRoot(t)
	dbase := openPagesTestDB(t)
	t.Cleanup(func() { dbase.Close() })
	setReplicaSettings(t, settings.NewStore(dbase), primary, "bearer-main")
	return dbase
}

func TestMainReceiptsSource_FetchesWithBearerAndCachesOneAnswer(t *testing.T) {
	main := newFakeMainReceipts(t, 200, mainReceiptsOK)
	dbase := replicaDB(t, main.srv.URL)
	src := newMainReceiptsSource(http.DefaultClient)

	for i := 0; i < 3; i++ {
		res, err := src.fetch(context.Background(), dbase)
		if err != nil || len(res.Receipts) != 1 || res.Receipts[0].ID != "m1" {
			t.Fatalf("fetch %d = %+v, %v; want receipt m1", i, res, err)
		}
	}
	if got := main.calls.Load(); got != 1 {
		t.Fatalf("main was asked %d times for 3 reads inside the TTL, want 1 (cached)", got)
	}
	if a := main.auth.Load(); a != "Bearer bearer-main" {
		t.Fatalf("Authorization = %v, want the till's sync bearer", a)
	}
	if p := main.path.Load(); p != "/api/sync/receipts" {
		t.Fatalf("path = %v", p)
	}

	// Past the 30 s TTL the next read asks again.
	src.now = func() time.Time { return time.Now().Add(31 * time.Second) }
	if _, err := src.fetch(context.Background(), dbase); err != nil || main.calls.Load() != 2 {
		t.Fatalf("after TTL: err=%v calls=%d, want a second request", err, main.calls.Load())
	}
}

func TestMainReceiptsSource_CacheHoldsOneEntry(t *testing.T) {
	a := newFakeMainReceipts(t, 200, mainReceiptsOK)
	b := newFakeMainReceipts(t, 200, mainReceiptsOK)
	dbase := replicaDB(t, a.srv.URL)
	src := newMainReceiptsSource(http.DefaultClient)
	ctx := context.Background()
	if _, err := src.fetch(ctx, dbase); err != nil {
		t.Fatal(err)
	}
	setReplicaSettings(t, settings.NewStore(dbase), b.srv.URL, "bearer-main")
	if _, err := src.fetch(ctx, dbase); err != nil {
		t.Fatal(err)
	}
	if b.calls.Load() != 1 {
		t.Fatalf("a different main must not be served from the first one's cache")
	}
	setReplicaSettings(t, settings.NewStore(dbase), a.srv.URL, "bearer-main")
	if _, err := src.fetch(ctx, dbase); err != nil || a.calls.Load() != 2 {
		t.Fatalf("one entry only: a's answer was evicted by b, so a is asked again (calls=%d err=%v)", a.calls.Load(), err)
	}
}

func TestMainReceiptsSource_TimesOutAndDoesNotCacheFailures(t *testing.T) {
	main := newFakeMainReceipts(t, 200, mainReceiptsOK)
	main.delay.Store(int64(3 * time.Second))
	dbase := replicaDB(t, main.srv.URL)
	src := newMainReceiptsSource(http.DefaultClient)
	src.timeout = 80 * time.Millisecond

	start := time.Now()
	if _, err := src.fetch(context.Background(), dbase); err == nil {
		t.Fatal("a main that never answers must be an error")
	}
	if el := time.Since(start); el > time.Second {
		t.Fatalf("took %s, want it to stop at the timeout", el)
	}
	// Not cached: once main answers, the next read gets it.
	main.delay.Store(0)
	if res, err := src.fetch(context.Background(), dbase); err != nil || len(res.Receipts) != 1 {
		t.Fatalf("after recovery: %+v, %v", res, err)
	}
}

func TestMainReceiptsSource_Refusals(t *testing.T) {
	for _, status := range []int{401, 404, 500} {
		main := newFakeMainReceipts(t, status, `{"data":null,"error":"x"}`)
		dbase := replicaDB(t, main.srv.URL)
		if _, err := newMainReceiptsSource(http.DefaultClient).fetch(context.Background(), dbase); err == nil {
			t.Errorf("status %d: want an error", status)
		}
	}
	// Malformed and oversize bodies.
	for name, body := range map[string]string{"malformed": "<html>", "oversize": `{"data":{"receipts":[],"x":"` + string(make([]byte, 600<<10)) + `"}}`} {
		main := newFakeMainReceipts(t, 200, body)
		dbase := replicaDB(t, main.srv.URL)
		if _, err := newMainReceiptsSource(http.DefaultClient).fetch(context.Background(), dbase); err == nil {
			t.Errorf("%s body: want an error", name)
		}
	}
	// Not a replica: no request, error.
	chdirRoot(t)
	dbase := openPagesTestDB(t)
	defer dbase.Close()
	if _, err := newMainReceiptsSource(http.DefaultClient).fetch(context.Background(), dbase); err == nil {
		t.Error("not a replica: want an error")
	}
}

// The source is installed as the view's fetch, so a replica's view reads
// through it end to end.
func TestMainReceiptsSource_InstalledForTheView(t *testing.T) {
	main := newFakeMainReceipts(t, 200, mainReceiptsOK)
	dbase := replicaDB(t, main.srv.URL)
	if err := data.NewSettingsRepo(dbase).Set(context.Background(), data.SyncReceiptsToReplicasKey, "1"); err != nil {
		t.Fatal(err)
	}
	v, _ := data.LookupCoreView("sales.receipts.main.v1")
	args, _ := v.ParseArgs(nil)
	prev := data.SetCoreViewMainReceipts(newMainReceiptsSource(http.DefaultClient).fetch)
	t.Cleanup(func() { data.SetCoreViewMainReceipts(prev) })
	out, err := data.RunCoreView(context.Background(), dbase, v, args, data.CoreViewMaxResult)
	if err != nil || main.calls.Load() != 1 || string(out) == "" {
		t.Fatalf("view = %s, %v, calls=%d", out, err, main.calls.Load())
	}
}
