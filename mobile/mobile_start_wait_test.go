package mobile

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// slowMigration is a StartProgressBridge that makes one migration of the real
// boot slow: OnMigration runs in the goroutine that migrates.
type slowMigration struct {
	delay       time.Duration
	calls       atomic.Int32
	done, total atomic.Int32
}

func (s *slowMigration) OnMigration(done, total int) {
	if s.calls.Add(1) == 1 {
		time.Sleep(s.delay)
	}
	s.done.Store(int32(done))
	s.total.Store(int32(total))
}

func setReadyLimit(t *testing.T, d time.Duration) {
	t.Helper()
	prev := readyLimit
	readyLimit = func(time.Duration) time.Duration { return d }
	t.Cleanup(func() { readyLimit = prev })
}

// ut-docs#8855: an update's database work can take longer than the ready
// limit on a slow phone; the till must still open.
func TestStart_SlowMigrationDoesNotCountAgainstTheReadyLimit(t *testing.T) {
	dataDir := mobileTestEnv(t)
	limit := 15 * time.Second // real boots under -race on a loaded machine need room
	setReadyLimit(t, limit)
	slow := &slowMigration{delay: limit + 2*time.Second}
	SetStartProgressBridge(slow)
	t.Cleanup(func() { SetStartProgressBridge(nil) })

	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start after a slow migration: %v", err)
	}
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz = %d, want 200", resp.StatusCode)
	}
	if done, total := slow.done.Load(), slow.total.Load(); total == 0 || done != total {
		t.Fatalf("last progress = %d of %d, want all of them", done, total)
	}
}

// The limit starts again in full when the database work ends, and still ends
// a start that hangs after it.
func TestWaitUntilReady_CountsFromTheEndOfTheDatabaseWork(t *testing.T) {
	inst := &instance{done: make(chan struct{})}
	inst.DatabaseWork(true)
	const work, limit = 700 * time.Millisecond, 400 * time.Millisecond
	time.AfterFunc(work, func() { inst.DatabaseWork(false) })
	began := time.Now()
	err := waitUntilReady("127.0.0.1:1", limit, inst)
	if err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("err = %v, want the ready limit", err)
	}
	if took := time.Since(began); took < work+limit {
		t.Fatalf("gave up after %s, want at least %s", took, work+limit)
	}
}

// A start that hangs and ignores the cancel must still come back with an
// error (the shell shows "Try again"), and a new start must not run beside it.
func TestStart_HungStartReturnsAndNeverRunsTwice(t *testing.T) {
	dataDir := mobileTestEnv(t)
	setReadyLimit(t, 200*time.Millisecond)
	prevGrace := endGrace
	endGrace = 200 * time.Millisecond
	t.Cleanup(func() { endGrace = prevGrace })

	release := make(chan struct{})
	var running, starts atomic.Int32
	orig := runApp
	runApp = func(ctx context.Context) error {
		starts.Add(1)
		if running.Add(1) > 1 {
			t.Error("two starts ran at the same time")
		}
		defer running.Add(-1)
		<-release // deaf to ctx, like a stuck file operation
		return nil
	}
	t.Cleanup(func() { runApp = orig })

	start := func() error {
		errCh := make(chan error, 1)
		go func() { _, err := Start(dataDir); errCh <- err }()
		select {
		case err := <-errCh:
			return err
		case <-time.After(10 * time.Second):
			close(release)
			t.Fatal("Start did not return")
			return nil
		}
	}
	if err := start(); err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("first start: %v", err)
	}
	if err := start(); err == nil || !strings.Contains(err.Error(), "has not ended") {
		t.Fatalf("second start while the first still hangs: %v", err)
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("app.Run ran %d times, want 1", n)
	}
	close(release)
	runApp = orig
	setReadyLimit(t, 60*time.Second)
	if _, err := Start(dataDir); err != nil {
		t.Fatalf("start after the hung one ended: %v", err)
	}
}

// The same when the port was taken before the bind: Start tries a fresh port
// by itself, but not beside a run that has not ended.
func TestStart_MovedBindNeverRunsBesideTheOldStart(t *testing.T) {
	dataDir := mobileTestEnv(t)
	prevGrace := endGrace
	endGrace = 200 * time.Millisecond
	t.Cleanup(func() { endGrace = prevGrace })

	prevChosen := afterPortChosen
	afterPortChosen = func(port string) {
		ln, err := net.Listen("tcp", listenHost(dataDir)+":"+port)
		if err != nil {
			t.Errorf("take port %s: %v", port, err)
			return
		}
		t.Cleanup(func() { ln.Close() })
	}
	t.Cleanup(func() { afterPortChosen = prevChosen })

	var running, starts atomic.Int32
	orig := runApp
	runApp = func(ctx context.Context) error {
		starts.Add(1)
		if running.Add(1) > 1 {
			t.Error("two starts ran at the same time")
		}
		defer running.Add(-1)
		err := orig(ctx)
		time.Sleep(time.Second) // slow to end
		return err
	}
	t.Cleanup(func() { runApp = orig })

	_, err := Start(dataDir)
	if err == nil || !strings.Contains(err.Error(), "has not ended") {
		t.Fatalf("Start = %v, want a refusal while the old run ends", err)
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("app.Run ran %d times, want 1", n)
	}
	for i := 0; running.Load() > 0 && i < 100; i++ {
		time.Sleep(50 * time.Millisecond)
	}
}
