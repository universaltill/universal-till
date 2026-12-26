package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/releasesource"
)

// This file is the resilient transport for every self-update request
// (ut-docs#7793): long-enough handshake/header timeouts, no whole-body
// deadline (a stall timer instead), retries with exponential backoff, and
// HTTP Range resume of the artifact within one apply. The signed
// checksums.txt stays the only integrity root (ADR-0178); nothing here
// weakens it: the SHA-256 is still checked on the finished file.

// Step names where an apply failed.
type Step string

const (
	StepRelease   Step = "release"   // reading the release information
	StepChecksums Step = "checksums" // checksums.txt and checksums.txt.sig
	StepDownload  Step = "download"  // the artifact
	StepVerify    Step = "verify"    // SHA-256 of the finished artifact
	StepInstall   Step = "install"   // extract, swap, smoke run, helper hand-off
)

// StepError records where an apply failed. Error() returns the wrapped
// error's text UNCHANGED, so logs and followErrorCode's classifier stay as
// they were. Match it with errors.As, never on its text.
type StepError struct {
	Step      Step
	Tries     int   // HTTP tries made in this step (0 for verify/install)
	Transient bool  // the step gave up on transient failures (retry budget spent)
	Err       error // the underlying error
}

func (e *StepError) Error() string { return e.Err.Error() }
func (e *StepError) Unwrap() error { return e.Err }

// installErr tags err as an install-step failure (text unchanged).
func installErr(err error) error {
	if err == nil {
		return nil
	}
	return &StepError{Step: StepInstall, Err: err}
}

// wrapDownload prefixes a download-step error with prefix (the text
// followErrorCode matches on), leaving any other step's error as it is.
func wrapDownload(prefix string, err error) error {
	var se *StepError
	if errors.As(err, &se) && se.Step == StepDownload {
		return fmt.Errorf("%s: %w", prefix, err)
	}
	return err
}

type transportTimeouts struct{ dial, tlsHandshake, responseHeader time.Duration }

var updateTimeouts = transportTimeouts{dial: 30 * time.Second, tlsHandshake: 30 * time.Second, responseHeader: 60 * time.Second}

func newUpdateTransport(tm transportTimeouts) *http.Transport {
	var t *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		t = dt.Clone()
	} else {
		t = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	t.DialContext = netaccess.DialContext(tm.dial, 30*time.Second)
	t.TLSHandshakeTimeout = tm.tlsHandshake
	t.ResponseHeaderTimeout = tm.responseHeader
	// Range offsets must be offsets of the stored file: never let the
	// transport transparently gunzip a response.
	t.DisableCompression = true
	return t
}

// outboundClient has no overall Timeout (a stall timer bounds the body) and
// keeps the netaccess wrapper so the public demo till refuses every request
// (ADR-0113 §1.6, ut-docs#2795). A var: the test seam.
var outboundClient = netaccess.NewClientWithTransport(0, newUpdateTransport(updateTimeouts))

type retryPolicy struct {
	firstWait, maxWait time.Duration // doubling from firstWait up to maxWait
	window             time.Duration // no NEW try starts after this long without progress
	maxIdleTries       int           // tries that made no progress
	maxTotalTries      int           // hard cap, progress or not
	stall              time.Duration // no body bytes for this long: the try fails
}

// fetchPolicy is a var so tests can shrink it.
var fetchPolicy = retryPolicy{
	firstWait:     5 * time.Second,
	maxWait:       60 * time.Second,
	window:        10 * time.Minute,
	maxIdleTries:  12,
	maxTotalTries: 40,
	stall:         60 * time.Second,
}

// attendedAnswer is how long an attended update waits for the release server.
var attendedAnswer = 10 * time.Second

type attendedKey struct{}

// Attended marks an update somebody is waiting for at the till (ut-docs#8701):
// no answer from the release server within attendedAnswer ends it, and a
// download is given up after two minutes without progress. Every other update
// keeps the patient retries of fetchPolicy.
func Attended(ctx context.Context) context.Context {
	return context.WithValue(ctx, attendedKey{}, true)
}

var sleepCtx = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

var nowFn = time.Now

// warnf is the retry log sink (a seam so a test can count the lines).
var warnf = func(format string, args ...any) { logging.L().Warnf(format, args...) }

var (
	errStalled          = errors.New("download stalled: no data received")
	errRangeRejected    = errors.New("server did not honour the resume range")
	errArtifactTooLarge = errors.New("update file is larger than the allowed size")
	errProtocol         = errors.New("unexpected answer from the update server")
	// errLocalWrite tags a failure writing the downloaded file (a full disk):
	// the network is fine, so retrying for minutes helps nobody (ut-docs#7793).
	errLocalWrite = errors.New("write update file")
)

// artifactLimit caps one artifact (a test seam).
var artifactLimit int64 = 2 << 30

// isTransient reports whether a failed try is worth repeating.
func isTransient(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	switch {
	case errors.Is(err, netaccess.ErrDemoDenied),
		errors.Is(err, releasesource.ErrUntrustedAsset),
		errors.Is(err, ErrSignature),
		errors.Is(err, errArtifactTooLarge),
		errors.Is(err, errProtocol),
		errors.Is(err, errLocalWrite):
		return false
	}
	var hs *httpStatusError
	if errors.As(err, &hs) {
		return hs.code >= 500 || hs.code == http.StatusTooManyRequests || hs.code == http.StatusRequestTimeout
	}
	// errStalled, *url.Error, net.Error, io.ErrUnexpectedEOF and any other
	// transport or body-read failure.
	return true
}

// withRetry runs try until it succeeds, fails non-transiently, ctx ends or
// fetchPolicy runs out, logging one Warn line per retry. try returns the
// bytes it added this time (progress). The result is nil or a *StepError.
func withRetry(ctx context.Context, step Step, what string, try func(ctx context.Context) (int64, error)) error {
	p := fetchPolicy
	attended := ctx.Value(attendedKey{}) != nil
	if attended {
		p.window = min(p.window, 2*time.Minute)
	}
	lastProgress := nowFn()
	wait := p.firstWait
	idle, tries := 0, 0
	var total int64
	for {
		tries++
		progressAttempt(tries, tries > 1)
		tryCtx, cancel := ctx, context.CancelFunc(func() {})
		if attended && step == StepRelease {
			p.maxTotalTries = 1
			tryCtx, cancel = context.WithTimeout(ctx, attendedAnswer)
		}
		n, err := try(tryCtx)
		cancel()
		total += n
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			if !errors.Is(err, ctx.Err()) {
				err = ctx.Err()
			}
			return &StepError{Step: step, Tries: tries, Err: err}
		}
		if !isTransient(ctx, err) {
			return &StepError{Step: step, Tries: tries, Err: err}
		}
		if n > 0 {
			idle, wait, lastProgress = 0, p.firstWait, nowFn()
		} else {
			idle++
		}
		if idle >= p.maxIdleTries || tries >= p.maxTotalTries || nowFn().Sub(lastProgress) >= p.window {
			return &StepError{Step: step, Tries: tries, Transient: true, Err: err}
		}
		w := wait
		if errors.Is(err, errRangeRejected) {
			w = 0 // the file was dropped; restart at once
		}
		warnf("[selfupdate] %s: try %d of %s failed: %v — %d bytes so far, retrying in %s", step, tries, what, err, total, w)
		if w > 0 {
			if serr := sleepCtx(ctx, w); serr != nil {
				return &StepError{Step: step, Tries: tries, Err: serr}
			}
			if n == 0 {
				wait = min(wait*2, p.maxWait)
			}
		}
	}
}

// stallBody fails a Read with errStalled when no bytes arrive for the stall
// period; every byte received re-arms the timer.
type stallBody struct {
	rc     io.ReadCloser
	timer  *time.Timer
	stall  time.Duration
	cancel context.CancelCauseFunc
	tryCtx context.Context
	parent context.Context
}

func (b *stallBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 {
		b.timer.Reset(b.stall)
	}
	if err != nil && err != io.EOF && context.Cause(b.tryCtx) == errStalled && b.parent.Err() == nil {
		err = errStalled
	}
	return n, err
}

func (b *stallBody) Close() error {
	b.timer.Stop()
	err := b.rc.Close()
	b.cancel(nil)
	return err
}

// getStallTimed issues one GET (optionally with headers) and returns the
// response whose Body fails with errStalled after fetchPolicy.stall without
// bytes. The wait for headers is bounded by the transport's own
// ResponseHeaderTimeout.
func getStallTimed(ctx context.Context, rawURL string, hdr map[string]string) (*http.Response, error) {
	tryCtx, cancel := context.WithCancelCause(ctx)
	req, err := http.NewRequestWithContext(tryCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		cancel(nil)
		return nil, err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := outboundClient.Do(req)
	if err != nil {
		cancel(nil)
		return nil, err
	}
	stall := fetchPolicy.stall
	resp.Body = &stallBody{
		rc:     resp.Body,
		timer:  time.AfterFunc(stall, func() { cancel(errStalled) }),
		stall:  stall,
		cancel: cancel,
		tryCtx: tryCtx,
		parent: ctx,
	}
	return resp, nil
}

// fetchSmall reads rawURL fully (capped at limit) with retries; a non-200
// answer is *httpStatusError (transient only for 5xx/429/408).
func fetchSmall(ctx context.Context, step Step, rawURL, accept string, limit int64) ([]byte, error) {
	var out []byte
	hdr := map[string]string{}
	if accept != "" {
		hdr["Accept"] = accept
	}
	err := withRetry(ctx, step, assetLabel(rawURL), func(ctx context.Context) (int64, error) {
		resp, err := getStallTimed(ctx, rawURL, hdr)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return 0, &httpStatusError{resp.StatusCode}
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, limit))
		if err != nil {
			return 0, err
		}
		out = b
		return 0, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// assetLabel is the last path element of a URL, for log lines.
func assetLabel(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Path != "" {
		if i := strings.LastIndexByte(u.Path, '/'); i >= 0 && i+1 < len(u.Path) {
			return u.Path[i+1:]
		}
	}
	return raw
}

// parseContentRangeStart returns the first byte of a "bytes a-b/c" header.
// mirrors internal/plugins/download_manager.go (parseContentRangeStart)
func parseContentRangeStart(h string) (int64, bool) {
	h = strings.TrimSpace(h)
	if !strings.HasPrefix(h, "bytes ") {
		return 0, false
	}
	rest := strings.TrimPrefix(h, "bytes ")
	dash := strings.IndexByte(rest, '-')
	if dash <= 0 {
		return 0, false
	}
	start, err := strconv.ParseInt(strings.TrimSpace(rest[:dash]), 10, 64)
	if err != nil || start < 0 {
		return 0, false
	}
	return start, true
}

// downloadTry makes one attempt at the artifact, resuming from the size of
// dst when it already holds bytes. It returns the bytes appended and whether
// they were appended to existing content (a resume).
// The Range handling mirrors internal/plugins/download_manager.go (downloadOnce).
func downloadTry(ctx context.Context, rawURL, dst string) (n int64, resumed bool, err error) {
	var have int64
	if fi, serr := os.Stat(dst); serr == nil {
		have = fi.Size()
	}
	hdr := map[string]string{}
	if have > 0 {
		hdr["Range"] = fmt.Sprintf("bytes=%d-", have)
	}
	resp, err := getStallTimed(ctx, rawURL, hdr)
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()

	if have > 0 {
		switch resp.StatusCode {
		case http.StatusOK:
			warnf("[selfupdate] server ignored Range for %s, restarting from 0", assetLabel(rawURL))
			have = 0
		case http.StatusPartialContent:
			start, ok := parseContentRangeStart(resp.Header.Get("Content-Range"))
			if !ok || start != have {
				_ = os.Remove(dst)
				return 0, false, fmt.Errorf("%w: wanted start %d, got Content-Range %q", errRangeRejected, have, resp.Header.Get("Content-Range"))
			}
		case http.StatusRequestedRangeNotSatisfiable:
			_ = os.Remove(dst)
			return 0, false, fmt.Errorf("%w: status 416", errRangeRejected)
		default:
			return 0, false, &httpStatusError{resp.StatusCode}
		}
	} else if resp.StatusCode == http.StatusPartialContent {
		return 0, false, fmt.Errorf("%w: HTTP 206 without a Range request", errProtocol)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return 0, false, &httpStatusError{resp.StatusCode}
	}

	var total int64
	switch resp.StatusCode {
	case http.StatusPartialContent:
		total = parseContentRangeTotal(resp.Header.Get("Content-Range"))
		if total == 0 && resp.ContentLength > 0 {
			total = have + resp.ContentLength
		}
	default:
		if resp.ContentLength > 0 {
			total = resp.ContentLength
		}
	}
	progressBytes(have, total)

	var f *os.File
	if have > 0 {
		f, err = os.OpenFile(dst, os.O_WRONLY|os.O_APPEND, 0o600)
	} else {
		f, err = os.Create(dst)
	}
	if err != nil {
		return 0, false, fmt.Errorf("%w: %v", errProtocol, err)
	}
	defer f.Close()

	n, err = io.Copy(&progressWriter{w: localWriter{f}, done: have}, io.LimitReader(resp.Body, artifactLimit-have+1))
	if err == nil && have+n > artifactLimit {
		return n, have > 0, errArtifactTooLarge
	}
	return n, have > 0, err
}

// parseContentRangeTotal returns the complete length of a "bytes a-b/c"
// header; 0 when it is "*" or malformed.
func parseContentRangeTotal(h string) int64 {
	i := strings.LastIndexByte(h, '/')
	if i < 0 {
		return 0
	}
	t, err := strconv.ParseInt(strings.TrimSpace(h[i+1:]), 10, 64)
	if err != nil || t < 0 {
		return 0
	}
	return t
}

// progressWriter reports the bytes stored so far (ut-docs#7799).
type progressWriter struct {
	w    io.Writer
	done int64
}

func (c *progressWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.done += int64(n)
	progressBytes(c.done, -1)
	return n, err
}

// localWriter tags write errors so isTransient can tell them from body reads.
type localWriter struct{ w io.Writer }

func (l localWriter) Write(p []byte) (int, error) {
	n, err := l.w.Write(p)
	if err != nil {
		err = &localWriteError{err}
	}
	return n, err
}

// localWriteError keeps the original error text and chain, and matches
// errLocalWrite.
type localWriteError struct{ err error }

func (e *localWriteError) Error() string        { return e.err.Error() }
func (e *localWriteError) Unwrap() error        { return e.err }
func (e *localWriteError) Is(target error) bool { return target == errLocalWrite }

// downloadVerified downloads rawURL to dst with retries, Range resume and a
// stall timeout, then checks its SHA-256 against want (from the verified
// checksums.txt). A mismatch on a file assembled with a resume deletes it and
// downloads once more from byte 0; any other mismatch, or a second one, is a
// StepVerify error. Transport failures are StepDownload errors.
func downloadVerified(ctx context.Context, rawURL, dst, want string) error {
	restarted := false
	for {
		resumed := false
		progressStep(PhaseDownloading)
		err := withRetry(ctx, StepDownload, assetLabel(rawURL), func(ctx context.Context) (int64, error) {
			n, r, err := downloadTry(ctx, rawURL, dst)
			if n > 0 {
				resumed = r
			}
			return n, err
		})
		if err != nil {
			return err
		}
		progressStep(PhaseVerifying)
		verr := verifySHA256(dst, want)
		if verr == nil {
			progressStep(PhaseInstalling)
			return nil
		}
		var mm *checksumMismatchError
		if resumed && !restarted && errors.As(verr, &mm) {
			warnf("[selfupdate] %s: checksum mismatch after resuming, downloading again from the start", assetLabel(rawURL))
			_ = os.Remove(dst)
			restarted = true
			continue
		}
		return &StepError{Step: StepVerify, Err: verr}
	}
}
