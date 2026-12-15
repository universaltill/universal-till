package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"
)

// AuthRepo owns the SQL for operator authentication: users' PIN credentials
// and the sessions table (docs: architecture/pos-auth.md).
type AuthRepo struct {
	db *sql.DB

	// permMu guards perm, the in-memory role_permissions bitmask
	// HasPermission answers from (ADR-0128 §6, ut-docs#3166).
	permMu sync.Mutex
	perm   *permBitmask
}

func NewAuthRepo(db *sql.DB) *AuthRepo {
	return &AuthRepo{db: db}
}

// UserRow is an operator as auth and the users admin page need it.
type UserRow struct {
	ID          string
	Username    string
	DisplayName string
	Role        string
	PinHash     string
	IsActive    bool
	// Retired: the stored username carried the "~<id>" release mangle (a
	// payee kept by a till join, or removed); Username shows it stripped.
	Retired bool
}

// SessionRow is a resolved session joined with its user.
type SessionRow struct {
	SessionID   string
	UserID      string
	Username    string
	DisplayName string
	Role        string
	ExpiresAt   time.Time
	LastSeenAt  time.Time
}

const userCols = `id, username, display_name, role, COALESCE(pin_hash, ''), is_active`

func scanUser(scan func(dest ...any) error) (UserRow, error) {
	var u UserRow
	var active int
	if err := scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.PinHash, &active); err != nil {
		return UserRow{}, err
	}
	u.IsActive = active != 0
	// ut-docs#1610: single scan choke point for ListUsers (the admin page
	// shows retired accounts too), GetUser and ListActiveUsersWithPIN — undo
	// admin-sync's "<username>~<id>" retire mangle before it can be displayed.
	stripped := stripRetireMangle(u.ID, u.Username)
	u.Retired = stripped != u.Username
	u.Username = stripped
	return u, nil
}

// ListUsers returns every user (the admin page shows inactive ones too).
func (r *AuthRepo) ListUsers(ctx context.Context) ([]UserRow, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY username`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()
	var out []UserRow
	for rows.Next() {
		u, err := scanUser(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ListActiveUsersWithPIN returns active users that can log in. PIN-only login
// verifies the entered PIN against each candidate's hash.
func (r *AuthRepo) ListActiveUsersWithPIN(ctx context.Context) ([]UserRow, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+userCols+` FROM users WHERE is_active = 1 AND role != 'payee' AND pin_hash IS NOT NULL AND pin_hash != ''`)
	if err != nil {
		return nil, fmt.Errorf("list login users: %w", err)
	}
	defer rows.Close()
	var out []UserRow
	for rows.Next() {
		u, err := scanUser(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// GetUser returns one user by id.
func (r *AuthRepo) GetUser(ctx context.Context, id string) (UserRow, bool, error) {
	u, err := scanUser(r.db.QueryRowContext(ctx,
		`SELECT `+userCols+` FROM users WHERE id = ?`, id).Scan)
	if err == sql.ErrNoRows {
		return UserRow{}, false, nil
	}
	if err != nil {
		return UserRow{}, false, fmt.Errorf("get user: %w", err)
	}
	return u, true, nil
}

// CreateUser inserts an operator (no PIN yet — set it separately).
func (r *AuthRepo) CreateUser(ctx context.Context, username, displayName, role string) (string, error) {
	if role == PayeeRole || isPayeeUsername(username) {
		return "", errPayeeReserved
	}
	id := uuid.NewString()
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO users (id, username, display_name, role, is_active) VALUES (?, ?, ?, ?, 1)`,
		id, username, displayName, role)
	if err != nil {
		return "", fmt.Errorf("create user: %w", err)
	}
	return id, nil
}

// UsernameTaken reports whether a user row already holds username (the
// users.username UNIQUE constraint). The main till checks it before a
// written-through create (ADR-0115 §1) so a duplicate is answered as a
// business refusal rather than a raw constraint error.
func (r *AuthRepo) UsernameTaken(ctx context.Context, username string) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE username = ?`, username).Scan(&n); err != nil {
		return false, fmt.Errorf("username taken: %w", err)
	}
	return n > 0, nil
}

// MirrorUser lands a row the main till just applied into this till's own
// users table (ADR-0115 §1), so an additional till shows the change at once
// instead of after its next admin-bundle pull -- which would write exactly
// the same values. Insert on a new id (the main till assigned it), update
// on a known one. An empty PinHash means "no hash in this change": NULL on
// insert (a new user has no PIN yet, same as CreateUser), the stored hash
// left alone on update.
func (r *AuthRepo) MirrorUser(ctx context.Context, u UserRow) error {
	if u.Role == PayeeRole || isPayeeUsername(u.Username) {
		return errPayeeReserved
	}
	if cur, found, err := r.GetUser(ctx, u.ID); err != nil {
		return err
	} else if found && cur.Role == PayeeRole {
		return errPayeeReserved
	}
	active := 0
	if u.IsActive {
		active = 1
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO users (id, username, display_name, role, pin_hash, is_active)
		 VALUES (?, ?, ?, ?, NULLIF(?, ''), ?)
		 ON CONFLICT(id) DO UPDATE SET
		   username = excluded.username,
		   display_name = excluded.display_name,
		   role = excluded.role,
		   pin_hash = COALESCE(excluded.pin_hash, users.pin_hash),
		   is_active = excluded.is_active`,
		u.ID, u.Username, u.DisplayName, u.Role, u.PinHash, active)
	if err != nil {
		return fmt.Errorf("mirror user %s: %w", u.ID, err)
	}
	return nil
}

// SetUserPIN stores a new PIN hash for the user.
func (r *AuthRepo) SetUserPIN(ctx context.Context, userID, pinHash string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE users SET pin_hash = ? WHERE id = ? AND role != ?`, pinHash, userID, PayeeRole)
	if err != nil {
		return fmt.Errorf("set pin: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("set pin: user %s not found", userID)
	}
	return nil
}

// SetUserActive toggles an operator. Deactivating must also revoke sessions —
// callers use RevokeUserSessions in the same flow.
func (r *AuthRepo) SetUserActive(ctx context.Context, userID string, active bool) error {
	v := 0
	if active {
		v = 1
	}
	res, err := r.db.ExecContext(ctx, `UPDATE users SET is_active = ? WHERE id = ? AND role != ?`, v, userID, PayeeRole)
	if err != nil {
		return fmt.Errorf("set active: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("set active: user %s not found", userID)
	}
	return nil
}

// SetUserRole updates a user's role. Runs inside the given tx when
// non-nil (the caller journals the change in the same transaction, same
// convention as SetRolePermission), or directly against the DB otherwise.
// Callers are responsible for authorizing the change and writing the audit
// entry — see users_page.go's super_admin-promotion handler and
// scripts/promote-super-admin's bootstrap CLI (ut-docs#761), the two paths
// that share this method.
func (r *AuthRepo) SetUserRole(ctx context.Context, tx *sql.Tx, userID, role string) error {
	if role == PayeeRole {
		return errPayeeReserved // nobody becomes a payee (ADR-0063 amendment 1)
	}
	q := `UPDATE users SET role = ? WHERE id = ? AND role != ?`
	var res sql.Result
	var err error
	if tx != nil {
		res, err = tx.ExecContext(ctx, q, role, userID, PayeeRole)
	} else {
		res, err = r.db.ExecContext(ctx, q, role, userID, PayeeRole)
	}
	if err != nil {
		return fmt.Errorf("set user role: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("set user role: user %s not found", userID)
	}
	return nil
}

// CountUsersByRole reports how many users currently hold role. Used by the
// super_admin bootstrap CLI (scripts/promote-super-admin, ut-docs#761) to
// refuse re-bootstrapping over an existing super_admin without an explicit
// --force, so the CLI can't quietly become a standing backdoor next to the
// in-app promotion path.
func (r *AuthRepo) CountUsersByRole(ctx context.Context, role string) (int, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = ?`, role).Scan(&n); err != nil {
		return 0, fmt.Errorf("count users by role: %w", err)
	}
	return n, nil
}

// CountOtherActiveAdminsWithPIN counts active admins with a PIN besides the
// given user — guards "cannot deactivate the last admin".
func (r *AuthRepo) CountOtherActiveAdminsWithPIN(ctx context.Context, excludeUserID string) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users
		 WHERE is_active = 1 AND role = 'admin' AND pin_hash IS NOT NULL AND pin_hash != '' AND id != ?`,
		excludeUserID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count admins: %w", err)
	}
	return n, nil
}

// CountOtherActiveSuperAdminsWithPIN counts active super_admins with a PIN
// besides the given user — guards "cannot deactivate the last super_admin"
// (ut-docs#761 review finding 4), the same shape as
// CountOtherActiveAdminsWithPIN above but for the role that surface never
// had to consider before super_admin promotion existed. Deactivating the
// last one would strand the till with nobody able to reach the permission
// matrix, audit page or backoffice.
func (r *AuthRepo) CountOtherActiveSuperAdminsWithPIN(ctx context.Context, excludeUserID string) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users
		 WHERE is_active = 1 AND role = 'super_admin' AND pin_hash IS NOT NULL AND pin_hash != '' AND id != ?`,
		excludeUserID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count super_admins: %w", err)
	}
	return n, nil
}

// lastPrivilegedRoleLeft is the last-active-admin / last-super_admin rule
// evaluated inside tx: it returns the role ("admin" or "super_admin") the
// change would leave with no other active holder that has a PIN, or "".
// curRole is the target's role now; newRole/active describe it AFTER the
// change.
func lastPrivilegedRoleLeft(ctx context.Context, tx *sql.Tx, userID, curRole, newRole string, active bool) (string, error) {
	for _, role := range []string{"admin", "super_admin"} {
		if curRole != role || (active && newRole == role) {
			continue
		}
		var n int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM users
			 WHERE is_active = 1 AND role = ? AND pin_hash IS NOT NULL AND pin_hash != '' AND id != ?`,
			role, userID).Scan(&n); err != nil {
			return "", fmt.Errorf("count other active %s: %w", role, err)
		}
		if n == 0 {
			return role, nil
		}
	}
	return "", nil
}

// userRoleTx reads a user's current role inside tx.
func userRoleTx(ctx context.Context, tx *sql.Tx, userID string) (string, error) {
	var role string
	err := tx.QueryRowContext(ctx, `SELECT role FROM users WHERE id = ?`, userID).Scan(&role)
	if err == sql.ErrNoRows {
		return "", fmt.Errorf("user %s not found", userID)
	}
	if err != nil {
		return "", fmt.Errorf("read user role: %w", err)
	}
	return role, nil
}

// SetUserActiveGuarded is SetUserActive with the last-active-admin /
// last-super_admin guard evaluated in the SAME transaction as the write
// (ut-docs#2755 review): the target's role is re-read and the other
// holders counted inside tx, so two concurrent changes can never both pass
// a count taken before either wrote. A non-empty refusedRole means the
// change was refused and nothing was written; the caller commits tx (with
// its audit row) otherwise.
func (r *AuthRepo) SetUserActiveGuarded(ctx context.Context, tx *sql.Tx, userID string, active bool) (refusedRole string, err error) {
	role, err := userRoleTx(ctx, tx, userID)
	if err != nil {
		return "", fmt.Errorf("set active: %w", err)
	}
	if role == PayeeRole {
		return "", errPayeeReserved
	}
	if refused, err := lastPrivilegedRoleLeft(ctx, tx, userID, role, role, active); err != nil || refused != "" {
		return refused, err
	}
	v := 0
	if active {
		v = 1
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET is_active = ? WHERE id = ?`, v, userID); err != nil {
		return "", fmt.Errorf("set active: %w", err)
	}
	return "", nil
}

// SetUserRoleGuarded is SetUserRole with the same in-transaction
// last-admin / last-super_admin guard as SetUserActiveGuarded.
func (r *AuthRepo) SetUserRoleGuarded(ctx context.Context, tx *sql.Tx, userID, role string) (refusedRole string, err error) {
	cur, err := userRoleTx(ctx, tx, userID)
	if err != nil {
		return "", fmt.Errorf("set user role: %w", err)
	}
	if cur == PayeeRole || role == PayeeRole {
		return "", errPayeeReserved
	}
	if refused, err := lastPrivilegedRoleLeft(ctx, tx, userID, cur, role, true); err != nil || refused != "" {
		return refused, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET role = ? WHERE id = ?`, role, userID); err != nil {
		return "", fmt.Errorf("set user role: %w", err)
	}
	return "", nil
}

// The transaction-taking writes behind the cloud user directives (ut-docs
// reference/till-user-directives.md §4, ADR-0115 amendment 2026-09-25):
// the main till applies one directive in ONE write transaction, so every
// read and write it makes goes through tx. A nil tx runs against the DB
// directly (SetUserPINTx / RevokeUserSessionsTx only).

// authExec returns tx when non-nil, the DB otherwise.
func (r *AuthRepo) authExec(tx *sql.Tx) execer {
	if tx != nil {
		return tx
	}
	return r.db
}

// GetUserTx is GetUser read inside tx.
func (r *AuthRepo) GetUserTx(ctx context.Context, tx *sql.Tx, id string) (UserRow, bool, error) {
	u, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id).Scan)
	if err == sql.ErrNoRows {
		return UserRow{}, false, nil
	}
	if err != nil {
		return UserRow{}, false, fmt.Errorf("get user: %w", err)
	}
	return u, true, nil
}

// CreateUserWithID inserts an active operator under a caller-chosen id (the
// cloud mints the user_id so a re-applied directive is idempotent). No PIN
// yet — SetUserPINTx in the same tx.
func (r *AuthRepo) CreateUserWithID(ctx context.Context, tx *sql.Tx, id, username, displayName, role string) error {
	if role == PayeeRole || isPayeeUsername(username) {
		return errPayeeReserved
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO users (id, username, display_name, role, is_active) VALUES (?, ?, ?, ?, 1)`,
		id, username, displayName, role); err != nil {
		return fmt.Errorf("create user %s: %w", id, err)
	}
	return nil
}

// UpdateUserProfile sets a user's username and/or display name; a nil
// pointer keeps that field. Errors when the user does not exist.
func (r *AuthRepo) UpdateUserProfile(ctx context.Context, tx *sql.Tx, id string, username, displayName *string) error {
	// A payee row is never renamed and nobody else takes a "payee:" name:
	// the username is the payee's key (EnsurePayee).
	if username != nil && isPayeeUsername(*username) {
		return errPayeeReserved
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE users SET username = COALESCE(?, username), display_name = COALESCE(?, display_name) WHERE id = ? AND role != ?`,
		nullableStr(username), nullableStr(displayName), id, PayeeRole)
	if err != nil {
		return fmt.Errorf("update user profile %s: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("update user profile: user %s not found", id)
	}
	return nil
}

func nullableStr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// UsernameTakenByOther reports, inside tx, whether a user other than
// excludeID holds username (the users.username UNIQUE constraint).
func (r *AuthRepo) UsernameTakenByOther(ctx context.Context, tx *sql.Tx, username, excludeID string) (bool, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE username = ? AND id != ?`, username, excludeID).Scan(&n); err != nil {
		return false, fmt.Errorf("username taken: %w", err)
	}
	return n > 0, nil
}

// SetUserPINTx is SetUserPIN inside tx.
func (r *AuthRepo) SetUserPINTx(ctx context.Context, tx *sql.Tx, userID, pinHash string) error {
	res, err := r.authExec(tx).ExecContext(ctx, `UPDATE users SET pin_hash = ? WHERE id = ? AND role != ?`, pinHash, userID, PayeeRole)
	if err != nil {
		return fmt.Errorf("set pin: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("set pin: user %s not found", userID)
	}
	return nil
}

// RevokeUserSessionsTx is RevokeUserSessions inside tx.
func (r *AuthRepo) RevokeUserSessionsTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if _, err := r.authExec(tx).ExecContext(ctx,
		`UPDATE sessions SET revoked_at = datetime('now') WHERE user_id = ? AND revoked_at IS NULL`,
		userID); err != nil {
		return fmt.Errorf("revoke user sessions: %w", err)
	}
	return nil
}

// InsertSession stores a new session (token already hashed by the caller).
func (r *AuthRepo) InsertSession(ctx context.Context, tokenHash, userID string, expiresAt time.Time) (string, error) {
	id := uuid.NewString()
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO sessions (id, token_hash, user_id, expires_at) VALUES (?, ?, ?, ?)`,
		id, tokenHash, userID, expiresAt.UTC().Format(time.RFC3339))
	if err != nil {
		return "", fmt.Errorf("insert session: %w", err)
	}
	return id, nil
}

// LookupSession resolves a live (unexpired, unrevoked, active-user) session.
func (r *AuthRepo) LookupSession(ctx context.Context, tokenHash string) (SessionRow, bool, error) {
	var s SessionRow
	var expires, lastSeen string
	err := r.db.QueryRowContext(ctx,
		`SELECT s.id, u.id, u.username, u.display_name, u.role, s.expires_at,
		        COALESCE(s.last_seen_at, s.created_at)
		 FROM sessions s JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = ? AND s.revoked_at IS NULL AND u.is_active = 1 AND u.role != 'payee'`,
		tokenHash).Scan(&s.SessionID, &s.UserID, &s.Username, &s.DisplayName, &s.Role, &expires, &lastSeen)
	if err == sql.ErrNoRows {
		return SessionRow{}, false, nil
	}
	if err != nil {
		return SessionRow{}, false, fmt.Errorf("lookup session: %w", err)
	}
	t, err := time.Parse(time.RFC3339, expires)
	if err != nil {
		return SessionRow{}, false, fmt.Errorf("parse session expiry: %w", err)
	}
	if time.Now().After(t) {
		return SessionRow{}, false, nil
	}
	s.ExpiresAt = t
	// last_seen_at is written as RFC3339; created_at (the COALESCE fallback)
	// is SQLite datetime('now') format — accept both.
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05"} {
		if ls, perr := time.Parse(layout, lastSeen); perr == nil {
			s.LastSeenAt = ls
			break
		}
	}
	return s, true, nil
}

// TouchSession records session activity for the idle auto-lock. Callers
// throttle it (at most ~once a minute) so SQLite isn't written per request.
func (r *AuthRepo) TouchSession(ctx context.Context, tokenHash string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE sessions SET last_seen_at = ? WHERE token_hash = ? AND revoked_at IS NULL`,
		time.Now().UTC().Format(time.RFC3339), tokenHash)
	if err != nil {
		return fmt.Errorf("touch session: %w", err)
	}
	return nil
}

// RevokeSession revokes one session (logout / lock).
func (r *AuthRepo) RevokeSession(ctx context.Context, tokenHash string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = datetime('now') WHERE token_hash = ? AND revoked_at IS NULL`,
		tokenHash)
	if err != nil {
		return fmt.Errorf("revoke session: %w", err)
	}
	return nil
}

// PurgeDeadSessions deletes revoked or long-expired sessions so the table
// doesn't grow forever on a till that locks/unlocks all day.
func (r *AuthRepo) PurgeDeadSessions(ctx context.Context, expiredBefore time.Time) error {
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM sessions WHERE revoked_at IS NOT NULL OR expires_at < ?`,
		expiredBefore.UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("purge sessions: %w", err)
	}
	return nil
}

// RevokeUserSessions revokes all of a user's sessions (deactivation, PIN reset).
func (r *AuthRepo) RevokeUserSessions(ctx context.Context, userID string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = datetime('now') WHERE user_id = ? AND revoked_at IS NULL`,
		userID)
	if err != nil {
		return fmt.Errorf("revoke user sessions: %w", err)
	}
	return nil
}

// HasPermission reports whether role_permissions grants role the given
// action. No row (unknown role, unknown action, or an ungranted pairing
// that was never seeded) means denied — this is a closed, not an open,
// permission model.
//
// ut-docs#3166 (ADR-0128 §6): the answer comes from an in-memory bitmask
// of the granted rows, rebuilt whenever sync_admin_version.generation
// moves — migration 023's triggers bump it on every roles,
// permission_actions and role_permissions write, so local edits, directive
// apply and bundle apply all take effect on the next check. Plugins write
// none of those tables, so a plugin install/remove changes no grant (ADR-0128
// §6's "rebuilt on plugin install/remove" is covered by the generation
// key). With no counter to key on, it falls back to the row lookup.
//
// ut-docs#3935: a page makes ~10 checks per render, so a ctx carrying a
// slot from WithPermissionSnapshot (the auth middleware attaches one per
// request) remembers the bitmask the first check obtained and answers the
// rest with no query at all. The snapshot lives only as long as the
// request ctx — there is no time-based reuse, so a revoke applies on the
// very next request. A write through this repo drops the slot
// (forgetPermissionSnapshot), so a check later in the same request
// re-reads. Those writers drop the slot before their transaction
// commits, so a caller must not check a permission between the write and
// its Commit — the check would re-fill the slot from the pre-commit
// grants. The slot is keyed per ctx, not per AuthRepo: every AuthRepo
// reads the same till database, so any of them may answer from it. The
// no-counter fallback never populates the slot.
func (r *AuthRepo) HasPermission(ctx context.Context, role, action string) (bool, error) {
	if role == PayeeRole {
		return false, nil // a payee holds no permission, whatever role_permissions says
	}
	slot, _ := ctx.Value(permSnapshotKey{}).(*permSnapshot)
	if slot != nil {
		if m := slot.p.Load(); m != nil {
			return m.has(role, action), nil
		}
	}

	var gen int64
	if err := r.db.QueryRowContext(ctx, `SELECT generation FROM sync_admin_version WHERE id = 1`).Scan(&gen); err != nil {
		// No counter to key on (missing row or table — a hand-edited DB
		// or a test fixture): never trust the cache, same rule as
		// SyncAdminRepo.adminGeneration. The row lookup still fails
		// closed on a real DB error.
		r.permMu.Lock()
		r.perm = nil
		r.permMu.Unlock()
		return r.hasPermissionRow(ctx, role, action)
	}

	m, err := r.currentPermBitmask(ctx, gen)
	if err != nil {
		return false, err
	}
	if slot != nil {
		slot.p.Store(m)
	}
	return m.has(role, action), nil
}

// currentPermBitmask returns the bitmask for generation gen, rebuilding
// the cached one when it is missing or keyed on another generation.
func (r *AuthRepo) currentPermBitmask(ctx context.Context, gen int64) (*permBitmask, error) {
	r.permMu.Lock()
	defer r.permMu.Unlock()
	if r.perm == nil || r.perm.gen != gen {
		// gen was read BEFORE this scan (same ordering as
		// SyncAdminRepo.ensureCached): a write committing mid-scan leaves
		// the cache keyed on the older generation, so the next check
		// rebuilds instead of serving stale grants under the newer one.
		m, err := r.loadPermBitmask(ctx, gen)
		if err != nil {
			return nil, err
		}
		r.perm = m
	}
	return r.perm, nil
}

// permSnapshotKey is the ctx key of a request's permSnapshot.
type permSnapshotKey struct{}

// permSnapshot is one request's remembered bitmask (ut-docs#3935). A
// permBitmask is immutable once built — a rebuild creates a new value and
// never edits a published one — so sharing the pointer without a lock is
// safe.
type permSnapshot struct{ p atomic.Pointer[permBitmask] }

// WithPermissionSnapshot returns ctx carrying an empty per-request
// permission snapshot (see HasPermission). A ctx that already has one is
// returned unchanged.
func WithPermissionSnapshot(ctx context.Context) context.Context {
	if _, ok := ctx.Value(permSnapshotKey{}).(*permSnapshot); ok {
		return ctx
	}
	return context.WithValue(ctx, permSnapshotKey{}, &permSnapshot{})
}

// forgetPermissionSnapshot empties ctx's snapshot, if any, so the next
// check in this request re-reads the generation after a grant/role write.
func forgetPermissionSnapshot(ctx context.Context) {
	if slot, ok := ctx.Value(permSnapshotKey{}).(*permSnapshot); ok {
		slot.p.Store(nil)
	}
}

// hasPermissionRow is the plain row lookup, used when there is no
// generation counter to key the bitmask on.
func (r *AuthRepo) hasPermissionRow(ctx context.Context, role, action string) (bool, error) {
	var granted int
	err := r.db.QueryRowContext(ctx,
		`SELECT granted FROM role_permissions WHERE role = ? AND action = ?`, role, action).Scan(&granted)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("has permission: %w", err)
	}
	return granted != 0, nil
}

// permBitmask is one generation's grants: each known action has a bit
// position, each role a bitset of its granted actions.
type permBitmask struct {
	gen   int64
	bit   map[string]int
	masks map[string][]uint64
}

// has is the check itself. An action with no bit or a role with no mask
// is denied.
func (m *permBitmask) has(role, action string) bool {
	b, ok := m.bit[action]
	if !ok {
		return false
	}
	mask := m.masks[role]
	w := b / 64
	return w < len(mask) && mask[w]&(1<<(uint(b)%64)) != 0
}

// loadPermBitmask reads the action catalog and every granted row into a
// fresh bitmask for generation gen.
func (r *AuthRepo) loadPermBitmask(ctx context.Context, gen int64) (*permBitmask, error) {
	m := &permBitmask{gen: gen, bit: map[string]int{}, masks: map[string][]uint64{}}
	rows, err := r.db.QueryContext(ctx, `SELECT action FROM permission_actions ORDER BY action`)
	if err != nil {
		return nil, fmt.Errorf("permission bitmask: %w", err)
	}
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			rows.Close()
			return nil, fmt.Errorf("permission bitmask: %w", err)
		}
		m.bit[a] = len(m.bit)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("permission bitmask: %w", err)
	}

	words := (len(m.bit) + 63) / 64
	rows, err = r.db.QueryContext(ctx, `SELECT role, action FROM role_permissions WHERE granted != 0`)
	if err != nil {
		return nil, fmt.Errorf("permission bitmask: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var role, a string
		if err := rows.Scan(&role, &a); err != nil {
			return nil, fmt.Errorf("permission bitmask: %w", err)
		}
		b, ok := m.bit[a]
		if !ok {
			// The FK makes this unreachable; an action outside the
			// catalog stays denied rather than getting a bit.
			continue
		}
		mask := m.masks[role]
		if mask == nil {
			mask = make([]uint64, words)
			m.masks[role] = mask
		}
		mask[b/64] |= 1 << (uint(b) % 64)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("permission bitmask: %w", err)
	}
	return m, nil
}

// RoleExists reports whether role is a recognized row in roles — the
// matrix editor validates against this before writing, so a typo'd or
// forged role in a POST fails with a clean 400 instead of a raw FK
// constraint error surfacing to the client.
func (r *AuthRepo) RoleExists(ctx context.Context, role string) (bool, error) {
	var exists int
	err := r.db.QueryRowContext(ctx, `SELECT 1 FROM roles WHERE role = ?`, role).Scan(&exists)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("role exists: %w", err)
	}
	return true, nil
}

// ActionExists reports whether action is a recognized row in
// permission_actions. Same validate-before-write purpose as RoleExists.
func (r *AuthRepo) ActionExists(ctx context.Context, action string) (bool, error) {
	var exists int
	err := r.db.QueryRowContext(ctx, `SELECT 1 FROM permission_actions WHERE action = ?`, action).Scan(&exists)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("action exists: %w", err)
	}
	return true, nil
}

// PermissionGrant is one cell of the role×action permission matrix (ut-docs#556).
type PermissionGrant struct {
	Role    string
	Action  string
	Granted bool
}

// ListRolePermissionMatrix returns every (role, action) pairing in the
// catalog — including ungranted ones, so the matrix editor can render a
// full grid rather than only the rows a previous migration happened to
// seed a "granted" row for. LEFT JOIN role_permissions: an action added
// by a later migration but never explicitly granted to a role still shows
// as an unchecked cell, not a missing one.
func (r *AuthRepo) ListRolePermissionMatrix(ctx context.Context) ([]PermissionGrant, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT roles.role, permission_actions.action,
		       COALESCE(role_permissions.granted, 0)
		FROM roles
		CROSS JOIN permission_actions
		LEFT JOIN role_permissions
		  ON role_permissions.role = roles.role
		 AND role_permissions.action = permission_actions.action
		ORDER BY roles.role, permission_actions.action`)
	if err != nil {
		return nil, fmt.Errorf("list role permission matrix: %w", err)
	}
	defer rows.Close()

	var out []PermissionGrant
	for rows.Next() {
		var g PermissionGrant
		var granted int
		if err := rows.Scan(&g.Role, &g.Action, &granted); err != nil {
			return nil, fmt.Errorf("scan permission grant: %w", err)
		}
		g.Granted = granted != 0
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list role permission matrix: %w", err)
	}
	return out, nil
}

// SetRolePermission grants or revokes one (role, action) cell. Runs inside
// the given tx when non-nil (the caller journals the change in the same
// transaction), or directly against the DB otherwise. Upserts rather than
// requiring a pre-existing row, since a (role, action) pairing with no row
// at all (an action added by a later migration, never explicitly seeded
// for this role) is a legitimate starting state — HasPermission already
// treats "no row" as denied, so the first grant here has to be an insert,
// not an update.
func (r *AuthRepo) SetRolePermission(ctx context.Context, tx *sql.Tx, role, action string, granted bool) error {
	forgetPermissionSnapshot(ctx)
	g := 0
	if granted {
		g = 1
	}
	q := `INSERT INTO role_permissions (role, action, granted) VALUES (?, ?, ?)
	      ON CONFLICT (role, action) DO UPDATE SET granted = excluded.granted`
	var err error
	if tx != nil {
		_, err = tx.ExecContext(ctx, q, role, action, g)
	} else {
		_, err = r.db.ExecContext(ctx, q, role, action, g)
	}
	if err != nil {
		return fmt.Errorf("set role permission: %w", err)
	}
	return nil
}

// RoleInfo is one roles row (ADR-0128 §2): the immutable key, the shop's
// own label (empty for built-in roles, which take theirs from locale keys)
// and its origin, "builtin" or "cloud".
type RoleInfo struct {
	Role   string
	Label  string
	Origin string
}

// RoleOriginBuiltin / RoleOriginCloud are the roles.origin values.
const (
	RoleOriginBuiltin = "builtin"
	RoleOriginCloud   = "cloud"
)

// The transaction-taking reads/writes behind the custom role directives
// save_role / delete_role (ADR-0128 §3): the main till applies one
// directive in ONE write transaction, so every read and write goes
// through tx.

// GetRoleTx reads one roles row inside tx.
func (r *AuthRepo) GetRoleTx(ctx context.Context, tx *sql.Tx, role string) (RoleInfo, bool, error) {
	var ri RoleInfo
	err := tx.QueryRowContext(ctx, `SELECT role, label, origin FROM roles WHERE role = ?`, role).Scan(&ri.Role, &ri.Label, &ri.Origin)
	if err == sql.ErrNoRows {
		return RoleInfo{}, false, nil
	}
	if err != nil {
		return RoleInfo{}, false, fmt.Errorf("get role: %w", err)
	}
	return ri, true, nil
}

// ListRolesTx lists every roles row inside tx, ordered by key.
func (r *AuthRepo) ListRolesTx(ctx context.Context, tx *sql.Tx) ([]RoleInfo, error) {
	rows, err := tx.QueryContext(ctx, `SELECT role, label, origin FROM roles ORDER BY role`)
	if err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	defer rows.Close()
	var out []RoleInfo
	for rows.Next() {
		var ri RoleInfo
		if err := rows.Scan(&ri.Role, &ri.Label, &ri.Origin); err != nil {
			return nil, fmt.Errorf("list roles: %w", err)
		}
		out = append(out, ri)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	return out, nil
}

// ListActionsTx lists every known permission action (permission_actions)
// inside tx, ordered by name.
func (r *AuthRepo) ListActionsTx(ctx context.Context, tx *sql.Tx) ([]string, error) {
	return queryStringsTx(ctx, tx, `SELECT action FROM permission_actions ORDER BY action`)
}

// RoleGrantsTx lists the actions role is granted (granted = 1) inside tx,
// ordered by name — the audit's before/after sets.
func (r *AuthRepo) RoleGrantsTx(ctx context.Context, tx *sql.Tx, role string) ([]string, error) {
	return queryStringsTx(ctx, tx, `SELECT action FROM role_permissions WHERE role = ? AND granted = 1 ORDER BY action`, role)
}

// RoleGrants is the core permission actions role holds, sorted, never
// nil -- the same rows HasPermission answers from (granted, and a known
// action). The operator of a plugin ui.* ask (ADR-0149 §6, ut-docs#3699).
func (r *AuthRepo) RoleGrants(ctx context.Context, role string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT rp.action FROM role_permissions rp
JOIN permission_actions pa ON pa.action = rp.action
WHERE rp.role = ? AND rp.granted != 0 ORDER BY rp.action`, role)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// RoleReportRow is one roles row with the actions it is granted
// (granted = 1), sorted, never nil — one entry of the main till's
// check-in report (ADR-0128 §5, ut-docs#3323).
type RoleReportRow struct {
	RoleInfo
	Grants []string
}

// RolesReport reads every roles row with its granted actions, and every
// known permission action, for the main till's check-in report (ADR-0128
// §5, ut-docs#3323). All three reads run in ONE transaction, so the report
// is a consistent snapshot: a grant never names an action the action list
// lacks, and a role never appears without its grants. Grants come from one
// query over role_permissions, not one per role. Both lists are sorted
// and never nil.
func (r *AuthRepo) RolesReport(ctx context.Context) ([]RoleReportRow, []string, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("roles report: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	roles, err := r.ListRolesTx(ctx, tx)
	if err != nil {
		return nil, nil, fmt.Errorf("roles report: %w", err)
	}
	actions, err := r.ListActionsTx(ctx, tx)
	if err != nil {
		return nil, nil, fmt.Errorf("roles report: actions: %w", err)
	}
	grants := map[string][]string{}
	rows, err := tx.QueryContext(ctx, `SELECT role, action FROM role_permissions WHERE granted = 1 ORDER BY role, action`)
	if err != nil {
		return nil, nil, fmt.Errorf("roles report: grants: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var role, action string
		if err := rows.Scan(&role, &action); err != nil {
			return nil, nil, fmt.Errorf("roles report: grants: %w", err)
		}
		grants[role] = append(grants[role], action)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("roles report: grants: %w", err)
	}
	out := make([]RoleReportRow, 0, len(roles))
	for _, ri := range roles {
		g := grants[ri.Role]
		if g == nil {
			g = []string{}
		}
		out = append(out, RoleReportRow{RoleInfo: ri, Grants: g})
	}
	return out, actions, nil
}

func queryStringsTx(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// UpsertCloudRoleTx creates role as origin='cloud' with label, or sets the
// label of an existing cloud role. It never touches a built-in row: an
// existing origin='builtin' key fails. An unchanged label is not rewritten
// (an UPDATE that writes the same value still bumps sync_admin_version).
func (r *AuthRepo) UpsertCloudRoleTx(ctx context.Context, tx *sql.Tx, role, label string) error {
	forgetPermissionSnapshot(ctx)
	cur, found, err := r.GetRoleTx(ctx, tx, role)
	if err != nil {
		return err
	}
	switch {
	case !found:
		if _, err := tx.ExecContext(ctx, `INSERT INTO roles (role, label, origin) VALUES (?, ?, 'cloud')`, role, label); err != nil {
			return fmt.Errorf("create cloud role %s: %w", role, err)
		}
	case cur.Origin != RoleOriginCloud:
		return fmt.Errorf("upsert cloud role: %s is a %s role", role, cur.Origin)
	case cur.Label != label:
		if _, err := tx.ExecContext(ctx, `UPDATE roles SET label = ? WHERE role = ? AND origin = 'cloud'`, label, role); err != nil {
			return fmt.Errorf("relabel cloud role %s: %w", role, err)
		}
	}
	return nil
}

// ReplaceRoleGrantsTx makes grants role's complete grant set: granted = 1
// for every listed action and granted = 0 for every other known action
// (one row per known action). Every listed action must already exist in
// permission_actions (the caller validates; an unknown one fails on the
// FK). A row already holding the wanted value is not rewritten.
func (r *AuthRepo) ReplaceRoleGrantsTx(ctx context.Context, tx *sql.Tx, role string, grants []string) error {
	forgetPermissionSnapshot(ctx)
	want := make(map[string]bool, len(grants))
	for _, g := range grants {
		want[g] = true
	}
	actions, err := r.ListActionsTx(ctx, tx)
	if err != nil {
		return fmt.Errorf("replace role grants: %w", err)
	}
	for _, g := range grants {
		if !containsString(actions, g) {
			return fmt.Errorf("replace role grants: unknown action %s", g)
		}
	}
	for _, a := range actions {
		g := 0
		if want[a] {
			g = 1
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO role_permissions (role, action, granted) VALUES (?, ?, ?)
			 ON CONFLICT (role, action) DO UPDATE SET granted = excluded.granted
			 WHERE role_permissions.granted IS NOT excluded.granted`, role, a, g); err != nil {
			return fmt.Errorf("replace role grants %s/%s: %w", role, a, err)
		}
	}
	return nil
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// CountUsersWithRoleTx counts every user row holding role, active or not
// (ADR-0128 §3: a deactivated holder would otherwise be reactivated into a
// missing role).
func (r *AuthRepo) CountUsersWithRoleTx(ctx context.Context, tx *sql.Tx, role string) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = ?`, role).Scan(&n); err != nil {
		return 0, fmt.Errorf("count users with role: %w", err)
	}
	return n, nil
}

// DeleteCloudRoleTx deletes an origin='cloud' role: its role_permissions
// rows first (they reference roles(role)), then the roles row. A built-in
// or missing role is left alone (no error).
func (r *AuthRepo) DeleteCloudRoleTx(ctx context.Context, tx *sql.Tx, role string) error {
	forgetPermissionSnapshot(ctx)
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM role_permissions WHERE role = ? AND role IN (SELECT role FROM roles WHERE origin = 'cloud')`, role); err != nil {
		return fmt.Errorf("delete cloud role grants %s: %w", role, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM roles WHERE role = ? AND origin = 'cloud'`, role); err != nil {
		return fmt.Errorf("delete cloud role %s: %w", role, err)
	}
	return nil
}

// ListCustomRoles lists the origin='cloud' roles (ADR-0128 §2), ordered by
// label (case-insensitively), then key: the order the Permissions and
// Users pages show them in.
func (r *AuthRepo) ListCustomRoles(ctx context.Context) ([]RoleInfo, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT role, label, origin FROM roles WHERE origin = 'cloud' ORDER BY label COLLATE NOCASE, role`)
	if err != nil {
		return nil, fmt.Errorf("list custom roles: %w", err)
	}
	defer rows.Close()
	var out []RoleInfo
	for rows.Next() {
		var ri RoleInfo
		if err := rows.Scan(&ri.Role, &ri.Label, &ri.Origin); err != nil {
			return nil, fmt.Errorf("list custom roles: %w", err)
		}
		out = append(out, ri)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list custom roles: %w", err)
	}
	return out, nil
}

// RoleOrigin returns role's origin ("builtin" or "cloud"); found is false
// for an unknown role.
func (r *AuthRepo) RoleOrigin(ctx context.Context, role string) (origin string, found bool, err error) {
	err = r.db.QueryRowContext(ctx, `SELECT origin FROM roles WHERE role = ?`, role).Scan(&origin)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("role origin: %w", err)
	}
	return origin, true, nil
}

// CountRoleGrantRowsTx counts role's role_permissions rows (granted or
// not) inside tx.
func (r *AuthRepo) CountRoleGrantRowsTx(ctx context.Context, tx *sql.Tx, role string) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM role_permissions WHERE role = ?`, role).Scan(&n); err != nil {
		return 0, fmt.Errorf("count role grant rows: %w", err)
	}
	return n, nil
}

// PayeeRole marks a payee-only worker (ut-docs#7247, ADR-0063 amendment 1):
// a users row that exists only as worker_allocations.cashier_id. It is
// inactive, has no PIN and no roles/role_permissions rows (the permission
// model is closed: no row = denied), so it cannot log in or do anything.
// Every users write path refuses to touch such a row or mint one.
const PayeeRole = "payee"

var errPayeeReserved = errors.New("role payee is reserved for payout-only workers")

// IsPayeeRole reports whether role is the payee-only role.
func IsPayeeRole(role string) bool { return role == PayeeRole }

// payeeUsernamePrefix starts every payee row's username; the rest is the
// lower-cased label. No other users write path accepts a name that starts
// with it (any case), so a login-capable user can never hold a payee's key.
const payeeUsernamePrefix = "payee:"

func isPayeeUsername(username string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(username)), payeeUsernamePrefix)
}

// maxPayeeNameRunes caps a payee's name; the handler cap alone is not enough
// because core is the only place that may decide who a payee is.
const maxPayeeNameRunes = 80

// ErrPayeeNameInvalid: the label is empty, longer than maxPayeeNameRunes, or
// starts with "~" (its key would read as a retired row).
var ErrPayeeNameInvalid = errors.New("payee name is empty or too long")

// ErrPayeeNameHeldByUser: a till user already has this display name; the
// manager picks that user in the worker list or tells the two apart.
var ErrPayeeNameHeldByUser = errors.New("a till user already has this name")

// ErrPayeeKeyHeldByLogin: a till login user (typically from before the
// upgrade) already holds the username key payee:<name>. Fail closed: it is
// never reused or changed; the manager adds a word to the name (ut-docs#7312).
var ErrPayeeKeyHeldByLogin = errors.New("a till login user already holds this payee key")

// payeeKey returns the normalised label (NFC, whitespace-folded) and its
// username key. The key is the identity: one name, one person (ADR-0063
// amendment 1).
func payeeNameOK(name string) bool {
	if name == "" || utf8.RuneCountInString(name) > maxPayeeNameRunes || strings.HasPrefix(name, "~") || !utf8.ValidString(name) {
		return false
	}
	// Control and format characters (bidi overrides, zero-width) can spoof
	// the label a manager sees; same rule as the local suggest endpoint.
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

func payeeKey(label string) (name, username string) {
	name = strings.Join(strings.Fields(norm.NFC.String(label)), " ")
	return name, payeeUsernamePrefix + strings.ToLower(name)
}

// FindPayee returns the payee-only user for a worker label without creating
// one. A till that follows a main till uses only this: users is a shop-wide
// table the main till owns (ADR-0115), so a row made here would be pruned by
// the next admin-bundle pull.
func (r *AuthRepo) FindPayee(ctx context.Context, label string) (id string, found bool, err error) {
	name, username := payeeKey(label)
	if !payeeNameOK(name) {
		return "", false, ErrPayeeNameInvalid
	}
	var role string
	err = r.db.QueryRowContext(ctx, `SELECT id, role FROM users WHERE username = ?`, username).Scan(&id, &role)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("find payee: %w", err)
	case role != PayeeRole:
		return "", false, fmt.Errorf("find payee: username %q: %w", username, ErrPayeeKeyHeldByLogin)
	}
	return id, true, nil
}

// EnsurePayee returns the payee-only user for a worker label, creating it
// when absent (created=true), without an audit row. Production callers use
// EnsurePayeeAudited; this stays for repo-level tests and seeding.
func (r *AuthRepo) EnsurePayee(ctx context.Context, label string) (id string, created bool, err error) {
	return r.ensurePayee(ctx, label, "", "", nil)
}

// EnsurePayeeAudited is EnsurePayee for the manager's confirmation: the row
// and its audit row are written in ONE transaction, so an audit failure
// leaves no payee (an identity write fails closed). The audit payload is
// empty: the entity id is the payee, and the name is never copied into the
// append-only audit log (UK GDPR Art. 5(1)(e), 17). A reuse writes nothing.
func (r *AuthRepo) EnsurePayeeAudited(ctx context.Context, label, actorID, nowRFC3339 string) (id string, created bool, err error) {
	return r.ensurePayee(ctx, label, actorID, nowRFC3339, nil)
}

// EnsurePayeeFromTill is EnsurePayeeAudited for a create an additional till
// forwarded (ut-docs#7310, ADR-0115 §1): actorID is that till's operator and
// the audit payload carries only the provenance (till name), never the
// payee's name.
func (r *AuthRepo) EnsurePayeeFromTill(ctx context.Context, label, actorID, tillName, nowRFC3339 string) (id string, created bool, err error) {
	return r.ensurePayee(ctx, label, actorID, nowRFC3339, map[string]any{"via": "till-sync", "till": tillName})
}

// MirrorPayee stores a payee the main till created, under the main till's
// id, on an additional till (ut-docs#7310): inactive, PIN-less, role payee.
// Idempotent. Never turns an existing non-payee row into a payee; a local
// login holding the payee key (UNIQUE username) returns the DB error.
func (r *AuthRepo) MirrorPayee(ctx context.Context, id, displayName string) error {
	name, username := payeeKey(displayName)
	if id == "" || !payeeNameOK(name) {
		return ErrPayeeNameInvalid
	}
	if cur, found, err := r.GetUser(ctx, id); err != nil {
		return err
	} else if found && cur.Role != PayeeRole {
		return errPayeeReserved
	}
	return r.mirrorPayeeUpsert(ctx, id, username, name)
}

// mirrorPayeeUpsert is the write half of MirrorPayee. The role check above is
// a separate statement, so a row that turned non-payee in between makes the
// guarded upsert touch nothing: that is a refusal, not success.
func (r *AuthRepo) mirrorPayeeUpsert(ctx context.Context, id, username, name string) error {
	res, err := r.db.ExecContext(ctx,
		`INSERT INTO users (id, username, display_name, role, is_active)
		 VALUES (?, ?, ?, 'payee', 0)
		 ON CONFLICT(id) DO UPDATE SET
		   display_name = excluded.display_name,
		   username = excluded.username
		 WHERE users.role = 'payee'`, id, username, name)
	if err != nil {
		return fmt.Errorf("mirror payee: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("mirror payee: %w", err)
	} else if n == 0 {
		return errPayeeReserved
	}
	return nil
}

func (r *AuthRepo) ensurePayee(ctx context.Context, label, actorID, now string, payload map[string]any) (string, bool, error) {
	id, found, err := r.FindPayee(ctx, label)
	if err != nil || found {
		return id, false, err
	}
	name, username := payeeKey(label)
	// A till user with this name: refuse, never a second identical name in
	// the worker list (payouts would split across the two).
	users, err := r.ListUsers(ctx)
	if err != nil {
		return "", false, err
	}
	for _, u := range users {
		if u.Role == PayeeRole || u.ID == "system" {
			continue
		}
		if un, _ := payeeKey(u.DisplayName); strings.EqualFold(un, name) {
			return "", false, ErrPayeeNameHeldByUser
		}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, fmt.Errorf("ensure payee: %w", err)
	}
	defer tx.Rollback()
	id = uuid.NewString()
	// is_active = 0 and pin_hash NULL: not a login candidate on any path.
	// ON CONFLICT: a concurrent confirmation of the same label loses quietly
	// and reads the winner's row below.
	res, err := tx.ExecContext(ctx,
		`INSERT INTO users (id, username, display_name, role, is_active) VALUES (?, ?, ?, ?, 0)
		 ON CONFLICT(username) DO NOTHING`,
		id, username, name, PayeeRole)
	if err != nil {
		return "", false, fmt.Errorf("ensure payee: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_ = tx.Rollback()
		id, found, err := r.FindPayee(ctx, label)
		if err != nil {
			// Keep the chain: a login user that took the key in the race
			// is ErrPayeeKeyHeldByLogin (409), not a 500 (ut-docs#7312).
			return "", false, fmt.Errorf("ensure payee: conflict: %w", err)
		}
		if !found {
			return "", false, errors.New("ensure payee: conflict without a row")
		}
		return id, false, nil
	}
	if payload == nil {
		payload = map[string]any{}
	}
	if now != "" {
		if err := NewPOSRepo(r.db).InsertAudit(ctx, tx, actorID, "user", id, "tips_payee_created", payload, now, ""); err != nil {
			return "", false, fmt.Errorf("ensure payee audit: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return "", false, fmt.Errorf("ensure payee: %w", err)
	}
	return id, true, nil
}

// ---- Remove payee / Correct name (ut-docs#7306, ADR-0063 amendment 1) ----

// Errors of the payee correction / removal actions.
var (
	// ErrPayeeNotFound: the id is not a payee row.
	ErrPayeeNotFound = errors.New("payee not found")
	// ErrPayeeRetired: the row's key is released (removed, or kept by a till
	// join); it cannot be corrected, and a removed one cannot be removed again.
	ErrPayeeRetired = errors.New("payee is retired")
	// ErrPayeeNameTaken: another payee already holds the new name's key.
	ErrPayeeNameTaken = errors.New("another payee has this name")
)

// IsRetiredPayee reports a payee row whose username ends in "~" plus its own
// id: it keeps its id and name for the ledger but its key belongs to nobody.
// Removal and the join of a till to a main till retire a row. Such a row is
// not a payout target (PayoutWorkers) but stays in reports and the filter.
func IsRetiredPayee(u UserRow) bool { return u.Role == PayeeRole && u.Retired }

// IsRemovedPayee: a retired payee whose key was released by Remove payee (the
// stored username is exactly "payee:~<id>"), as opposed to a join-kept row.
// Readers decide by this marker, never by the stored display name
// (ut-docs#7319).
func IsRemovedPayee(u UserRow) bool { return IsRetiredPayee(u) && u.Username == payeeUsernamePrefix }

// RemovedPayeeCode is the short code shown beside "Former worker": the first
// six characters of the payee's id (the whole id when shorter).
func RemovedPayeeCode(id string) string {
	if len(id) > 6 {
		return id[:6]
	}
	return id
}

// RemovedPayeeStoredName is the language-neutral display name Remove payee
// stores: "~" plus RemovedPayeeCode. No locale text is ever written
// (ut-docs#7319, ADR-0063 amendment 1); the label is rendered per viewer.
func RemovedPayeeStoredName(id string) string { return "~" + RemovedPayeeCode(id) }

// IsBuiltInUserID: 'system' (the UT_AUTH=off session user; never a person) and
// 'kiosk' (the PIN-less self-order identity), seeded by 001_init.sql.
func IsBuiltInUserID(id string) bool { return id == "system" || id == "kiosk" }

// IsActiveOperator: a row that may act at the till (open a shift, sign an
// order-status tap): active and not a payee. system/kiosk pass (ADR-0063
// amendment 1, ut-docs#7309).
func IsActiveOperator(u UserRow) bool { return u.IsActive && u.Role != PayeeRole }

// IsPayoutTarget: a row a new payout may name: a non-retired payee, or an
// active non-payee that is not a built-in identity (ADR-0063 amendment 1,
// ut-docs#7309).
func IsPayoutTarget(u UserRow) bool {
	if u.Role == PayeeRole {
		return !u.Retired
	}
	return u.IsActive && !IsBuiltInUserID(u.ID)
}

// PayoutWorkers returns the users a new payout may name (IsPayoutTarget): a
// retired payee row (ADR-0063 amendment 1, "A retired payee row is not a
// payout target"), a deactivated user and the built-in system and kiosk
// identities are left out, so a join never leaves two rows with one display
// name in the form.
func PayoutWorkers(users []UserRow) []UserRow {
	out := make([]UserRow, 0, len(users))
	for _, u := range users {
		if IsPayoutTarget(u) {
			out = append(out, u)
		}
	}
	return out
}

func removedPayeeUsername(id string) string { return payeeUsernamePrefix + "~" + id }

// ManagedPayee lists the payees the Remove / Correct actions offer: every
// payee row that has not already been removed, with whether allocations name it.
type ManagedPayee struct {
	UserRow
	Retired    bool // key released by a till join: Remove only
	KeptLocal  bool // retired and absent from the main till's bundle: a follower may Remove it
	HasPayouts bool
}

func (r *AuthRepo) ManagedPayees(ctx context.Context) ([]ManagedPayee, error) {
	users, err := r.ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("managed payees: %w", err)
	}
	named, err := ledgerNamedIDs(ctx, r.db)
	if err != nil {
		return nil, fmt.Errorf("managed payees: %w", err)
	}
	marks, err := keptLocalMarks(ctx, r.db)
	if err != nil {
		return nil, fmt.Errorf("managed payees: %w", err)
	}
	var out []ManagedPayee
	for _, u := range users {
		if u.Role != PayeeRole || IsRemovedPayee(u) {
			continue
		}
		retired := IsRetiredPayee(u)
		out = append(out, ManagedPayee{UserRow: u, Retired: retired, KeptLocal: retired && marks[u.ID], HasPayouts: named[u.ID]})
	}
	return out, nil
}

// PayeeKeptLocal reports whether the last admin-bundle apply on this till
// marked id as a row the bundle lacks (payee_kept_local, migration 135). Only
// such a row is the till's own to Remove while it follows a main till.
func (r *AuthRepo) PayeeKeptLocal(ctx context.Context, id string) (bool, error) {
	var username string
	err := r.db.QueryRowContext(ctx, `SELECT u.username FROM payee_kept_local k JOIN users u ON u.id = k.user_id
		WHERE k.user_id = ? AND u.role = ?`, id, PayeeRole).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("payee kept local: %w", err)
	}
	return stripRetireMangle(id, username) != username, nil
}

func payeeNamedByLedgerDB(ctx context.Context, q rowQuerier, id string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx,
		`SELECT (SELECT count(*) FROM worker_allocations WHERE cashier_id = ?)
		      + (SELECT count(*) FROM worker_allocations_archive WHERE cashier_id = ?)`, id, id).Scan(&n)
	return n > 0, err
}

func (r *AuthRepo) payeeInTx(ctx context.Context, tx *sql.Tx, id string) (UserRow, error) {
	var u UserRow
	var active int
	err := tx.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id).
		Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.PinHash, &active)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && u.Role != PayeeRole) {
		return UserRow{}, ErrPayeeNotFound
	}
	if err != nil {
		return UserRow{}, err
	}
	u.IsActive = active != 0
	stripped := stripRetireMangle(u.ID, u.Username)
	u.Retired = stripped != u.Username
	u.Username = stripped
	return u, nil
}

// CorrectPayeeName sets a payee's display name and re-keys its username in one
// transaction with the audit row (ids only, never either name). It returns the
// stored (normalised) name. Refused: an empty or over-long name, a retired
// row, a key another payee holds, a name a till user's display name holds.
func (r *AuthRepo) CorrectPayeeName(ctx context.Context, id, newName, actorID, nowRFC3339 string) (string, error) {
	name, username := payeeKey(newName)
	// A key ending in "~" plus this row's own id would make the live row read
	// as retired for ever (no Correct, out of the payout list).
	if !payeeNameOK(name) || strings.HasSuffix(username, "~"+strings.ToLower(id)) {
		return "", ErrPayeeNameInvalid
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("correct payee: %w", err)
	}
	defer tx.Rollback()
	cur, err := r.payeeInTx(ctx, tx, id)
	if err != nil {
		return "", err
	}
	if IsRetiredPayee(cur) {
		return "", ErrPayeeRetired
	}
	var holder string
	switch err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE username = ? AND id != ?`, username, id).Scan(&holder); {
	case err == nil:
		return "", ErrPayeeNameTaken
	case !errors.Is(err, sql.ErrNoRows):
		return "", fmt.Errorf("correct payee: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT display_name FROM users WHERE role != ? AND id != 'system'`, PayeeRole)
	if err != nil {
		return "", fmt.Errorf("correct payee: %w", err)
	}
	for rows.Next() {
		var dn string
		if err := rows.Scan(&dn); err != nil {
			rows.Close()
			return "", err
		}
		if un, _ := payeeKey(dn); strings.EqualFold(un, name) {
			rows.Close()
			return "", ErrPayeeNameHeldByUser
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET display_name = ?, username = ? WHERE id = ? AND role = ?`, name, username, id, PayeeRole); err != nil {
		return "", fmt.Errorf("correct payee: %w", err)
	}
	if err := NewPOSRepo(r.db).InsertAudit(ctx, tx, actorID, "user", id, "tips_payee_corrected", map[string]any{}, nowRFC3339, ""); err != nil {
		return "", fmt.Errorf("correct payee audit: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("correct payee: %w", err)
	}
	return name, nil
}

// RemovePayee erases a payee. No allocation (live or archive) names it: the row
// is deleted. Otherwise it is anonymised in place (display name = RemovedPayeeStoredName,
// the key released, id unchanged) so the ledger stays readable. One
// transaction with the audit row (ids only). deleted reports which happened.
func (r *AuthRepo) RemovePayee(ctx context.Context, id, actorID, nowRFC3339 string) (deleted bool, err error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("remove payee: %w", err)
	}
	defer tx.Rollback()
	cur, err := r.payeeInTx(ctx, tx, id)
	if err != nil {
		return false, err
	}
	if IsRemovedPayee(cur) {
		return false, ErrPayeeRetired
	}
	named, err := payeeNamedByLedgerDB(ctx, tx, id)
	if err != nil {
		return false, fmt.Errorf("remove payee: %w", err)
	}
	if named {
		_, err = tx.ExecContext(ctx, `UPDATE users SET display_name = ?, username = ?, is_active = 0, pin_hash = NULL WHERE id = ? AND role = ?`,
			RemovedPayeeStoredName(id), removedPayeeUsername(id), id, PayeeRole)
	} else {
		_, err = tx.ExecContext(ctx, `DELETE FROM users WHERE id = ? AND role = ?`, id, PayeeRole)
		if err == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM payee_kept_local WHERE user_id = ?`, id)
		}
	}
	if err != nil {
		return false, fmt.Errorf("remove payee: %w", err)
	}
	action := "tips_payee_anonymised"
	if !named {
		action = "tips_payee_deleted"
	}
	if err := NewPOSRepo(r.db).InsertAudit(ctx, tx, actorID, "user", id, action, map[string]any{}, nowRFC3339, ""); err != nil {
		return false, fmt.Errorf("remove payee audit: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("remove payee: %w", err)
	}
	return !named, nil
}
