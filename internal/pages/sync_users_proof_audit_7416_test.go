package pages

import (
	"net/http"
	"strings"
	"testing"
)

// ut-docs#7416 (L2): the refusal audit never stores a caller-supplied,
// oversized user_id as its entity; it falls back to the actor id.
func TestSyncUsersProof_RefusalAuditEntityIsBounded_7416(t *testing.T) {
	mux, dp := newSyncUsersTestDeps(t)
	setProofFlag(t, dp, "true")
	useProofLimiter(t)

	long := strings.Repeat("x", 16000)
	body := applyBody(t, syncUserApplyRequest{Op: "set_role", UserID: long, Role: "manager", ActorID: "adm-1", ActorPIN: "0000"})
	if rec := postSyncUserApplyTLS(mux, body, syncUsersBearer); rec.Code != http.StatusForbidden {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	var entity string
	if err := dp.Db.QueryRow(`SELECT entity_id FROM audit_log WHERE action = 'user_apply_proof_refused'`).Scan(&entity); err != nil {
		t.Fatal(err)
	}
	if entity != "adm-1" {
		t.Fatalf("audit entity = %d bytes %.20q, want actor id adm-1", len(entity), entity)
	}

	// A plausible id is still used.
	body = applyBody(t, syncUserApplyRequest{Op: "set_role", UserID: "c-1", Role: "manager", ActorID: "adm-1", ActorPIN: "0000"})
	postSyncUserApplyTLS(mux, body, syncUsersBearer)
	var n int
	_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'user_apply_proof_refused' AND entity_id = 'c-1'`).Scan(&n)
	if n != 1 {
		t.Fatalf("plausible user id not used as entity (%d rows)", n)
	}
}
