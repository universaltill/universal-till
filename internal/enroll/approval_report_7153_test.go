package enroll

import (
	"context"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"
)

// ut-docs#7153: a report kicked with no WaitGroup (Recover's heal, pair, move)
// was tracked by nothing, so it could outlive its test and write into a
// t.TempDir being removed. resetApprovalReport must stop and wait for it.
func TestResetApprovalReportStopsAnUntrackedReport_7153(t *testing.T) {
	identify(t)
	c := newReportCloud(t, http.StatusInternalServerError) // reportRetry: parks on the 15 min timer
	kickApprovalKeyReport(context.Background(), marketplace(c), nil)
	waitFor(t, "the report's first attempt", func() bool { return c.hits.Load() >= 1 })

	// Hold the lock the goroutine's inflight defer needs before its
	// approvalBG.wg.Done: a reset that waits stays blocked with the cancelled
	// stop context in place; one that does not wait swaps in a fresh one. This
	// pins the wait deterministically, with no read of live stacks (ut-docs#7629).
	approvalBG.Lock()
	stop := approvalBG.stop
	approvalBG.Unlock()
	approvalReport.Lock()
	done := make(chan struct{})
	go func() { resetApprovalReport(); close(done) }()
	waitFor(t, "the reset to cancel the stop context", func() bool { return stop.Err() != nil })
	for end := time.Now().Add(200 * time.Millisecond); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		approvalBG.Lock()
		replaced := approvalBG.stop != stop
		approvalBG.Unlock()
		if replaced {
			approvalReport.Unlock()
			<-done
			t.Fatal("resetApprovalReport moved on while the report goroutine was still running: it must wait for it")
		}
	}
	approvalReport.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("resetApprovalReport did not stop the parked report goroutine")
	}
	// reset returned, so it waited for the goroutine's approvalBG.wg.Done: the
	// goroutine may still be unwinding its outer defers (RecoverAndLog runs after
	// Done; no goroutine can signal its own last frame), but it must no longer
	// be doing any work. Checked at once, so a reset that stopped without
	// waiting is caught; only the exit itself gets a deadline (ut-docs#7629: the
	// unwinding frame was still on the stack of a loaded CI runner).
	if g := reportGoroutine(); g != "" {
		for _, working := range []string{"enroll.reportApprovalKeyOnce", "runtime.selectgo", "net/http."} {
			if strings.Contains(g, working) {
				t.Fatalf("the kicked report goroutine is still working (%s) after resetApprovalReport:\n%s", working, g)
			}
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for g := reportGoroutine(); g != ""; g = reportGoroutine() {
		if time.Now().After(deadline) {
			t.Fatalf("the kicked report goroutine never exited after resetApprovalReport:\n%s", g)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// reportGoroutine returns the live stack of a kicked approval-key report
// goroutine, or "" when none is running.
func reportGoroutine() string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf)) // truncated: grow, or a live frame could be missed
	}
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "enroll.kickApprovalKeyReport.func") {
			return g
		}
	}
	return ""
}
