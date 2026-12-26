package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Progress record (ut-docs#7799).

// resetProgress zeroes the process-wide record and records every change the
// hook reports; both are restored on cleanup.
func resetProgress(t *testing.T) func() []Progress {
	t.Helper()
	prog.mu.Lock()
	prog.active, prog.p = false, Progress{}
	prog.mu.Unlock()
	var mu sync.Mutex
	var seen []Progress
	oldHook := progressHook
	progressHook = func(p Progress) {
		mu.Lock()
		seen = append(seen, p)
		mu.Unlock()
	}
	t.Cleanup(func() {
		progressHook = oldHook
		prog.mu.Lock()
		prog.active, prog.p = false, Progress{}
		prog.mu.Unlock()
	})
	return func() []Progress {
		mu.Lock()
		defer mu.Unlock()
		return append([]Progress(nil), seen...)
	}
}

// stepsOf collapses consecutive equal steps.
func stepsOf(ps []Progress) []Phase {
	var out []Phase
	for _, p := range ps {
		if len(out) == 0 || out[len(out)-1] != p.Step {
			out = append(out, p.Step)
		}
	}
	return out
}

func TestProgress_IdleBeforeAnyApply_7799(t *testing.T) {
	resetProgress(t)
	if p := CurrentProgress(); p.Step != PhaseIdle || p.Err != nil || p.BytesDone != 0 {
		t.Fatalf("CurrentProgress() = %+v, want idle and empty", p)
	}
}

func TestProgress_NoOpOutsideApply_7799(t *testing.T) {
	seen := resetProgress(t)
	progressStep(PhaseDownloading)
	progressAttempt(3, true)
	progressBytes(10, 100)
	if p := CurrentProgress(); p.Step != PhaseIdle || p.Attempt != 0 || p.BytesDone != 0 || p.Retrying {
		t.Fatalf("writers outside an apply moved the record: %+v", p)
	}
	if n := len(seen()); n != 0 {
		t.Fatalf("hook called %d times outside an apply", n)
	}
}

func TestWithRetry_ReportsAttemptAndRetrying_7799(t *testing.T) {
	seen := resetProgress(t)
	progressBegin()
	calls := 0
	err := withRetry(context.Background(), StepDownload, "x", func(ctx context.Context) (int64, error) {
		calls++
		if calls < 3 {
			return 0, errors.New("boom")
		}
		return 0, nil
	})
	if err != nil {
		t.Fatalf("withRetry: %v", err)
	}
	var got [][2]any
	for _, p := range seen() {
		if p.Attempt > 0 {
			got = append(got, [2]any{p.Attempt, p.Retrying})
		}
	}
	want := [][2]any{{1, false}, {2, true}, {3, true}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("attempt/retrying = %v, want %v", got, want)
	}
}

func TestDownloadVerified_ReportsBytesAndTotal_7799(t *testing.T) {
	resetProgress(t)
	body := []byte(strings.Repeat("a", 2000))
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body[:1000])
		w.(http.Flusher).Flush()
		<-release
		_, _ = w.Write(body[1000:])
	}))
	t.Cleanup(srv.Close)
	progressBegin()
	done := make(chan error, 1)
	go func() {
		done <- downloadVerified(context.Background(), srv.URL, filepath.Join(t.TempDir(), "f"), sha256hex(body))
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		p := CurrentProgress()
		if p.Step == PhaseDownloading && p.BytesDone == 1000 && p.BytesTotal == 2000 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never saw 1000/2000 while downloading, last %+v", p)
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("downloadVerified: %v", err)
	}
	if p := CurrentProgress(); p.Step != PhaseInstalling || p.BytesDone != 2000 {
		t.Fatalf("after download = %+v, want installing with 2000 bytes", p)
	}
}

func TestDownloadVerified_UnknownTotalIsZero_7799(t *testing.T) {
	seen := resetProgress(t)
	body := []byte(strings.Repeat("b", 1500))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body[:700])
		w.(http.Flusher).Flush() // no Content-Length: chunked
		_, _ = w.Write(body[700:])
	}))
	t.Cleanup(srv.Close)
	progressBegin()
	if err := downloadVerified(context.Background(), srv.URL, filepath.Join(t.TempDir(), "f"), sha256hex(body)); err != nil {
		t.Fatal(err)
	}
	var sawBytes bool
	for _, p := range seen() {
		if p.Step == PhaseDownloading && p.BytesDone > 0 {
			sawBytes = true
			if p.BytesTotal != 0 {
				t.Fatalf("total = %d with unknown length, want 0", p.BytesTotal)
			}
		}
	}
	if !sawBytes {
		t.Fatal("no byte progress reported")
	}
}

func TestDownloadVerified_ResumeNeverGoesBackwards_7799(t *testing.T) {
	seen := resetProgress(t)
	body := []byte(strings.Repeat("c", 4000))
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			writeThenAbort(w, body, len(body), 2500)
		}
		http.ServeContent(w, r, "f", time.Time{}, strings.NewReader(string(body)))
	}))
	t.Cleanup(srv.Close)
	progressBegin()
	if err := downloadVerified(context.Background(), srv.URL, filepath.Join(t.TempDir(), "f"), sha256hex(body)); err != nil {
		t.Fatal(err)
	}
	var max int64
	for _, p := range seen() {
		if p.Step != PhaseDownloading {
			continue
		}
		if p.BytesDone < max {
			t.Fatalf("bytes went backwards: %d after %d", p.BytesDone, max)
		}
		max = p.BytesDone
		if p.BytesTotal != 0 && p.BytesTotal != 4000 {
			t.Fatalf("total = %d on resume, want 4000", p.BytesTotal)
		}
	}
	if max != 4000 {
		t.Fatalf("final bytes = %d, want 4000", max)
	}
}

func TestApply_ProgressSequence_7799(t *testing.T) {
	seen := resetProgress(t)
	fix := newInstallFixture(t)
	_, _, assets := simpleArchive(t)
	newReleaseServer(t, "v0.2.0", assets)
	if err := Apply(context.Background()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	requireSwapped(t, fix)
	want := []Phase{PhaseChecking, PhaseDownloading, PhaseVerifying, PhaseInstalling, PhaseRestarting}
	if got := stepsOf(seen()); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("steps = %v, want %v", got, want)
	}
	if p := CurrentProgress(); p.Step != PhaseRestarting || p.Err != nil {
		t.Fatalf("final = %+v, want restarting", p)
	}
}

func TestApply_FailureKeptUntilNextApply_7799(t *testing.T) {
	resetProgress(t)
	newInstallFixture(t)
	_, _, assets := simpleArchive(t)
	assets["checksums.txt"] = nil // listed but 404s
	newReleaseServer(t, "v0.2.0", assets)
	err := Apply(context.Background())
	if err == nil {
		t.Fatal("Apply succeeded, want failure")
	}
	p := CurrentProgress()
	if p.Step != PhaseFailed || p.Err == nil {
		t.Fatalf("after failure = %+v, want failed with Err", p)
	}
	progressStep(PhaseDownloading) // a stray writer must not clear it
	if p2 := CurrentProgress(); p2.Step != PhaseFailed {
		t.Fatalf("failure cleared by a writer outside an apply: %+v", p2)
	}
}

func TestPrepareApply_BusyIsSynchronousAndLeavesProgress_7799(t *testing.T) {
	resetProgress(t)
	prog.mu.Lock()
	prog.p = Progress{Step: PhaseFailed, Err: errors.New("old")}
	prog.mu.Unlock()
	applyMu.Lock()
	defer applyMu.Unlock()
	run, err := PrepareApply(context.Background(), nil)
	if !errors.Is(err, ErrApplyInProgress) || run != nil {
		t.Fatalf("PrepareApply = %v, %v; want ErrApplyInProgress and no run", run != nil, err)
	}
	if p := CurrentProgress(); p.Step != PhaseFailed || p.Err == nil {
		t.Fatalf("a refused caller changed the record: %+v", p)
	}
}

func TestPrepareApply_ClearsPreviousFailure_7799(t *testing.T) {
	resetProgress(t)
	newInstallFixture(t)
	newReleaseServer(t, "v0.1.0", map[string][]byte{})
	prog.mu.Lock()
	prog.p = Progress{Step: PhaseFailed, Err: errors.New("old"), BytesDone: 5}
	prog.mu.Unlock()
	run, err := PrepareApply(context.Background(), nil)
	if err != nil {
		t.Fatalf("PrepareApply: %v", err)
	}
	if p := CurrentProgress(); p.Step != PhaseChecking || p.Err != nil || p.BytesDone != 0 {
		t.Fatalf("right after PrepareApply = %+v, want a clean checking", p)
	}
	_ = run() // releases applyMu
	if err := applyMuFree(); err != nil {
		t.Fatal(err)
	}
}

func applyMuFree() error {
	if !applyMu.TryLock() {
		return errors.New("applyMu still held after run")
	}
	applyMu.Unlock()
	return nil
}

// ut-docs#7799 review M1: a panic in the apply must still end the record and
// free the lock, and stay a panic.
func TestApplyVersion_PanicEndsProgressAndFreesLock_7799(t *testing.T) {
	resetProgress(t)
	old := applyLockedFn
	applyLockedFn = func(context.Context, string, func() bool) error { panic("boom") }
	t.Cleanup(func() { applyLockedFn = old })
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic was swallowed")
			}
		}()
		_ = ApplyVersion(context.Background(), "")
	}()
	if p := CurrentProgress(); p.Step != PhaseFailed || p.Err == nil {
		t.Fatalf("after panic = %+v, want failed with Err", p)
	}
	if err := applyMuFree(); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareApply_PanicEndsProgressAndFreesLock_7799(t *testing.T) {
	resetProgress(t)
	old := applyLockedFn
	applyLockedFn = func(context.Context, string, func() bool) error { panic("boom") }
	t.Cleanup(func() { applyLockedFn = old })
	run, err := PrepareApply(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic was swallowed")
			}
		}()
		_ = run()
	}()
	if p := CurrentProgress(); p.Step != PhaseFailed || p.Err == nil {
		t.Fatalf("after panic = %+v, want failed with Err", p)
	}
	if err := applyMuFree(); err != nil {
		t.Fatal(err)
	}
}

// Tester M10: the run closure reports a failed apply as failed with its error.
func TestPrepareApply_RunFailureRecordsFailed_7799(t *testing.T) {
	resetProgress(t)
	newInstallFixture(t)
	_, _, assets := simpleArchive(t)
	assets["checksums.txt"] = nil // listed but 404s
	newReleaseServer(t, "v0.2.0", assets)
	run, err := PrepareApply(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := run(); err == nil {
		t.Fatal("run succeeded, want failure")
	}
	if p := CurrentProgress(); p.Step != PhaseFailed || p.Err == nil {
		t.Fatalf("after failed run = %+v, want failed with Err", p)
	}
}
