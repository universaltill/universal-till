package auth

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// ut-docs#7601 (AUTH-2): behind auth.lockout_sliding_window a legitimate
// login no longer clears the failed-guess count; failures are counted in a
// sliding window (lockoutWindow) instead.

func newSlidingService(t *testing.T, on bool) (*Service, *fakeClock) {
	t.Helper()
	svc, clk := newLockoutService(t)
	svc.SetSlidingLockoutCheck(func() bool { return on })
	return svc, clk
}

func wrongGuess(t *testing.T, svc *Service, want error, label string) {
	t.Helper()
	if _, _, err := svc.Login(context.Background(), "9999"); err != want {
		t.Fatalf("%s: err = %v, want %v", label, err, want)
	}
}

func TestSlidingLockout_FlagOn_SuccessDoesNotReset(t *testing.T) {
	svc, clk := newSlidingService(t, true)
	ctx := context.Background()
	for range maxFailedAttempts - 1 {
		wrongGuess(t, svc, ErrInvalidPIN, "wrong guess")
	}
	if _, _, err := svc.Login(ctx, "1122"); err != nil {
		t.Fatalf("legit login: %v", err)
	}
	wrongGuess(t, svc, ErrInvalidPIN, "5th failure in the window")
	wantLockFor(t, svc, clk, 30*time.Second)
}

func TestSlidingLockout_FlagOn_FailuresAgeOutAfterWindow(t *testing.T) {
	svc, clk := newSlidingService(t, true)
	for range maxFailedAttempts - 1 {
		wrongGuess(t, svc, ErrInvalidPIN, "initial wrong guess")
	}
	clk.advance(lockoutWindow + time.Second)
	for i := range maxFailedAttempts - 1 { // wrong #5..#8: the old four aged out
		wrongGuess(t, svc, ErrInvalidPIN, fmt.Sprintf("aged-out guess %d", i+5))
	}
	if isLocked(svc) {
		t.Fatal("locked after only 4 failures inside the window")
	}
	wrongGuess(t, svc, ErrInvalidPIN, "wrong #9")
	if !isLocked(svc) {
		t.Fatal("wrong #9 is the 5th inside the window: must lock")
	}
}

func TestSlidingLockout_FlagOn_InterleavedAttackLocks(t *testing.T) {
	svc, _ := newSlidingService(t, true)
	ctx := context.Background()
	invalid := 0
	locked := false
	for round := 0; round < 40 && !locked; round++ {
		for range maxFailedAttempts - 1 {
			_, _, err := svc.Login(ctx, "9999")
			if err == ErrLockedOut {
				locked = true
				break
			}
			if err != ErrInvalidPIN {
				t.Fatalf("err = %v", err)
			}
			invalid++
		}
		if locked {
			break
		}
		if _, _, err := svc.Login(ctx, "1122"); err == ErrLockedOut {
			locked = true
		}
	}
	if !locked {
		t.Fatal("40 rounds of 4 wrong guesses plus a real login never locked out")
	}
	if invalid > maxFailedAttempts {
		t.Fatalf("%d wrong guesses were checked before the lock, want at most %d", invalid, maxFailedAttempts)
	}
}

func TestSlidingLockout_FlagOff_SuccessStillResets(t *testing.T) {
	for name, set := range map[string]func(*Service){
		"not installed": func(*Service) {},
		"off":           func(s *Service) { s.SetSlidingLockoutCheck(func() bool { return false }) },
	} {
		t.Run(name, func(t *testing.T) {
			svc, _ := newLockoutService(t)
			set(svc)
			for range maxFailedAttempts - 1 {
				wrongGuess(t, svc, ErrInvalidPIN, "wrong guess")
			}
			if _, _, err := svc.Login(context.Background(), "1122"); err != nil {
				t.Fatalf("legit login: %v", err)
			}
			for range maxFailedAttempts - 1 { // count restarted: 4 more must not lock
				wrongGuess(t, svc, ErrInvalidPIN, "after success")
			}
			if isLocked(svc) {
				t.Fatal("flag off: a successful login must reset the count")
			}
		})
	}
}

func TestSlidingLockout_ConcurrentGuessesHoldWindow(t *testing.T) {
	db := openAuthTestDB(t)
	db.SetMaxOpenConns(1)
	seedOperator(t, db, "alice", "cashier", "1122")
	svc := NewService(db)
	svc.SetSlidingLockoutCheck(func() bool { return true })
	const n = 40
	errs := make(chan error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, err := svc.Login(context.Background(), "9999")
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	invalid := 0
	for err := range errs {
		switch err {
		case ErrInvalidPIN:
			invalid++
		case ErrLockedOut:
		default:
			t.Fatalf("unexpected err %v", err)
		}
	}
	if invalid > maxFailedAttempts {
		t.Fatalf("%d concurrent guesses were checked, want at most %d", invalid, maxFailedAttempts)
	}
}
