package paybroker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
)

// credFixture serves the cloud's credential op and resets every in-memory
// credential state around the test.
type credFixture struct {
	hits        atomic.Int32
	status      atomic.Int32
	token       atomic.Value // string
	ttl         atomic.Int64 // seconds
	live        atomic.Bool
	now         atomic.Int64           // unix seconds offset applied to the clock
	onHit       atomic.Pointer[func()] // optional: runs inside the handler before it answers
	srv         *httptest.Server
	paths       map[string]bool // when set, records every route hit
	anyProvider bool            // accept any provider id in the route
	mu          sync.Mutex
}

func newCredFixture(t *testing.T) *credFixture {
	f := &credFixture{}
	f.status.Store(200)
	f.token.Store("tok_secret_1")
	f.ttl.Store(3600)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if h := f.onHit.Load(); h != nil {
			(*h)()
		}
		if f.paths != nil {
			f.mu.Lock()
			f.paths[r.URL.Path] = true
			f.mu.Unlock()
		}
		okRoute := strings.HasSuffix(r.URL.Path, "/v1/integrations/stripe/credential") ||
			((f.paths != nil || f.anyProvider) && strings.HasPrefix(r.URL.Path, "/api/v1/integrations/") && strings.HasSuffix(r.URL.Path, "/credential"))
		if !okRoute || r.Header.Get("Authorization") != "Bearer dev-cred-1" {
			t.Errorf("bad request %s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
		}
		if st := int(f.status.Load()); st != 200 {
			w.WriteHeader(st)
			_, _ = fmt.Fprint(w, `{"data":null,"error":{"code":"device_role_forbidden","message":"x"}}`)
			return
		}
		exp := credNow().Add(time.Duration(f.ttl.Load()) * time.Second).UTC().Format(time.RFC3339)
		_, _ = fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"livemode":%v,"account_label":"Shop Ltd"}`, f.token.Load().(string), exp, f.live.Load())
	}))
	t.Cleanup(f.srv.Close)
	target(t, f.srv.URL+"/api")
	base := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	credNow = func() time.Time { return base.Add(time.Duration(f.now.Load()) * time.Second) }
	SetCredentialGate(func(context.Context) bool { return true })
	t.Cleanup(func() {
		credNow = time.Now
		SetCredentialGate(nil)
	})
	return f
}

func TestHostCredential_FetchedOnceAndCachedInMemory(t *testing.T) {
	f := newCredFixture(t)
	for i := 0; i < 3; i++ {
		c, err := HostCredential(context.Background(), "stripe")
		if err != nil || c.Token() != "tok_secret_1" || c.Mode() != "test" || c.AccountLabel != "Shop Ltd" {
			t.Fatalf("got %+v err=%v", c, err)
		}
	}
	if f.hits.Load() != 1 {
		t.Errorf("a fresh token must be reused: %d cloud calls", f.hits.Load())
	}
	f.live.Store(true)
	InvalidateHostCredential("stripe")
	if c, _ := HostCredential(context.Background(), "stripe"); c.Mode() != "live" {
		t.Errorf("mode must follow the cloud's livemode, got %q", c.Mode())
	}
}

func TestHostCredential_RefetchWhenUnderTwoMinutesLeft(t *testing.T) {
	f := newCredFixture(t)
	_, _ = HostCredential(context.Background(), "stripe")
	f.now.Store(3600 - 119) // 119 s left
	f.token.Store("tok_secret_2")
	c, err := HostCredential(context.Background(), "stripe")
	if err != nil || c.Token() != "tok_secret_2" || f.hits.Load() != 2 {
		t.Fatalf("want refetch, got %+v err=%v hits=%d", c, err, f.hits.Load())
	}
}

func TestHostCredential_NeverLoggedNeverPrinted(t *testing.T) {
	f := newCredFixture(t)
	buf := &syncBuf{}
	restore := logging.CaptureForTest(buf)
	defer restore()
	c, err := HostCredential(context.Background(), "stripe")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{fmt.Sprint(c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%v", &c), buf.String()} {
		if strings.Contains(s, "tok_secret_1") {
			t.Errorf("the token leaked: %s", s)
		}
	}
	_ = f
}

func TestHostCredential_OnlyOnMainOrStandalone(t *testing.T) {
	f := newCredFixture(t)
	SetCredentialGate(func(context.Context) bool { return false })
	if _, err := HostCredential(context.Background(), "stripe"); !errors.Is(err, ErrCredentialRole) {
		t.Fatalf("a replica must never ask: %v", err)
	}
	if f.hits.Load() != 0 {
		t.Errorf("no request may be made for a replica")
	}
	SetCredentialGate(nil)
	if _, err := HostCredential(context.Background(), "stripe"); !errors.Is(err, ErrCredentialRole) {
		t.Fatalf("no gate wired must refuse: %v", err)
	}
}

func TestHostCredential_BackoffOn429And403(t *testing.T) {
	f := newCredFixture(t)
	f.status.Store(429)
	if _, err := HostCredential(context.Background(), "stripe"); !errors.Is(err, ErrCredentialUnavailable) {
		t.Fatalf("want unavailable, got %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := HostCredential(context.Background(), "stripe"); !errors.Is(err, ErrCredentialBackoff) {
			t.Fatalf("inside the backoff want ErrCredentialBackoff, got %v", err)
		}
	}
	if f.hits.Load() != 1 {
		t.Errorf("backoff must stop the calls: %d", f.hits.Load())
	}
	f.now.Store(301) // the 5 minute rate backoff passed
	f.status.Store(403)
	if _, err := HostCredential(context.Background(), "stripe"); !errors.Is(err, ErrCredentialUnavailable) {
		t.Fatalf("got %v", err)
	}
	f.now.Store(301 + 60)
	if _, err := HostCredential(context.Background(), "stripe"); !errors.Is(err, ErrCredentialBackoff) {
		t.Fatalf("403 must back off for minutes: %v", err)
	}
	f.status.Store(200)
	f.now.Store(301 + 3600)
	if c, err := HostCredential(context.Background(), "stripe"); err != nil || c.Token() == "" {
		t.Fatalf("after the backoff it must recover: %v", err)
	}
}

func TestHostCredential_InvalidateRefetches(t *testing.T) {
	f := newCredFixture(t)
	_, _ = HostCredential(context.Background(), "stripe")
	InvalidateHostCredential("stripe")
	f.token.Store("tok_secret_3")
	c, _ := HostCredential(context.Background(), "stripe")
	if c.Token() != "tok_secret_3" || f.hits.Load() != 2 {
		t.Errorf("invalid_host_credential must force a refetch: %+v hits=%d", c, f.hits.Load())
	}
}

func TestHostCredential_OfflineIsBoundedAndShortBlock(t *testing.T) {
	f := newCredFixture(t)
	f.srv.Close()
	start := time.Now()
	if _, err := HostCredential(context.Background(), "stripe"); !errors.Is(err, ErrCredentialUnavailable) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > CredentialTimeout+time.Second {
		t.Errorf("the call must be bounded by %s", CredentialTimeout)
	}
	if _, err := HostCredential(context.Background(), "stripe"); !errors.Is(err, ErrCredentialBackoff) {
		t.Errorf("a second sale must not wait again: %v", err)
	}
}

func TestHostCredential_RefusesMalformedAnswers(t *testing.T) {
	f := newCredFixture(t)
	for _, tok := range []string{"", "has space", "ctl\x01"} {
		f.token.Store(tok)
		if _, err := HostCredential(context.Background(), "stripe"); err == nil {
			t.Errorf("token %q must be refused", tok)
		}
	}
}

func TestHostCredential_ExpiredAnswerRefused(t *testing.T) {
	f := newCredFixture(t)
	f.ttl.Store(-5)
	if _, err := HostCredential(context.Background(), "stripe"); err == nil {
		t.Fatal("an already expired token must be refused")
	}
}

// ut-docs#8214: a write of the shop's credential source drops the held token.

func TestForgetHostCredential_NextCallRefetches(t *testing.T) {
	f := newCredFixture(t)
	_, _ = HostCredential(context.Background(), "stripe")
	ForgetHostCredential("stripe")
	f.token.Store("tok_secret_2")
	c, err := HostCredential(context.Background(), "stripe")
	if err != nil || c.Token() != "tok_secret_2" || f.hits.Load() != 2 {
		t.Errorf("forget must force a refetch: %v hits=%d", err, f.hits.Load())
	}
	_, _ = HostCredential(context.Background(), "stripe")
	if f.hits.Load() != 2 {
		t.Errorf("the refetched token must be cached again: %d", f.hits.Load())
	}
}

func TestForgetHostCredential_ClearsBackoff(t *testing.T) {
	f := newCredFixture(t)
	f.status.Store(403)
	_, _ = HostCredential(context.Background(), "stripe")
	if _, err := HostCredential(context.Background(), "stripe"); !errors.Is(err, ErrCredentialBackoff) {
		t.Fatalf("want backoff, got %v", err)
	}
	ForgetHostCredential("stripe")
	f.status.Store(200)
	if _, err := HostCredential(context.Background(), "stripe"); err != nil {
		t.Fatalf("forget must clear the backoff: %v", err)
	}
	if f.hits.Load() != 2 {
		t.Errorf("cloud calls = %d", f.hits.Load())
	}
}

func TestForgetHostCredential_DuringFetchNotCached(t *testing.T) {
	f := newCredFixture(t)
	inFlight, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	hold := func() {
		if once.CompareAndSwap(false, true) {
			close(inFlight)
			<-release
		}
	}
	f.onHit.Store(&hold)
	done := make(chan Credential, 1)
	go func() { c, _ := HostCredential(context.Background(), "stripe"); done <- c }()
	<-inFlight
	ForgetHostCredential("stripe")
	close(release)
	if c := <-done; c.Token() != "tok_secret_1" {
		t.Errorf("the in-flight caller still gets its token: %q", c.Token())
	}
	_, _ = HostCredential(context.Background(), "stripe")
	if f.hits.Load() != 2 {
		t.Errorf("a fetch in flight across a change must not be cached: %d calls", f.hits.Load())
	}
}

func TestForgetHostCredential_DoesNotBlockOnInFlightFetch(t *testing.T) {
	f := newCredFixture(t)
	inFlight, release := make(chan struct{}), make(chan struct{})
	hold := func() {
		close(inFlight)
		<-release
	}
	f.onHit.Store(&hold)
	done := make(chan struct{})
	go func() { _, _ = HostCredential(context.Background(), "stripe"); close(done) }()
	<-inFlight
	fin := make(chan struct{})
	go func() { ForgetHostCredential("stripe"); close(fin) }()
	select {
	case <-fin:
	case <-time.After(time.Second):
		t.Fatal("ForgetHostCredential blocked behind an in-flight fetch")
	}
	close(release)
	<-done
}

// ADR-0260 amendment 2b C.6: the till prefetches at half life, holds the token
// in memory only and keeps using it while the cloud is unreachable.

func TestPrefetch_RefetchesAtHalfLifeNotBefore(t *testing.T) {
	f := newCredFixture(t)
	if err := PrefetchHostCredential(context.Background(), "stripe"); err != nil || f.hits.Load() != 1 {
		t.Fatalf("first prefetch must fetch: err=%v hits=%d", err, f.hits.Load())
	}
	f.now.Store(1700) // 1900 s left of 3600, more than half
	_ = PrefetchHostCredential(context.Background(), "stripe")
	if f.hits.Load() != 1 {
		t.Fatalf("before half life nothing is fetched: %d", f.hits.Load())
	}
	f.now.Store(1801) // under half
	f.token.Store("tok_secret_2")
	if err := PrefetchHostCredential(context.Background(), "stripe"); err != nil || f.hits.Load() != 2 {
		t.Fatalf("at half life it refetches: err=%v hits=%d", err, f.hits.Load())
	}
	if c, _ := HostCredential(context.Background(), "stripe"); c.Token() != "tok_secret_2" {
		t.Errorf("the new token must be the held one")
	}
}

func TestPrefetch_FailureKeepsTheHeldTokenUntilExpiry(t *testing.T) {
	f := newCredFixture(t)
	_, _ = HostCredential(context.Background(), "stripe")
	f.now.Store(1801)
	f.status.Store(500)
	if err := PrefetchHostCredential(context.Background(), "stripe"); err == nil {
		t.Fatal("a failed prefetch reports the failure")
	}
	c, err := HostCredential(context.Background(), "stripe")
	if err != nil || c.Token() != "tok_secret_1" {
		t.Fatalf("the unexpired token must keep serving while the cloud fails: %+v %v", c, err)
	}
}

func TestPrefetch_ReplicaNeverAsks(t *testing.T) {
	f := newCredFixture(t)
	SetCredentialGate(func(context.Context) bool { return false })
	if err := PrefetchHostCredential(context.Background(), "stripe"); !errors.Is(err, ErrCredentialRole) || f.hits.Load() != 0 {
		t.Fatalf("err=%v hits=%d", err, f.hits.Load())
	}
}

func TestCredentialHealth_HeldExpiryAndFailureKind(t *testing.T) {
	f := newCredFixture(t)
	if h := CredentialHealth("stripe"); h.Held || h.Failure != "" {
		t.Fatalf("nothing held yet: %+v", h)
	}
	_, _ = HostCredential(context.Background(), "stripe")
	h := CredentialHealth("stripe")
	if !h.Held || h.Mode != "test" || h.AccountLabel != "Shop Ltd" || !h.ExpiresAt.After(credNow()) || h.Failure != "" {
		t.Fatalf("held: %+v", h)
	}
	f.now.Store(1801)
	f.status.Store(500)
	_ = PrefetchHostCredential(context.Background(), "stripe")
	if h := CredentialHealth("stripe"); !h.Held || h.Failure != FailureOther {
		t.Errorf("a failed refresh must say so but still be held: %+v", h)
	}
	f.status.Store(403)
	f.now.Store(1801 + 61)
	_ = PrefetchHostCredential(context.Background(), "stripe")
	if h := CredentialHealth("stripe"); h.Failure != FailureRefused {
		t.Errorf("403 is a refusal: %+v", h)
	}
}

func TestCredentialHealth_NeverCarriesTheToken(t *testing.T) {
	newCredFixture(t)
	_, _ = HostCredential(context.Background(), "stripe")
	if s := fmt.Sprintf("%+v", CredentialHealth("stripe")); strings.Contains(s, "tok_secret_1") {
		t.Errorf("leak: %s", s)
	}
}
