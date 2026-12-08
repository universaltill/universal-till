package auth

import (
	"context"
	"testing"
	"time"
)

// ut-docs#7417 review M2: a waiter honours its ctx, so a client that gave
// up (or the timeout) never parks on the lock.
func TestLockPINWriteCtx_CancelledWaiterReturnsPromptly(t *testing.T) {
	hold := LockPINWrite()
	defer hold()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		unlock, err := LockPINWriteCtx(ctx)
		if err == nil {
			unlock()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("got the lock while it was held")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter with a short ctx did not return")
	}
}

func TestLockPINWriteCtx_AlreadyCancelledNeverTakesFreeLock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if unlock, err := LockPINWriteCtx(ctx); err == nil {
		unlock()
		t.Fatal("cancelled ctx took the lock")
	}
	// and the lock is still free
	unlock, err := LockPINWriteCtx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

// M1: a panic inside a deferred-unlock section leaves the lock free, and a
// double unlock is harmless.
func TestPINWriteLock_PanicInSectionLeavesLockFree(t *testing.T) {
	func() {
		defer func() { _ = recover() }()
		unlock, err := LockPINWriteCtx(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		panic("boom")
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	unlock, err := LockPINWriteCtx(ctx)
	if err != nil {
		t.Fatalf("lock still held after a panic: %v", err)
	}
	unlock()
	unlock() // idempotent
	unlock2, err := LockPINWriteCtx(ctx)
	if err != nil {
		t.Fatalf("double unlock broke the lock: %v", err)
	}
	unlock2()
}
