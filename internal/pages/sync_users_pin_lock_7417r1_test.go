package pages

import (
	"context"
	"errors"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"net/http"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
)

// Review r1 M2: a sealed apply waiting for the PIN-write lock is bounded;
// past the bound it answers 503 busy, never hangs.
func TestApply_SwitchOn_LockWaitBounded_503(t *testing.T) {
	f := newRecheckFixture(t, "true")
	prev := pinWriteWait
	pinWriteWait = 80 * time.Millisecond
	t.Cleanup(func() { pinWriteWait = prev })
	release := mustLockPINWrite(t)
	defer release()
	start := time.Now()
	rec := f.setPIN(t, "b-1", "8642", f.seal(t, f.tillID, "set_pin", "b-1", "8642"))
	wantSyncUserError(t, rec, http.StatusServiceUnavailable, "pin_write_busy")
	if time.Since(start) > 3*time.Second {
		t.Fatalf("busy answer took %s", time.Since(start))
	}
	f.unchanged(t, "b-1", rcPinB)
}

// Review r1 M1: a panic inside the locked section leaves the lock free.
func TestApply_SwitchOn_PanicInLockedSection_LockFree(t *testing.T) {
	f := newRecheckFixture(t, "true")
	prev := pinRecheckVerify
	pinRecheckVerify = func(string, string) bool { panic("boom") }
	func() {
		defer func() { _ = recover() }()
		f.setPIN(t, "b-1", "8642", f.seal(t, f.tillID, "set_pin", "b-1", "8642"))
	}()
	pinRecheckVerify = prev
	done := make(chan struct{})
	go func() { u, _ := auth.LockPINWriteCtx(context.Background()); u(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("PIN-write lock still held after a panic in the locked section")
	}
}

// Review r1 L8: a sealed PIN over a non-TLS request is refused like actor_pin.
func TestApply_SwitchOn_SealedWithoutTLS_Refused(t *testing.T) {
	f := newRecheckFixture(t, "true")
	rec := postSyncUserApply(f.mux, applyBody(t, syncUserApplyRequest{
		Op: "set_pin", UserID: "b-1", PinHash: mustHashPIN("8642"), PinSealed: f.seal(t, f.tillID, "set_pin", "b-1", "8642"), ActorID: "adm-1",
	}), syncUsersBearer)
	wantSyncUserError(t, rec, http.StatusForbidden, "tls_required")
	f.unchanged(t, "b-1", rcPinB)
}

// Review r2 N1: a directive hitting a held PIN-write lock reports the retry
// sentinel, so cloudsync leaves it pending instead of failing it for good.
func TestCloudUserDirective_LockBusy_IsRetrySentinel(t *testing.T) {
	e := newUserDirectiveEnv(t)
	e.addUser(t, e.vec.UserID, "anna", "cashier", "", true)
	prev := pinWriteWait
	pinWriteWait = 50 * time.Millisecond
	t.Cleanup(func() { pinWriteWait = prev })
	release := mustLockPINWrite(t)
	defer release()
	_, err := e.hooks.SetUserPIN(t.Context(), setPIN(e, e.vec.DirectiveID, e.vec.UserID, e.vec.PINSealed))
	if !errors.Is(err, cloudsync.ErrUserDirectiveRetry) {
		t.Fatalf("err = %v, want errors.Is ErrUserDirectiveRetry", err)
	}
}
