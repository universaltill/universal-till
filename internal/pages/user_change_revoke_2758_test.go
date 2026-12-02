package pages

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#2758 (ADR-0115 §3 amendment): an additional till revokes a user's
// sessions on the admin pull that changes the user's pin_hash, is_active or
// role, or removes the user, when sync.user_change_nudge is on. The pull is
// the correctness path; the main till's nudge only makes it prompt.

type revokeEnv struct {
	primary *pullTestPrimary
	replica *common.Deps
	client  *http.Client
	logs    *lockedBuf
}

// newRevokeEnv has a main till with five users and an additional till that
// has already pulled them and holds one live session per user.
func newRevokeEnv(t *testing.T, flagOn bool) *revokeEnv {
	t.Helper()
	p := newPullTestPrimary(t)
	for _, u := range []string{
		`('u-pin', 'pinny', 'Pin Person', 'hash-old', 'cashier', 1)`,
		`('u-act', 'actor', 'Act Person', 'hash-a', 'cashier', 1)`,
		`('u-role', 'roley', 'Role Person', 'hash-r', 'cashier', 1)`,
		`('u-name', 'namey', 'Name Person', 'hash-n', 'cashier', 1)`,
		`('u-gone', 'goney', 'Gone Person', 'hash-g', 'cashier', 1)`,
	} {
		if _, err := p.dp.Db.Exec(`INSERT INTO users (id, username, display_name, pin_hash, role, is_active) VALUES ` + u); err != nil {
			t.Fatal(err)
		}
	}
	r := newPullTestReplica(t, p.server.URL)
	if flagOn {
		if err := r.Settings.Set(t.Context(), common.KeyUserChangeNudge, "true"); err != nil {
			t.Fatal(err)
		}
	}
	logs := &lockedBuf{}
	t.Cleanup(logging.CaptureForTest(logs))
	e := &revokeEnv{primary: p, replica: r, client: &http.Client{Timeout: 5 * time.Second}, logs: logs}
	e.pull(t)
	for _, id := range []string{"u-pin", "u-act", "u-role", "u-name", "u-gone"} {
		if _, err := data.NewAuthRepo(r.Db).InsertSession(t.Context(), "tok-"+id, id, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *revokeEnv) pull(t *testing.T) {
	t.Helper()
	syncPullTick(t.Context(), e.replica, e.client, func(context.Context) {})
}

func (e *revokeEnv) revoked(t *testing.T, id string) bool {
	t.Helper()
	var at sql.NullString
	if err := e.replica.Db.QueryRow(`SELECT revoked_at FROM sessions WHERE token_hash = ?`, "tok-"+id).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at.Valid
}

func (e *revokeEnv) mainExec(t *testing.T, q string) {
	t.Helper()
	if _, err := e.primary.dp.Db.Exec(q); err != nil {
		t.Fatal(err)
	}
}

func TestPullRevoke_FlagOn_RevokesOnlyUsersWhoseSignInChanged(t *testing.T) {
	e := newRevokeEnv(t, true)
	e.mainExec(t, `UPDATE users SET pin_hash = 'hash-NEW-secret' WHERE id = 'u-pin'`)
	e.mainExec(t, `UPDATE users SET is_active = 0 WHERE id = 'u-act'`)
	e.mainExec(t, `UPDATE users SET role = 'manager' WHERE id = 'u-role'`)
	e.mainExec(t, `UPDATE users SET display_name = 'Renamed Person' WHERE id = 'u-name'`)
	e.mainExec(t, `DELETE FROM users WHERE id = 'u-gone'`)
	e.pull(t)

	for id, want := range map[string]bool{"u-pin": true, "u-act": true, "u-role": true, "u-gone": true, "u-name": false} {
		if got := e.revoked(t, id); got != want {
			t.Errorf("session of %s revoked = %v, want %v", id, got, want)
		}
	}
	// Audit: one row per revoked user, ids only.
	var n int
	if err := e.replica.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'user_sessions_revoked_by_pull'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Fatalf("user_sessions_revoked_by_pull audit rows = %d, want 4", n)
	}
	// Never a hash in the log or the audit table.
	logs := e.logs.String()
	var audit string
	rows, _ := e.replica.Db.Query(`SELECT COALESCE(data_json,'') || action || entity_id FROM audit_log`)
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		audit += s
	}
	rows.Close()
	for _, secret := range []string{"hash-NEW-secret", "hash-old"} {
		if strings.Contains(logs, secret) || strings.Contains(audit, secret) {
			t.Fatalf("log or audit carries a PIN hash %q:\n%s", secret, logs)
		}
	}
}

func TestPullRevoke_FlagOn_NoUserChangeRevokesNothing(t *testing.T) {
	e := newRevokeEnv(t, true)
	e.mainExec(t, `UPDATE users SET display_name = 'Renamed Person' WHERE id = 'u-name'`) // forces a changed bundle
	e.pull(t)
	for _, id := range []string{"u-pin", "u-act", "u-role", "u-name", "u-gone"} {
		if e.revoked(t, id) {
			t.Errorf("session of %s revoked by a pull with no sign-in change", id)
		}
	}
}

func TestPullRevoke_FlagOff_NoBehaviourChange(t *testing.T) {
	e := newRevokeEnv(t, false)
	e.mainExec(t, `UPDATE users SET pin_hash = 'hash-NEW' WHERE id = 'u-pin'`)
	e.mainExec(t, `UPDATE users SET is_active = 0 WHERE id = 'u-act'`)
	e.mainExec(t, `DELETE FROM users WHERE id = 'u-gone'`)
	e.pull(t)
	for _, id := range []string{"u-pin", "u-act", "u-role", "u-name", "u-gone"} {
		if e.revoked(t, id) {
			t.Errorf("flag off: session of %s revoked", id)
		}
	}
	var n int
	_ = e.replica.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'user_sessions_revoked_by_pull'`).Scan(&n)
	if n != 0 {
		t.Fatalf("flag off wrote %d revoke audit rows", n)
	}
	// The user data itself still converged.
	var h string
	_ = e.replica.Db.QueryRow(`SELECT pin_hash FROM users WHERE id = 'u-pin'`).Scan(&h)
	if h != "hash-NEW" {
		t.Fatalf("replica pin_hash = %q, want hash-NEW (the pull applies the change either way)", h)
	}
}

// A replica that missed the nudge (offline) converges on its next poll,
// including the revoke: no link is involved in this test at all.
func TestPullRevoke_MissedNudgeConvergesOnNextPoll(t *testing.T) {
	e := newRevokeEnv(t, true)
	e.mainExec(t, `UPDATE users SET pin_hash = 'hash-NEW' WHERE id = 'u-pin'`)
	if e.revoked(t, "u-pin") {
		t.Fatal("nothing pulled yet: the session must still be live")
	}
	e.pull(t) // the next poll
	if !e.revoked(t, "u-pin") {
		t.Fatal("the next poll must revoke the session")
	}
}
