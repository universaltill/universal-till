package pages

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7417 / ADR-0115 §1 amendment 2026-12-05: with
// users.apply_pin_recheck on, the main till opens pin_sealed on set_pin,
// checks it against pin_hash and every other active user's PIN, and refuses
// a clash with 409 pin_taken. PINs below are test data.
const (
	rcPinA = "4321" // a-1's PIN on the main till
	rcPinB = "2468" // b-1's PIN
)

type recheckFixture struct {
	mux    *http.ServeMux
	dp     *common.Deps
	keys   *directivekey.Store
	tillID string
}

func newRecheckFixture(t *testing.T, flag string) *recheckFixture {
	t.Helper()
	mux, dp := newSyncUsersTestDeps(t)
	keys := useDirectiveKeyStore(t)
	tills, err := data.NewTillsRepo(dp.Db).ListTills(t.Context())
	if err != nil || len(tills) != 1 {
		t.Fatalf("tills: %v %v", tills, err)
	}
	insertTestUserWithPIN(t, dp.Db, "a-1", "ann", "Ann", "cashier", mustHashPIN(rcPinA))
	insertTestUserWithPIN(t, dp.Db, "b-1", "ben", "Ben", "cashier", mustHashPIN(rcPinB))
	insertTestUserWithPIN(t, dp.Db, "c-1", "cat", "Cat", "cashier", mustHashPIN("1357"))
	if flag != "" {
		if err := dp.Settings.Set(t.Context(), common.KeyUserApplyPINRecheck, flag); err != nil {
			t.Fatal(err)
		}
	}
	clearRecheckSkipped := func() {
		pinRecheckSkipped.Range(func(k, _ any) bool { pinRecheckSkipped.Delete(k); return true })
	}
	clearRecheckSkipped()
	t.Cleanup(clearRecheckSkipped)
	return &recheckFixture{mux: mux, dp: dp, keys: keys, tillID: tills[0].ID}
}

// seal seals pin for (till, set_pin, user) to the fixture's key, creating it.
func (f *recheckFixture) seal(t *testing.T, tillID, op, userID, pin string) string {
	t.Helper()
	rep := f.keys.Report()
	pub, err := directivekey.ParsePublic(rep["kid"], rep["public_key"])
	if err != nil {
		t.Fatal(err)
	}
	s, err := directivekey.SealTo(pub, directivekey.LANPINInfo, directivekey.LANPINAAD(tillID, op, userID), []byte(pin))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (f *recheckFixture) setPIN(t *testing.T, userID, pin, sealed string) *httptest.ResponseRecorder {
	t.Helper()
	return postSyncUserApplyTLS(f.mux, applyBody(t, syncUserApplyRequest{
		Op: "set_pin", UserID: userID, PinHash: mustHashPIN(pin), PinSealed: sealed, ActorID: "adm-1",
	}), syncUsersBearer)
}

func (f *recheckFixture) hashOf(t *testing.T, id string) string {
	return mustGetUser(t, f.dp, id).PinHash
}

func (f *recheckFixture) unchanged(t *testing.T, id, wantPIN string) {
	t.Helper()
	if !auth.VerifyPIN(wantPIN, f.hashOf(t, id)) {
		t.Fatalf("user %s's PIN hash changed", id)
	}
}

func TestApply_SwitchOff_IgnoresPinSealed(t *testing.T) {
	for _, flag := range []string{"", "false"} {
		f := newRecheckFixture(t, flag)
		// A clash and a garbage seal: with the switch off neither matters.
		rec := f.setPIN(t, "b-1", rcPinA, "garbage")
		if rec.Code != http.StatusOK {
			t.Fatalf("flag %q: status %d (body %q)", flag, rec.Code, rec.Body.String())
		}
		if !auth.VerifyPIN(rcPinA, f.hashOf(t, "b-1")) {
			t.Fatalf("flag %q: hash not stored", flag)
		}
		if _, err := os.Stat(f.keys.Path()); err == nil {
			t.Fatalf("flag %q: the key was created/opened with the switch off", flag)
		}
	}
}

func TestApply_SwitchOn_HashOnly_StillApplies(t *testing.T) {
	var buf lockedBuffer
	t.Cleanup(logging.CaptureForTest(&buf))
	f := newRecheckFixture(t, "true")
	if rec := f.setPIN(t, "b-1", "8642", ""); rec.Code != http.StatusOK {
		t.Fatalf("status %d (body %q)", rec.Code, rec.Body.String())
	}
	if rec := f.setPIN(t, "c-1", "9753", ""); rec.Code != http.StatusOK {
		t.Fatalf("status %d (body %q)", rec.Code, rec.Body.String())
	}
	f.unchanged(t, "b-1", "8642")
	if n := strings.Count(buf.String(), "uniqueness not re-checked"); n != 1 {
		t.Fatalf("hash-only notice logged %d times for one till, want once:\n%s", n, buf.String())
	}
}

func TestApply_SwitchOn_SealedClash_409PinTaken_NoWrite(t *testing.T) {
	f := newRecheckFixture(t, "true")
	before := f.hashOf(t, "b-1")
	rec := f.setPIN(t, "b-1", rcPinA, f.seal(t, f.tillID, "set_pin", "b-1", rcPinA))
	wantSyncUserError(t, rec, http.StatusConflict, "pin_taken")
	if f.hashOf(t, "b-1") != before {
		t.Fatal("b-1's hash changed on a refused clash")
	}
	if n := proofAuditCount(t, f.dp, "user_pin_set_taken"); n != 1 {
		t.Fatalf("user_pin_set_taken audit rows = %d, want 1", n)
	}
	if n := proofAuditCount(t, f.dp, "user_pin_set"); n != 0 {
		t.Fatalf("user_pin_set audit rows = %d, want 0", n)
	}
}

func TestApply_SwitchOn_SealedUniquePIN_Applies(t *testing.T) {
	f := newRecheckFixture(t, "true")
	rec := f.setPIN(t, "b-1", "8642", f.seal(t, f.tillID, "set_pin", "b-1", "8642"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (body %q)", rec.Code, rec.Body.String())
	}
	f.unchanged(t, "b-1", "8642")
	if n := proofAuditCount(t, f.dp, "user_pin_set"); n != 1 {
		t.Fatalf("user_pin_set audit rows = %d, want 1", n)
	}
}

func TestApply_SwitchOn_OwnCurrentPIN_Passes(t *testing.T) {
	f := newRecheckFixture(t, "true")
	rec := f.setPIN(t, "a-1", rcPinA, f.seal(t, f.tillID, "set_pin", "a-1", rcPinA))
	if rec.Code != http.StatusOK {
		t.Fatalf("own PIN refused: status %d (body %q)", rec.Code, rec.Body.String())
	}
}

func TestApply_SwitchOn_InactiveHolderDoesNotClash(t *testing.T) {
	f := newRecheckFixture(t, "true")
	if _, err := f.dp.Db.Exec(`UPDATE users SET is_active = 0 WHERE id = 'a-1'`); err != nil {
		t.Fatal(err)
	}
	rec := f.setPIN(t, "b-1", rcPinA, f.seal(t, f.tillID, "set_pin", "b-1", rcPinA))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (body %q)", rec.Code, rec.Body.String())
	}
}

func TestApply_SwitchOn_HashMismatch_400(t *testing.T) {
	f := newRecheckFixture(t, "true")
	before := f.hashOf(t, "b-1")
	// Seal 1111 but send the hash of 2222.
	rec := f.setPIN(t, "b-1", "2222", f.seal(t, f.tillID, "set_pin", "b-1", "1111"))
	wantSyncUserError(t, rec, http.StatusBadRequest, "pin_mismatch")
	if f.hashOf(t, "b-1") != before {
		t.Fatal("hash changed on a mismatch")
	}
}

func TestApply_SwitchOn_BadPINFormat_400Mismatch(t *testing.T) {
	f := newRecheckFixture(t, "true")
	// A sealed value that is not a 4-8 digit PIN never stores (the hash is
	// of another, valid PIN: no valid hash of "12" exists).
	rec := f.setPIN(t, "b-1", "5678", f.seal(t, f.tillID, "set_pin", "b-1", "12"))
	wantSyncUserError(t, rec, http.StatusBadRequest, "pin_mismatch")
}

func TestApply_SwitchOn_UnopenableSeal_409KeyUnknown(t *testing.T) {
	f := newRecheckFixture(t, "true")
	good := f.seal(t, f.tillID, "set_pin", "b-1", "8642")
	parts := strings.Split(good, ".")
	wrongKid := strings.Join([]string{parts[0], "0000000000000000", parts[2], parts[3]}, ".")
	ct, _ := base64.RawURLEncoding.DecodeString(parts[3])
	ct[0] ^= 0xff
	tampered := strings.Join([]string{parts[0], parts[1], parts[2], base64.RawURLEncoding.EncodeToString(ct)}, ".")
	for name, sealed := range map[string]string{
		"wrong kid":       wrongKid,
		"tampered ct":     tampered,
		"other user AAD":  f.seal(t, f.tillID, "set_pin", "c-1", "8642"),
		"other till AAD":  f.seal(t, "some-other-till", "set_pin", "b-1", "8642"),
		"other op AAD":    f.seal(t, f.tillID, "create", "b-1", "8642"),
		"cloud-info seal": sealWithInfo(t, f, directivekey.Info, "8642"),
	} {
		before := f.hashOf(t, "b-1")
		wantSyncUserError(t, f.setPIN(t, "b-1", "8642", sealed), http.StatusConflict, "pin_key_unknown")
		if f.hashOf(t, "b-1") != before {
			t.Fatalf("%s: hash changed", name)
		}
	}
}

func sealWithInfo(t *testing.T, f *recheckFixture, info, pin string) string {
	t.Helper()
	rep := f.keys.Report()
	pub, _ := directivekey.ParsePublic(rep["kid"], rep["public_key"])
	s, err := directivekey.SealTo(pub, info, directivekey.LANPINAAD(f.tillID, "set_pin", "b-1"), []byte(pin))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestApply_SwitchOn_MalformedSeal_400Invalid(t *testing.T) {
	f := newRecheckFixture(t, "true")
	before := f.hashOf(t, "b-1")
	for _, bad := range []string{"not-a-seal", "v1.a.b.c", "v2.0000000000000000.AAAA.AAAA"} {
		wantSyncUserError(t, f.setPIN(t, "b-1", "8642", bad), http.StatusBadRequest, "invalid_pin_sealed")
	}
	if f.hashOf(t, "b-1") != before {
		t.Fatal("hash changed on a malformed seal")
	}
}

func TestApply_SwitchOn_OtherOpIgnoresPinSealed(t *testing.T) {
	f := newRecheckFixture(t, "true")
	rec := postSyncUserApplyTLS(f.mux, applyBody(t, syncUserApplyRequest{
		Op: "set_role", UserID: "b-1", Role: "manager", PinSealed: "garbage", ActorID: "adm-1",
	}), syncUsersBearer)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (body %q)", rec.Code, rec.Body.String())
	}
}

func TestApply_SwitchOn_ForbiddenActor_RefusedBeforeOpen(t *testing.T) {
	f := newRecheckFixture(t, "true")
	calls := 0
	prev := pinRecheckVerify
	pinRecheckVerify = func(pin, hash string) bool { calls++; return prev(pin, hash) }
	t.Cleanup(func() { pinRecheckVerify = prev })
	// A cashier may not set another user's PIN: refused before any open, so
	// the answer is never a "taken" oracle for the actor.
	rec := postSyncUserApplyTLS(f.mux, applyBody(t, syncUserApplyRequest{
		Op: "set_pin", UserID: "b-1", PinHash: mustHashPIN(rcPinA), PinSealed: f.seal(t, f.tillID, "set_pin", "b-1", rcPinA), ActorID: "c-1",
	}), syncUsersBearer)
	wantSyncUserError(t, rec, http.StatusForbidden, "forbidden")
	if calls != 0 {
		t.Fatalf("uniqueness loop ran %d times for a forbidden actor", calls)
	}
}

// AC11: the loop runs with no SQLite write transaction open.
func TestApply_RecheckRunsWithNoWriteTx(t *testing.T) {
	f := newRecheckFixture(t, "true")
	var writeErr error
	ran := false
	prev := pinRecheckVerify
	pinRecheckVerify = func(pin, hash string) bool {
		if !ran {
			ran = true
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			writeErr = f.dp.Settings.Set(ctx, "test.recheck_probe", "x")
		}
		return prev(pin, hash)
	}
	t.Cleanup(func() { pinRecheckVerify = prev })
	rec := f.setPIN(t, "b-1", "8642", f.seal(t, f.tillID, "set_pin", "b-1", "8642"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (body %q)", rec.Code, rec.Body.String())
	}
	if !ran {
		t.Fatal("the uniqueness loop never ran")
	}
	if writeErr != nil {
		t.Fatalf("a write during the loop failed (a write lock was held): %v", writeErr)
	}
}

func TestPINWriteLock_ConcurrentSealedApplies_OnlyOneWins(t *testing.T) {
	f := newRecheckFixture(t, "true")
	const pin = "5566"
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i, id := range []string{"b-1", "c-1"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = f.setPIN(t, id, pin, f.seal(t, f.tillID, "set_pin", id, pin)).Code
		}()
	}
	wg.Wait()
	ok, taken := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
			taken++
		}
	}
	if ok != 1 || taken != 1 {
		t.Fatalf("status codes %v, want exactly one 200 and one 409", codes)
	}
}

// A hash-only apply with the switch on also takes the lock, so it cannot
// slip between a sealed check and its write.
func TestPINWriteLock_HeldHashOnlyApplyWaits(t *testing.T) {
	f := newRecheckFixture(t, "true")
	// Released on Fatal too, or a regression would hang every later test.
	release := mustLockPINWrite(t)
	var once sync.Once
	unlock := func() { once.Do(release) }
	t.Cleanup(unlock)
	done := make(chan int, 1)
	go func() { done <- f.setPIN(t, "b-1", "8642", "").Code }()
	select {
	case c := <-done:
		t.Fatalf("hash-only apply finished (%d) while the PIN-write lock was held", c)
	case <-time.After(150 * time.Millisecond):
	}
	unlock()
	select {
	case c := <-done:
		if c != http.StatusOK {
			t.Fatalf("status %d after release", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("apply still blocked after release")
	}
}

// The main till's own users page shares the PIN-write lock (ut-docs#7417).
func TestUsersPageSetPIN_LocalTakesPINWriteLock(t *testing.T) {
	mux, _, dp := newAuthTestMux(t)
	insertTestUserWithPIN(t, dp.Db, "adm-1", "adm1", "Admin One", "admin", mustHashPIN("7391"))
	insertTestUserWithPIN(t, dp.Db, "c-1", "cara", "Cara", "cashier", mustHashPIN("1357"))

	// Released on Fatal too, or a regression would hang every later test.
	release := mustLockPINWrite(t)
	var once sync.Once
	unlock := func() { once.Do(release) }
	t.Cleanup(unlock)
	done := make(chan int, 1)
	go func() {
		done <- postForm(mux, "/api/users/c-1/pin", url.Values{"pin": {"8642"}}, &admin1).Code
	}()
	select {
	case c := <-done:
		t.Fatalf("users page finished (%d) while the PIN-write lock was held", c)
	case <-time.After(150 * time.Millisecond):
	}
	unlock()
	select {
	case c := <-done:
		if c != http.StatusOK {
			t.Fatalf("status %d after release", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("users page still blocked after release")
	}
	if !auth.VerifyPIN("8642", mustGetUser(t, dp, "c-1").PinHash) {
		t.Fatal("PIN not stored")
	}
}

// mustLockPINWrite takes the PIN-write lock, blocking (test helper).
func mustLockPINWrite(t *testing.T) func() {
	t.Helper()
	u, err := auth.LockPINWriteCtx(context.Background())
	if err != nil {
		t.Fatalf("LockPINWriteCtx: %v", err)
	}
	return u
}
