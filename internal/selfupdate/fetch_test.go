package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/netaccess"
)

// --- helpers ---------------------------------------------------------------

func testBody(size int) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte('a' + i%23)
	}
	return b
}

type countingWriter struct {
	http.ResponseWriter
	n *atomic.Int64 // atomic: the handler writes while the test reads (-race)
}

func (c countingWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n.Add(int64(n))
	return n, err
}

func (c countingWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

type rangeReq struct{ path, rng string }

// rangeServer serves body at /f (and /blob/x) with Range support via
// http.ServeContent, counting requests and body bytes. hook(n, w, r) with a
// 1-based request number returns true when it answered the request itself.
type rangeServer struct {
	srv      *httptest.Server
	body     []byte
	mu       sync.Mutex
	reqs     []rangeReq
	served   atomic.Int64
	hook     func(n int, w http.ResponseWriter, r *http.Request) bool
	redirect bool
}

func newRangeServer(t *testing.T, body []byte) *rangeServer {
	t.Helper()
	rs := &rangeServer{body: body}
	rs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rs.mu.Lock()
		rs.reqs = append(rs.reqs, rangeReq{r.URL.Path, r.Header.Get("Range")})
		n := len(rs.reqs)
		hook, redirect := rs.hook, rs.redirect
		rs.mu.Unlock()
		if redirect && r.URL.Path == "/f" {
			http.Redirect(w, r, "/blob/x", http.StatusFound)
			return
		}
		cw := countingWriter{w, &rs.served}
		if hook != nil && hook(n, cw, r) {
			return
		}
		http.ServeContent(cw, r, "f", time.Time{}, strings.NewReader(string(rs.body)))
	}))
	t.Cleanup(rs.srv.Close)
	return rs
}

func (rs *rangeServer) url() string { return rs.srv.URL + "/f" }

func (rs *rangeServer) requests() []rangeReq {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return append([]rangeReq(nil), rs.reqs...)
}

func (rs *rangeServer) bytesServed() int64 { return rs.served.Load() }

// writeThenAbort answers with the full Content-Length but only the first k
// bytes of data, then aborts the connection.
func writeThenAbort(w http.ResponseWriter, data []byte, total, k int) {
	w.Header().Set("Content-Length", fmt.Sprint(total))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data[:k])
	w.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

func setPolicy(t *testing.T, p retryPolicy) {
	t.Helper()
	old := fetchPolicy
	fetchPolicy = p
	t.Cleanup(func() { fetchPolicy = old })
}

func captureWarnf(t *testing.T) func() []string {
	t.Helper()
	old := warnf
	var mu sync.Mutex
	var lines []string
	warnf = func(f string, a ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(f, a...))
		mu.Unlock()
	}
	t.Cleanup(func() { warnf = old })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), lines...)
	}
}

func requireStep(t *testing.T, err error, step Step) *StepError {
	t.Helper()
	var se *StepError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v, want a *StepError", err)
	}
	if se.Step != step {
		t.Fatalf("step = %q, want %q (err %v)", se.Step, step, err)
	}
	return se
}

func readFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// --- transport ---------------------------------------------------------------

func TestUpdateTransportTimeouts(t *testing.T) {
	tr, ok := netaccess.BaseTransport(outboundClient.Transport).(*http.Transport)
	if !ok {
		t.Fatalf("outboundClient base transport is %T, want *http.Transport", netaccess.BaseTransport(outboundClient.Transport))
	}
	if tr.TLSHandshakeTimeout < 30*time.Second {
		t.Errorf("TLSHandshakeTimeout = %s, want >= 30s", tr.TLSHandshakeTimeout)
	}
	if tr.ResponseHeaderTimeout < 60*time.Second {
		t.Errorf("ResponseHeaderTimeout = %s, want >= 60s", tr.ResponseHeaderTimeout)
	}
	if !tr.DisableCompression {
		t.Error("DisableCompression = false; Range offsets must be offsets of the stored file")
	}
	if outboundClient.Timeout != 0 {
		t.Errorf("client Timeout = %s, want 0 (a stall timer bounds the body)", outboundClient.Timeout)
	}
}

// --- artifact download ---------------------------------------------------------

func TestDownloadVerified_DroppedConnectionResumesWithRange(t *testing.T) {
	body := testBody(20000)
	rs := newRangeServer(t, body)
	half := len(body) / 2
	rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		if n == 1 {
			writeThenAbort(w, body, len(body), half)
		}
		return false
	}
	dst := filepath.Join(t.TempDir(), "f")
	if err := downloadVerified(context.Background(), rs.url(), dst, sha256hex(body)); err != nil {
		t.Fatalf("downloadVerified: %v", err)
	}
	reqs := rs.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %v, want 2", reqs)
	}
	if want := fmt.Sprintf("bytes=%d-", half); reqs[1].rng != want {
		t.Fatalf("second request Range = %q, want %q", reqs[1].rng, want)
	}
	if got := readFile(t, dst); string(got) != string(body) {
		t.Fatal("file content differs from the body")
	}
	if served := rs.bytesServed(); served >= int64(len(body))*3/2 {
		t.Fatalf("served %d bytes for a %d byte file, want about the file size (resume, not restart)", served, len(body))
	}
}

func TestDownloadVerified_StalledBodyFailsAtStallThenResumes(t *testing.T) {
	body := testBody(20000)
	rs := newRangeServer(t, body)
	half := len(body) / 2
	rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		if n == 1 {
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body[:half])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return true
		}
		return false
	}
	dst := filepath.Join(t.TempDir(), "f")
	start := time.Now()
	if err := downloadVerified(context.Background(), rs.url(), dst, sha256hex(body)); err != nil {
		t.Fatalf("downloadVerified: %v", err)
	}
	el := time.Since(start)
	if el < fetchPolicy.stall || el > fetchPolicy.window {
		t.Fatalf("elapsed %s, want between the stall (%s) and the window (%s)", el, fetchPolicy.stall, fetchPolicy.window)
	}
	reqs := rs.requests()
	if len(reqs) != 2 || reqs[1].rng != fmt.Sprintf("bytes=%d-", half) {
		t.Fatalf("requests = %v, want a second one resuming at %d", reqs, half)
	}
	if got := readFile(t, dst); string(got) != string(body) {
		t.Fatal("file content differs from the body")
	}
}

func TestDownloadVerified_SlowButMovingIsNotCut(t *testing.T) {
	body := testBody(1500)
	rs := newRangeServer(t, body)
	chunk := fetchPolicy.stall / 3
	rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		w.WriteHeader(http.StatusOK)
		for i := 0; i < len(body); i += 100 {
			_, _ = w.Write(body[i : i+100])
			w.(http.Flusher).Flush()
			time.Sleep(chunk)
		}
		return true
	}
	dst := filepath.Join(t.TempDir(), "f")
	start := time.Now()
	if err := downloadVerified(context.Background(), rs.url(), dst, sha256hex(body)); err != nil {
		t.Fatalf("downloadVerified: %v", err)
	}
	if time.Since(start) < 4*fetchPolicy.stall {
		t.Fatalf("download took %s: the test no longer outlasts the stall window", time.Since(start))
	}
	if n := len(rs.requests()); n != 1 {
		t.Fatalf("requests = %d, want exactly 1 (a moving body is never cut)", n)
	}
}

func TestDownloadVerified_ServerIgnoresRangeRestartsFromZero(t *testing.T) {
	body := testBody(20000)
	rs := newRangeServer(t, body)
	rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		switch n {
		case 1:
			writeThenAbort(w, body, len(body), len(body)/2)
		case 2:
			_, _ = w.Write(body) // 200, whole body, Range ignored
			return true
		}
		return false
	}
	dst := filepath.Join(t.TempDir(), "f")
	if err := downloadVerified(context.Background(), rs.url(), dst, sha256hex(body)); err != nil {
		t.Fatalf("downloadVerified: %v", err)
	}
	if got := readFile(t, dst); len(got) != len(body) || string(got) != string(body) {
		t.Fatalf("file length %d, want %d (the half must not be kept under a 200)", len(got), len(body))
	}
	// Tester (ut-docs#7793): exactly 2 requests. Without this, a build that
	// appended the 200 body to the half would still pass here through the
	// mismatch-after-resume restart (a third, from-scratch request).
	if reqs := rs.requests(); len(reqs) != 2 {
		t.Fatalf("requests = %v, want 2 (the 200 body replaces the half at once)", reqs)
	}
}

// TestDownloadVerified_HeadersThenNoBytesStalls (tester, ut-docs#7793): the
// stall timer is armed when the headers arrive, so a body that never sends a
// first byte also fails at the stall and is retried.
func TestDownloadVerified_HeadersThenNoBytesStalls(t *testing.T) {
	body := testBody(5000)
	rs := newRangeServer(t, body)
	rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		if n == 1 {
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return true
		}
		return false
	}
	lines := captureWarnf(t)
	dst := filepath.Join(t.TempDir(), "f")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel) // runs before the server's Close, so a hung try cannot block it
	done := make(chan error, 1)
	go func() { done <- downloadVerified(ctx, rs.url(), dst, sha256hex(body)) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("downloadVerified: %v", err)
		}
	case <-time.After(10 * fetchPolicy.stall):
		t.Fatalf("no stall after %s with headers but no body bytes", 10*fetchPolicy.stall)
	}
	if reqs := rs.requests(); len(reqs) != 2 || reqs[1].rng != "" {
		t.Fatalf("requests = %v, want a second one from byte 0", reqs)
	}
	if got := lines(); len(got) != 1 || !strings.Contains(got[0], "stalled") {
		t.Fatalf("warn lines = %q, want one stall retry", got)
	}
}

func TestDownloadVerified_BadContentRangeOr416RestartsFromZero(t *testing.T) {
	body := testBody(20000)
	cases := map[string]func(w http.ResponseWriter){
		"wrong Content-Range start": func(w http.ResponseWriter) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-9/%d", len(body)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(body[:10])
		},
		"416": func(w http.ResponseWriter) { w.WriteHeader(http.StatusRequestedRangeNotSatisfiable) },
	}
	for name, answer := range cases {
		t.Run(name, func(t *testing.T) {
			rs := newRangeServer(t, body)
			rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
				switch n {
				case 1:
					writeThenAbort(w, body, len(body), len(body)/2)
				case 2:
					answer(w)
					return true
				}
				return false
			}
			// Record every backoff wait (tester, ut-docs#7793): the drop on
			// try 1 waits; the rejected range on try 2 must restart at once.
			var waitsMu sync.Mutex
			var waits []time.Duration
			oldSleep := sleepCtx
			sleepCtx = func(ctx context.Context, d time.Duration) error {
				waitsMu.Lock()
				waits = append(waits, d)
				waitsMu.Unlock()
				return oldSleep(ctx, d)
			}
			t.Cleanup(func() { sleepCtx = oldSleep })
			dst := filepath.Join(t.TempDir(), "f")
			if err := downloadVerified(context.Background(), rs.url(), dst, sha256hex(body)); err != nil {
				t.Fatalf("downloadVerified: %v", err)
			}
			reqs := rs.requests()
			if len(reqs) != 3 || reqs[2].rng != "" {
				t.Fatalf("requests = %v, want a third one from byte 0 (no Range)", reqs)
			}
			waitsMu.Lock()
			defer waitsMu.Unlock()
			if len(waits) != 1 {
				t.Fatalf("backoff waits = %v, want exactly 1 (after the drop); a rejected range restarts without waiting", waits)
			}
			if got := readFile(t, dst); string(got) != string(body) {
				t.Fatal("file content differs from the body")
			}
		})
	}
}

func corrupt(b []byte) []byte {
	c := append([]byte(nil), b...)
	for i := range c {
		c[i] ^= 0x55
	}
	return c
}

func TestDownloadVerified_MismatchAfterResumeRestartsOnceThenVerifyError(t *testing.T) {
	body := testBody(20000)
	half := len(body) / 2
	rs := newRangeServer(t, body)
	rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		switch n {
		case 1:
			writeThenAbort(w, body, len(body), half)
		case 2: // the resumed tail is corrupt
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", half, len(body)-1, len(body)))
			w.Header().Set("Content-Length", fmt.Sprint(len(body)-half))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(corrupt(body[half:]))
		default: // every from-scratch body is corrupt too
			_, _ = w.Write(corrupt(body))
		}
		return true
	}
	dst := filepath.Join(t.TempDir(), "f")
	err := downloadVerified(context.Background(), rs.url(), dst, sha256hex(body))
	requireStep(t, err, StepVerify)
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v, want checksum mismatch", err)
	}
	reqs := rs.requests()
	if len(reqs) != 3 || reqs[1].rng == "" || reqs[2].rng != "" {
		t.Fatalf("requests = %v, want: first, resumed, exactly one from-scratch", reqs)
	}
}

func TestDownloadVerified_MismatchWithoutResumeNotRetried(t *testing.T) {
	body := testBody(5000)
	rs := newRangeServer(t, body)
	rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		_, _ = w.Write(corrupt(body))
		return true
	}
	err := downloadVerified(context.Background(), rs.url(), filepath.Join(t.TempDir(), "f"), sha256hex(body))
	requireStep(t, err, StepVerify)
	if n := len(rs.requests()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

// ut-docs#7793 R1: a failure writing the local file (a full disk) is not a
// network outage: one try, no retry, the underlying error kept.
func TestDownloadVerified_LocalWriteFailureNotRetried(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /dev/full")
	}
	body := testBody(20000)
	rs := newRangeServer(t, body)
	err := downloadVerified(context.Background(), rs.url(), "/dev/full", sha256hex(body))
	se := requireStep(t, err, StepDownload)
	if se.Transient || se.Tries != 1 {
		t.Fatalf("transient=%v tries=%d, want a non-transient single try (err %v)", se.Transient, se.Tries, err)
	}
	if !strings.Contains(err.Error(), "no space left on device") {
		t.Fatalf("err = %v, want the underlying write error", err)
	}
	if n := len(rs.requests()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

func TestDownloadVerified_404NotRetried(t *testing.T) {
	rs := newRangeServer(t, nil)
	rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		http.NotFound(w, r)
		return true
	}
	err := downloadVerified(context.Background(), rs.url(), filepath.Join(t.TempDir(), "f"), "x")
	se := requireStep(t, err, StepDownload)
	if se.Transient || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("err = %v transient=%v, want a non-transient HTTP 404", err, se.Transient)
	}
	if n := len(rs.requests()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

func TestDownloadVerified_5xxRetriedThenSucceeds(t *testing.T) {
	body := testBody(3000)
	rs := newRangeServer(t, body)
	rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		if n <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		return false
	}
	dst := filepath.Join(t.TempDir(), "f")
	if err := downloadVerified(context.Background(), rs.url(), dst, sha256hex(body)); err != nil {
		t.Fatalf("downloadVerified: %v", err)
	}
	if n := len(rs.requests()); n != 3 {
		t.Fatalf("requests = %d, want 3", n)
	}
}

func TestDownloadVerified_ArtifactOverLimitNotRetried(t *testing.T) {
	old := artifactLimit
	artifactLimit = 100
	t.Cleanup(func() { artifactLimit = old })
	body := testBody(5000)
	rs := newRangeServer(t, body)
	err := downloadVerified(context.Background(), rs.url(), filepath.Join(t.TempDir(), "f"), sha256hex(body))
	se := requireStep(t, err, StepDownload)
	if se.Transient || !errors.Is(err, errArtifactTooLarge) {
		t.Fatalf("err = %v, want a non-transient errArtifactTooLarge", err)
	}
	if n := len(rs.requests()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

func TestDownloadVerified_DemoModeRefusedNoRequest(t *testing.T) {
	rs := newRangeServer(t, testBody(100))
	netaccess.SetDemo(true)
	t.Cleanup(func() { netaccess.SetDemo(false) })
	err := downloadVerified(context.Background(), rs.url(), filepath.Join(t.TempDir(), "f"), "x")
	if !errors.Is(err, netaccess.ErrDemoDenied) {
		t.Fatalf("err = %v, want ErrDemoDenied", err)
	}
	se := requireStep(t, err, StepDownload)
	if se.Tries != 1 || se.Transient {
		t.Fatalf("tries=%d transient=%v, want 1 and false (a demo refusal is never retried)", se.Tries, se.Transient)
	}
	if n := len(rs.requests()); n != 0 {
		t.Fatalf("server saw %d request(s), want 0", n)
	}
}

func TestDownloadVerified_RangeSurvivesRedirect(t *testing.T) {
	body := testBody(20000)
	rs := newRangeServer(t, body)
	rs.redirect = true
	rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		// n counts every request; the first blob request is the 2nd overall.
		if n == 2 {
			writeThenAbort(w, body, len(body), len(body)/2)
		}
		return false
	}
	dst := filepath.Join(t.TempDir(), "f")
	if err := downloadVerified(context.Background(), rs.url(), dst, sha256hex(body)); err != nil {
		t.Fatalf("downloadVerified: %v", err)
	}
	var last rangeReq
	for _, r := range rs.requests() {
		if r.path == "/blob/x" {
			last = r
		}
	}
	if last.rng == "" {
		t.Fatalf("the resumed request to /blob/x carried no Range: %v", rs.requests())
	}
}

// --- retry loop ------------------------------------------------------------------

func TestWithRetry_CancelledContextStopsWithinOneBackoff(t *testing.T) {
	setPolicy(t, retryPolicy{firstWait: 2 * time.Second, maxWait: 2 * time.Second, window: time.Minute, maxIdleTries: 10, maxTotalTries: 10, stall: time.Second})
	rs := newRangeServer(t, nil)
	rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	_, err := fetchSmall(ctx, StepChecksums, rs.url(), "", 1<<10)
	if el := time.Since(start); el > 500*time.Millisecond {
		t.Fatalf("returned after %s, want < 500ms", el)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if se := requireStep(t, err, StepChecksums); se.Transient {
		t.Fatal("a cancelled apply is not a transient give-up")
	}
}

func TestWithRetry_WindowExhaustedReturnsTransientStepError(t *testing.T) {
	lines := captureWarnf(t)
	rs := newRangeServer(t, nil)
	rs.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	_, err := fetchSmall(context.Background(), StepChecksums, rs.url(), "", 1<<10)
	se := requireStep(t, err, StepChecksums)
	if !se.Transient || se.Tries != fetchPolicy.maxIdleTries {
		t.Fatalf("tries=%d transient=%v, want %d and true", se.Tries, se.Transient, fetchPolicy.maxIdleTries)
	}
	got := lines()
	if len(got) != se.Tries-1 {
		t.Fatalf("warn lines = %d (%q), want one per retry (%d)", len(got), got, se.Tries-1)
	}
	for _, want := range []string{"checksums", "try 1", "bytes so far", "retrying in"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("warn line %q lacks %q", got[0], want)
		}
	}
}

func TestWithRetry_ProgressResetsIdleBudget(t *testing.T) {
	// 6 tries that each add bytes outlast maxIdleTries (3): progress is not idle.
	calls := 0
	err := withRetry(context.Background(), StepDownload, "x", func(ctx context.Context) (int64, error) {
		calls++
		if calls < 6 {
			return 10, errBoom
		}
		return 10, nil
	})
	if err != nil || calls != 6 {
		t.Fatalf("err=%v calls=%d, want success on the 6th try", err, calls)
	}
}

var errBoom = errors.New("connection reset")

// --- TLS handshake stall -------------------------------------------------------------

type stallListener struct {
	net.Listener
	mu        sync.Mutex
	skip      int // connections served normally before the stalling starts
	remaining int
	held      []net.Conn
}

func (l *stallListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		l.mu.Lock()
		if l.skip > 0 {
			l.skip--
			l.mu.Unlock()
			return c, nil
		}
		if l.remaining > 0 {
			l.remaining--
			l.held = append(l.held, c) // accepted at TCP level, never served
			l.mu.Unlock()
			continue
		}
		l.mu.Unlock()
		return c, nil
	}
}

func (l *stallListener) Close() error {
	l.mu.Lock()
	for _, c := range l.held {
		_ = c.Close()
	}
	l.mu.Unlock()
	return l.Listener.Close()
}

// startStalledTLS starts a TLS server whose first n connections never
// complete the handshake.
func startStalledTLS(t *testing.T, n int, h http.Handler) *httptest.Server {
	t.Helper()
	return startStalledTLSAfter(t, 0, n, h)
}

// startStalledTLSAfter serves the first skip connections normally, then
// stalls the handshake of the next n.
func startStalledTLSAfter(t *testing.T, skip, n int, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Listener = &stallListener{Listener: srv.Listener, skip: skip, remaining: n}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// useFastTLSClient points outboundClient at srv with short transport timeouts.
func useFastTLSClient(t *testing.T, srv *httptest.Server, tm transportTimeouts) {
	t.Helper()
	tr := newUpdateTransport(tm)
	tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	old := outboundClient
	outboundClient = netaccess.NewClientWithTransport(0, tr)
	t.Cleanup(func() { tr.CloseIdleConnections(); outboundClient = old })
}

func TestFetchSmall_TLSHandshakeStallThenSuccess(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	srv := startStalledTLS(t, 2, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		_, _ = w.Write([]byte("hello"))
	}))
	useFastTLSClient(t, srv, transportTimeouts{dial: time.Second, tlsHandshake: 150 * time.Millisecond, responseHeader: time.Second})
	lines := captureWarnf(t)

	got, err := fetchSmall(context.Background(), StepChecksums, srv.URL+"/x", "", 1<<10)
	if err != nil || string(got) != "hello" {
		t.Fatalf("got %q err %v, want hello", got, err)
	}
	if n := len(lines()); n != 2 {
		t.Fatalf("warn lines = %d, want 2 (two stalled handshakes)", n)
	}
}

// ut-docs#8701: somebody waits at the till. No answer from the release server
// ends the update at once; without that mark the retries stay as they were.
func TestAttended_NoAnswerFailsFast(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(stop); srv.Close() })
	old := attendedAnswer
	attendedAnswer = 100 * time.Millisecond
	t.Cleanup(func() { attendedAnswer = old })

	start := time.Now()
	_, err := fetchSmall(Attended(context.Background()), StepRelease, srv.URL+"/latest", "", 1<<10)
	var se *StepError
	if !errors.As(err, &se) || !se.Transient || se.Step != StepRelease || se.Tries != 1 {
		t.Fatalf("err = %#v, want one try, given up as unreachable", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("took %s", took)
	}
}
