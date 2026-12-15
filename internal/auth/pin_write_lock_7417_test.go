package auth

import (
	"context"
	"sync"
	"testing"
	"time"
)

// ut-docs#7417: the main till's own PIN change shares the PIN-write lock
// with the sealed apply, so the two cannot interleave check and write.
func TestChangeOwnPIN_LocalTakesPINWriteLock(t *testing.T) {
	db := openAuthTestDB(t)
	seedOperator(t, db, "op1", "cashier", "1234")
	svc := NewService(db)

	// Released on Fatal too, or a regression would hang every later test.
	release := LockPINWrite()
	var once sync.Once
	unlock := func() { once.Do(release) }
	t.Cleanup(unlock)
	done := make(chan error, 1)
	go func() { done <- svc.ChangeOwnPIN(context.Background(), "op1", "1234", "4321") }()
	select {
	case err := <-done:
		t.Fatalf("PIN change finished while the PIN-write lock was held (err %v)", err)
	case <-time.After(150 * time.Millisecond):
	}
	unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("change after release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PIN change still blocked after the lock was released")
	}
}

// A write-through (persist != nil) is HTTP to the main till and never takes
// the local lock.
func TestChangeOwnPINVia_WriteThroughDoesNotTakeLock(t *testing.T) {
	db := openAuthTestDB(t)
	seedOperator(t, db, "op1", "cashier", "1234")
	svc := NewService(db)

	unlock := LockPINWrite()
	defer unlock()
	done := make(chan error, 1)
	go func() {
		done <- svc.ChangeOwnPINVia(context.Background(), "op1", "1234", "4321", func(context.Context, string) error { return nil })
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("write-through change: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("write-through change blocked on the PIN-write lock")
	}
}
