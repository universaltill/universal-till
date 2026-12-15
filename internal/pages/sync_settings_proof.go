package pages

import (
	"net/http"
	"sort"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// Operator proof on POST /api/sync/settings/apply (ut-docs#7905, ADR-0115
// §1 amendment 2026-12-11), the sibling of sync_users_proof.go. With
// settings.apply_elevation_required on, the PIN of the operator holding
// "settings" (the approver when approver_id is set, else the actor) must
// arrive as actor_pin over pinned TLS; the same checkOperatorProof and the
// same per-till limiter as users/apply decide it. Nothing here logs or
// audits the PIN, a value or the body: refusal audits name keys only.

// maxProofAuditKeys bounds the key names one refused-proof audit row keeps.
const maxProofAuditKeys = 32

// enforceSettingsOperatorProof answers a refused proof and reports whether
// the request may go on. prover is the holder (approver, else actor).
func enforceSettingsOperatorProof(w http.ResponseWriter, r *http.Request, posRepo *data.POSRepo,
	till data.TillRow, prover data.UserRow, in syncSettingsApplyRequest) bool {
	ref := checkOperatorProof(r.TLS != nil, till.ID, prover, in.ActorPIN, userApplyProofLimiter)
	if ref == nil {
		return true
	}
	ctx := r.Context()
	now := time.Now().UTC().Format(time.RFC3339)
	if ref.Counted {
		// Key names are caller-supplied: cap their count and length so a
		// refused row stays small (review L4; #7416 caps at 64 bytes).
		keys := make([]string, 0, min(len(in.Settings), maxProofAuditKeys))
		for _, s := range in.Settings {
			k := s.Key
			if len(k) > maxAuditEntityIDLen {
				k = k[:maxAuditEntityIDLen]
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) > maxProofAuditKeys {
			keys = keys[:maxProofAuditKeys]
		}
		payload := map[string]any{"via": "till-sync", "till": till.Name, "keys": keys, "code": ref.Code}
		if in.ApproverID != "" {
			payload["actor"] = in.ActorID
		}
		_ = posRepo.InsertAudit(ctx, nil, prover.ID, "settings", prover.ID, "settings_apply_proof_refused", payload, now, "")
	}
	if ref.LockedNow {
		_ = posRepo.InsertAudit(ctx, nil, "system", "settings", prover.ID, "settings_apply_proof_locked_out",
			map[string]any{"via": "till-sync", "till": till.Name}, now, "")
		logging.L().Warnf("sync settings: till %s locked out of operator proofs after repeated wrong PINs", till.Name)
	}
	logging.L().Infof("sync settings: change by %s refused (%s), from %s", prover.ID, ref.Code, till.Name)
	writeProofRefusal(w, ref)
	return false
}
