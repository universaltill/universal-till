package pages

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Users and PINs write-through, additional-till side (ADR-0115 §1,
// ut-docs#2755). users_page.go's create / PIN / active / role /
// promote-super-admin handlers and auth_page.go's own-PIN change keep every
// local validation and permission check they had, then -- on a till that
// follows a main till -- send the change to the main till's
// /api/sync/users/apply (sync_users.go) instead of writing locally. The PIN
// is hashed HERE and only the hash travels (the LAN link is not TLS yet;
// the hash already reaches every till in the admin bundle).
//
// Main till answers 200 -> the answered row (plus the hash this till sent)
// is mirrored into the local users table so the change is visible at once;
// the next admin-bundle pull writes the same values. ANY failure --
// unreachable, timeout, non-200, bad body, no bearer yet -- refuses the
// change with NO local write. This deliberately differs from ADR-0093's
// held-sale local fallback: a local-only user edit is guaranteed to be
// reverted by the next pull, so a fallback would only hide the loss. This
// is an admin screen; checkout never depends on it (offline-first).

// userSyncTimeout bounds one write-through: an admin-only screen, not the
// checkout path (heldSaleProxyClient's 800ms), so it can wait out a busy LAN.
const userSyncTimeout = 5 * time.Second

// userSyncProxyClient is the additional-till -> main-till client.
var userSyncProxyClient = lantls.NewPeerClient(userSyncTimeout)

// errUserSync is a failed write-through. Code is the main till's refusal
// code on a 4xx answer; "" means the main till could not be reached or its
// answer could not be used.
type errUserSync struct {
	Status int
	Code   string
}

func (e *errUserSync) Error() string {
	if e.Code == "" {
		return "main till unreachable"
	}
	return "main till refused the change: " + e.Code
}

// userSyncRefusalKeys maps a main-till refusal code to the existing
// users-page error key an operator already knows for it. Anything else is
// the generic "can't reach the main till" message.
var userSyncRefusalKeys = map[string]string{
	"username_taken":   "users.error.create",
	"last_admin":       "users.error.last_admin",
	"last_super_admin": "users.error.last_super_admin",
	"invalid_role":     "users.error.role",
	"required":         "users.error.required",
	// ut-docs#7416: the main till wants the operator's PIN as proof.
	"operator_proof_required": "users.error.main_till_proof_required",
	"operator_proof_invalid":  "users.error.main_till_proof_invalid",
	"operator_proof_locked":   "users.error.main_till_proof_locked",
	"tls_required":            "users.error.main_till_tls_required",
	// ut-docs#7417: the main till re-checked the sealed PIN and another
	// active user holds it (the replica's own mirror was stale). Nothing
	// else of the sealed-PIN refusals is mapped: they read as unreachable.
	"pin_taken": "users.error.pin_taken",
}

// elevationProofPIN is the PIN to send as actor_pin: the override PIN of an
// elevated request (the approver is the actor), nothing otherwise.
func elevationProofPIN(elev elevationCheck, overridePIN string) string {
	if elev.Outcome == elevated {
		return overridePIN
	}
	return ""
}

// userSyncForbidden reports whether the main till refused the change
// because the actor may not make it (its "forbidden" code). Callers answer
// that with a 403, exactly as their own local permission refusals do,
// rather than an inline message.
func userSyncForbidden(err error) bool {
	var se *errUserSync
	return errors.As(err, &se) && se.Code == "forbidden"
}

// respondUserSyncError answers a failed write-through on the users page:
// 403 for a main-till permission refusal, the mapped inline message for
// anything else.
func respondUserSyncError(w http.ResponseWriter, r *http.Request, err error) {
	if userSyncForbidden(err) {
		http.Error(w, "forbidden by the main till", http.StatusForbidden)
		return
	}
	usersRespondError(w, r, userSyncErrorKey(err))
}

// userSyncErrorKey is the translated error key to show for a failed
// write-through.
func userSyncErrorKey(err error) string {
	var se *errUserSync
	if errors.As(err, &se) {
		if key, ok := userSyncRefusalKeys[se.Code]; ok {
			return key
		}
	}
	return "users.error.main_till_unreachable"
}

// tillFollowsMain reports whether user changes on this till must go
// through the main till -- the same "sync.primary_url is set" test the
// catalog pages' requirePrimary uses. A till with the URL but no bearer
// yet still follows a main till: its changes are refused, not kept locally.
func tillFollowsMain(ctx context.Context, d *common.Deps) bool {
	return d.SyncPrimaryURL(ctx) != ""
}

// postUsersApply POSTs one change to the main till's /api/sync/users/apply
// and decodes the 200 answer's "data" into out. On any failure it returns an
// *errUserSync (Code set only for a 4xx refusal). Never logs the body: it
// can carry a PIN hash or a payee name.
func postUsersApply(ctx context.Context, d *common.Deps, client *http.Client, in syncUserApplyRequest, out any) error {
	unreachable := &errUserSync{}
	base, bearer, ok := replicaSyncTarget(ctx, d)
	if !ok {
		logging.L().Infof("user sync: %s refused — this till has no sync bearer for its main till yet", in.Op)
		return unreachable
	}
	if in.ActorPIN != "" {
		if !lantls.PeerPinned(ctx) {
			// ut-docs#7416: a PIN never goes over a link that is not pinned TLS.
			in.ActorPIN = ""
			logging.L().Infof("user sync: %s sent without an operator PIN — the link to the main till is not pinned TLS", in.Op)
		} else {
			ctx = lantls.WithTLSRequired(ctx)
		}
	}
	payload, err := json.Marshal(in)
	if err != nil {
		return unreachable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/sync/users/apply", bytes.NewReader(payload))
	if err != nil {
		return unreachable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, lantls.ErrTLSRequired) {
			logging.L().Infof("user sync: %s not sent — the link to the main till is not pinned TLS", in.Op)
			return &errUserSync{Code: "tls_required"}
		}
		logging.L().Infof("user sync: main till unreachable on %s (%v) — change refused", in.Op, err)
		return unreachable
	}
	defer resp.Body.Close()
	var env struct {
		Data  json.RawMessage `json:"data"`
		Error *syncUserError  `json:"error"`
	}
	decodeErr := json.NewDecoder(resp.Body).Decode(&env)
	if resp.StatusCode != http.StatusOK {
		se := &errUserSync{Status: resp.StatusCode}
		// Only a 4xx is the main till's decision about this change; a 5xx
		// or a proxy's page is "couldn't get an answer".
		if decodeErr == nil && env.Error != nil && resp.StatusCode < 500 {
			se.Code = env.Error.Code
		}
		logging.L().Infof("user sync: main till answered %s on %s (code %q) — change refused", resp.Status, in.Op, se.Code)
		return se
	}
	if decodeErr != nil || len(env.Data) == 0 || json.Unmarshal(env.Data, out) != nil {
		logging.L().Infof("user sync: unusable main-till answer on %s — change refused", in.Op)
		return unreachable
	}
	return nil
}

// applyUserOnMain POSTs one change to the main till. On success it returns
// the answered row; on any failure an *errUserSync.
func applyUserOnMain(ctx context.Context, d *common.Deps, client *http.Client, in syncUserApplyRequest) (syncUserRow, error) {
	var row syncUserRow
	if err := postUsersApply(ctx, d, client, in, &row); err != nil {
		return syncUserRow{}, err
	}
	if row.ID == "" {
		logging.L().Infof("user sync: unusable main-till answer on %s — change refused", in.Op)
		return syncUserRow{}, &errUserSync{}
	}
	return row, nil
}

// userWriteThrough sends one change to the main till and, once it answered
// 200, mirrors the answered row into the local users table, with the hash
// this till sent when the change carried one. The mirror is best-effort (a
// failure is logged; the main till holds the change and the next pull
// lands it) -- the main till's answer is what makes the change real.
func userWriteThrough(ctx context.Context, d *common.Deps, repo *data.AuthRepo, in syncUserApplyRequest) (data.UserRow, error) {
	return userWriteThroughWith(ctx, d, repo, userSyncProxyClient, in)
}

// userWriteThroughWith is userWriteThrough with the client to use.
func userWriteThroughWith(ctx context.Context, d *common.Deps, repo *data.AuthRepo, client *http.Client, in syncUserApplyRequest) (data.UserRow, error) {
	row, err := applyUserOnMain(ctx, d, client, in)
	if err != nil {
		return data.UserRow{}, err
	}
	u := data.UserRow{
		ID:          row.ID,
		Username:    row.Username,
		DisplayName: row.DisplayName,
		Role:        row.Role,
		PinHash:     in.PinHash,
		IsActive:    row.Active,
	}
	if err := repo.MirrorUser(ctx, u); err != nil {
		logging.L().Errorf("user sync: local mirror of user %s failed (the main till holds the change; the next pull lands it): %v", u.ID, err)
	}
	return u, nil
}

// applyPayeeOnMain asks the main till to ensure a payee (op ensure_payee,
// ut-docs#7310). An answer that is not an inactive, PIN-less payee row with
// an id is unusable, like any other bad answer: never trusted.
func applyPayeeOnMain(ctx context.Context, d *common.Deps, client *http.Client, label, actorID string) (syncPayeeAnswer, error) {
	var row syncPayeeAnswer
	in := syncUserApplyRequest{Op: "ensure_payee", DisplayName: label, ActorID: actorID}
	if err := postUsersApply(ctx, d, client, in, &row); err != nil {
		return syncPayeeAnswer{}, err
	}
	if row.ID == "" || row.Role != data.PayeeRole || row.Active || row.HasPIN {
		logging.L().Infof("user sync: unusable main-till answer on ensure_payee — change refused")
		return syncPayeeAnswer{}, &errUserSync{}
	}
	return row, nil
}

// payeeWriteThrough sends a payee create to the main till and, once it
// answered, stores the answered payee locally under the main till's id so
// the payout can name it at once. Unlike userWriteThrough the mirror is NOT
// best-effort: answering 200 with an id this till lacks would make the
// payout fail confusingly. A failed mirror leaves the main till's row in
// place; a retry reuses it (created:false).
func payeeWriteThrough(ctx context.Context, d *common.Deps, repo *data.AuthRepo, label, actorID string) (id, name string, created bool, err error) {
	row, err := applyPayeeOnMain(ctx, d, userSyncProxyClient, label, actorID)
	if err != nil {
		return "", "", false, err
	}
	if err := repo.MirrorPayee(ctx, row.ID, row.DisplayName); err != nil {
		return "", "", false, &payeeMirrorError{err}
	}
	return row.ID, row.DisplayName, row.Created, nil
}

// payeeMirrorError marks a local-mirror failure after the main till
// answered, so the handler answers 500 rather than a refusal sentence.
type payeeMirrorError struct{ err error }

func (e *payeeMirrorError) Error() string { return "payee mirror: " + e.err.Error() }
func (e *payeeMirrorError) Unwrap() error { return e.err }

// payeeSyncRefusal maps a failed payee write-through to the status and
// locale key answered on this till. Anything the main till did not decide
// itself (old main till's invalid_op, replica, 5xx, timeout, no bearer, bad
// body) is the "can't create on the main till" sentence -- never a local
// write. 409, not 503: the page's JS shows the server's sentence only for
// status < 500.
func payeeSyncRefusal(err error) (status int, key string) {
	var se *errUserSync
	if errors.As(err, &se) {
		switch se.Code {
		case "payee_name_held":
			return http.StatusConflict, "reports.tips.payee_name_held"
		case "payee_key_held":
			return http.StatusConflict, "reports.tips.payee_key_held"
		case "payee_name_invalid":
			return http.StatusBadRequest, "reports.tips.payee_name_invalid"
		case "forbidden", "unknown_actor":
			return http.StatusForbidden, "reports.tips.payee_forbidden"
		}
	}
	return http.StatusConflict, "reports.tips.payee_main_till_unreachable"
}
