package auth

import (
	"testing"
	"time"
)

// ut-docs#7601 review: pins the sliding window at exactly 10 minutes with
// literal durations (the other sliding tests use lockoutWindow itself, so a
// changed constant would still pass them). A failure 10m-1s old still
// counts; one 10m+1s old does not.
func TestSlidingLockout_WindowIsTenMinutes(t *testing.T) {
	t.Run("still counted at 10m-1s", func(t *testing.T) {
		svc, clk := newSlidingService(t, true)
		for range maxFailedAttempts - 1 {
			wrongGuess(t, svc, ErrInvalidPIN, "initial wrong guess")
		}
		clk.advance(10*time.Minute - time.Second)
		wrongGuess(t, svc, ErrInvalidPIN, "5th failure, oldest 10m-1s ago")
		if !isLocked(svc) {
			t.Fatal("4 failures 10m-1s old + 1 now must lock: the window is 10 minutes")
		}
	})
	t.Run("aged out at 10m+1s", func(t *testing.T) {
		svc, clk := newSlidingService(t, true)
		for range maxFailedAttempts - 1 {
			wrongGuess(t, svc, ErrInvalidPIN, "initial wrong guess")
		}
		clk.advance(10*time.Minute + time.Second)
		wrongGuess(t, svc, ErrInvalidPIN, "1st failure in a fresh window")
		if isLocked(svc) {
			t.Fatal("failures 10m+1s old must have aged out: the window is 10 minutes")
		}
	})
}
