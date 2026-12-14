package paybroker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
)

// credFixture serves the cloud's credential op and resets every in-memory
// credential state around the test.
type credFixture struct {
	hits   atomic.Int32
	status atomic.Int32
	token  atomic.Value // string
	ttl    atomic.Int64 // seconds
	live   atomic.Bool
	now    atomic.Int64 // unix seconds offset applied to the clock
	srv    *httptest.Server
}

func newCredFixture(t *testing.T) *credFixture {
	f := &credFixture{}
	f.status.Store(200)
	f.token.Store("tok_secret_1")
	f.ttl.Store(3600)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if !strings.HasSuffix(r.URL.Path, "/v1/payments/stripe/credential") || r.Header.Get("Authorization") != "Bearer dev-cred-1" {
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
	ResetHostCredential()
	t.Cleanup(func() {
		credNow = time.Now
		SetCredentialGate(nil)
		ResetHostCredential()
	})
	return f
}

func TestHostCredential_FetchedOnceAndCachedInMemory(t *testing.T) {
	f := newCredFixture(t)
	for i := 0; i < 3; i++ {
		c, err := HostCredential(context.Background())
		if err != nil || c.Token() != "tok_secret_1" || c.Mode() != "test" || c.AccountLabel != "Shop Ltd" {
			t.Fatalf("got %+v err=%v", c, err)
		}
	}
	if f.hits.Load() != 1 {
		t.Errorf("a fresh token must be reused: %d cloud calls", f.hits.Load())
	}
	f.live.Store(true)
	InvalidateHostCredential()
	if c, _ := HostCredential(context.Background()); c.Mode() != "live" {
		t.Errorf("mode must follow the cloud's livemode, got %q", c.Mode())
	}
}

func TestHostCredential_RefetchWhenUnderTwoMinutesLeft(t *testing.T) {
	f := newCredFixture(t)
	_, _ = HostCredential(context.Background())
	f.now.Store(3600 - 119) // 119 s left
	f.token.Store("tok_secret_2")
	c, err := HostCredential(context.Background())
	if err != nil || c.Token() != "tok_secret_2" || f.hits.Load() != 2 {
		t.Fatalf("want refetch, got %+v err=%v hits=%d", c, err, f.hits.Load())
	}
}

func TestHostCredential_NeverLoggedNeverPrinted(t *testing.T) {
	f := newCredFixture(t)
	buf := &syncBuf{}
	restore := logging.CaptureForTest(buf)
	defer restore()
	c, err := HostCredential(context.Background())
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
	if _, err := HostCredential(context.Background()); !errors.Is(err, ErrCredentialRole) {
		t.Fatalf("a replica must never ask: %v", err)
	}
	if f.hits.Load() != 0 {
		t.Errorf("no request may be made for a replica")
	}
	SetCredentialGate(nil)
	if _, err := HostCredential(context.Background()); !errors.Is(err, ErrCredentialRole) {
		t.Fatalf("no gate wired must refuse: %v", err)
	}
}

func TestHostCredential_BackoffOn429And403(t *testing.T) {
	f := newCredFixture(t)
	f.status.Store(429)
	if _, err := HostCredential(context.Background()); !errors.Is(err, ErrCredentialUnavailable) {
		t.Fatalf("want unavailable, got %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := HostCredential(context.Background()); !errors.Is(err, ErrCredentialBackoff) {
			t.Fatalf("inside the backoff want ErrCredentialBackoff, got %v", err)
		}
	}
	if f.hits.Load() != 1 {
		t.Errorf("backoff must stop the calls: %d", f.hits.Load())
	}
	f.now.Store(301) // the 5 minute rate backoff passed
	f.status.Store(403)
	if _, err := HostCredential(context.Background()); !errors.Is(err, ErrCredentialUnavailable) {
		t.Fatalf("got %v", err)
	}
	f.now.Store(301 + 60)
	if _, err := HostCredential(context.Background()); !errors.Is(err, ErrCredentialBackoff) {
		t.Fatalf("403 must back off for minutes: %v", err)
	}
	f.status.Store(200)
	f.now.Store(301 + 3600)
	if c, err := HostCredential(context.Background()); err != nil || c.Token() == "" {
		t.Fatalf("after the backoff it must recover: %v", err)
	}
}

func TestHostCredential_InvalidateRefetches(t *testing.T) {
	f := newCredFixture(t)
	_, _ = HostCredential(context.Background())
	InvalidateHostCredential()
	f.token.Store("tok_secret_3")
	c, _ := HostCredential(context.Background())
	if c.Token() != "tok_secret_3" || f.hits.Load() != 2 {
		t.Errorf("invalid_host_credential must force a refetch: %+v hits=%d", c, f.hits.Load())
	}
}

func TestHostCredential_OfflineIsBoundedAndShortBlock(t *testing.T) {
	f := newCredFixture(t)
	f.srv.Close()
	start := time.Now()
	if _, err := HostCredential(context.Background()); !errors.Is(err, ErrCredentialUnavailable) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > CredentialTimeout+time.Second {
		t.Errorf("the call must be bounded by %s", CredentialTimeout)
	}
	if _, err := HostCredential(context.Background()); !errors.Is(err, ErrCredentialBackoff) {
		t.Errorf("a second sale must not wait again: %v", err)
	}
}

func TestHostCredential_RefusesMalformedAnswers(t *testing.T) {
	f := newCredFixture(t)
	for _, tok := range []string{"", "has space", "ctl\x01"} {
		f.token.Store(tok)
		ResetHostCredential()
		if _, err := HostCredential(context.Background()); err == nil {
			t.Errorf("token %q must be refused", tok)
		}
	}
}

func TestHostCredential_ExpiredAnswerRefused(t *testing.T) {
	f := newCredFixture(t)
	f.ttl.Store(-5)
	if _, err := HostCredential(context.Background()); err == nil {
		t.Fatal("an already expired token must be refused")
	}
}
