package pages

import (
	"context"
	"errors"
	"sync"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/directivekey"
)

// Refusal codes on the wire (reference/till-user-directives.md §9).
const (
	pinCodeSealedInvalid = "invalid_pin_sealed" // 400: not the v1 wire form
	pinCodeKeyUnknown    = "pin_key_unknown"    // 409: does not open for this till/op/user
	pinCodeMismatch      = "pin_mismatch"       // 400: bad format, or does not verify against pin_hash
	pinCodeTaken         = "pin_taken"          // 409: another active user holds it
)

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
