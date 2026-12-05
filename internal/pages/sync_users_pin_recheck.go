package pages

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/logging"
)

// Refusal codes on the wire (reference/till-user-directives.md §9).
const (
	pinCodeSealedInvalid = "invalid_pin_sealed" // 400: not the v1 wire form
	pinCodeKeyUnknown    = "pin_key_unknown"    // 409: does not open for this till/op/user
	pinCodeMismatch      = "pin_mismatch"       // 400: bad format, or does not verify against pin_hash
	pinCodeTaken         = "pin_taken"          // 409: another active user holds it
	pinCodeBusy          = "pin_write_busy"     // 503: PIN-write lock not free within pinWriteWait
)

// pinWriteWait bounds how long a remote PIN write waits for the PIN-write
// lock (review r1 M2); a var so tests can shorten it.
var pinWriteWait = 10 * time.Second

// pinRecheckVerify is the uniqueness loop's PIN check (tests count and
// observe calls).
var pinRecheckVerify = auth.VerifyPIN

// pinRecheckSkipped records the paired tills already logged for sending a
// set_pin without pin_sealed while the switch is on.
var pinRecheckSkipped sync.Map

// recheckSealedPIN opens in.PinSealed for (tillID, "set_pin", target.ID),
// checks the PIN's format, that it verifies against in.PinHash, and that no
// other active user with a PIN holds it (ut-docs#7417, ADR-0115 §1
// amendment 2026-12-05; same rule as the cloud directive's
// sealedPINToHash). It returns "" when the PIN may be stored, else the
// refusal code; err is only a DB read failure. The caller holds
// auth.LockPINWrite and has no transaction open. It never returns or logs
// the PIN.
func recheckSealedPIN(ctx context.Context, keys *directivekey.Store, repo *data.AuthRepo, tillID string, target data.UserRow, in syncUserApplyRequest) (code string, err error) {
	pt, oerr := keys.OpenSealed(in.PinSealed, directivekey.LANPINInfo, directivekey.LANPINAAD(tillID, "set_pin", target.ID))
	if oerr != nil {
		if errors.Is(oerr, directivekey.ErrMalformed) {
			return pinCodeSealedInvalid, nil
		}
		return pinCodeKeyUnknown, nil
	}
	pin := string(pt)
	if auth.ValidatePINFormat(pin) != nil || !auth.VerifyPIN(pin, in.PinHash) {
		return pinCodeMismatch, nil
	}
	others, err := repo.ListActiveUsersWithPIN(ctx)
	if err != nil {
		return "", err
	}
	for _, o := range others {
		if o.ID != target.ID && pinRecheckVerify(pin, o.PinHash) {
			return pinCodeTaken, nil
		}
	}
	return "", nil
}

// setPINLocked is the apply handler's PIN write: take the PIN-write lock
// (bounded by pinWriteWait and ctx), with the switch on re-check a sealed
// PIN, then store the hash. The lock is released by defer, so a panic
// cannot leave it held (review r1 M1). code is a refusal code (pinCodeBusy
// included); stage names the failing step when err is set.
func setPINLocked(ctx context.Context, recheck bool, repo *data.AuthRepo, till data.TillRow, target data.UserRow, in syncUserApplyRequest) (code, stage string, err error) {
	if recheck {
		wctx, cancel := context.WithTimeout(ctx, pinWriteWait)
		unlock, lerr := auth.LockPINWriteCtx(wctx)
		cancel()
		if lerr != nil {
			return pinCodeBusy, "", nil
		}
		defer unlock()
		if in.PinSealed == "" {
			if _, seen := pinRecheckSkipped.LoadOrStore(till.ID, true); !seen {
				logging.L().Infof("sync users: set_pin from %s arrived without pin_sealed while users.apply_pin_recheck is on: uniqueness not re-checked (ut-docs#7417)", till.Name)
			}
		} else {
			code, err := recheckSealedPIN(ctx, directiveKeyStore(), repo, till.ID, target, in)
			if err != nil {
				return "", "pin recheck", err
			}
			if code != "" {
				return code, "", nil
			}
		}
	}
	if err := repo.SetUserPIN(ctx, target.ID, in.PinHash); err != nil {
		return "", "set pin", err
	}
	return "", "", nil
}
