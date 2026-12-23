package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// TillsRepo manages enrolled replica tills on the primary (ADR-0011 D1).
type TillsRepo struct{ db *sql.DB }

func NewTillsRepo(db *sql.DB) *TillsRepo { return &TillsRepo{db: db} }

type TillRow struct {
	ID         string
	Name       string
	EnrolledAt string
	LastSeenAt string
	// Role is TillRoleAdditional or TillRoleSatellite (migration 067,
	// ut-docs#2781). Until #1154 a satellite has no runtime behaviour of its
	// own: the role labels the till and gates its device profile.
	Role string
	// TLSPinned is set once the till has authenticated a sync request over
	// pinned LAN TLS (till_tls_pinned, ut-docs#2737). Filled by
	// TillByBearerHashAt only.
	TLSPinned bool
	// BearerPrev is set when the caller authenticated with the till's
	// previous bearer (still in its rotation grace, ut-docs#5198);
	// BearerPending when that previous bearer's grace has not started
	// because the new one was never used. RotateDue asks the caller to swap
	// its bearer (POST /api/sync/bearer/rotate). All three are filled by
	// TillByBearerHashAt only.
	BearerPrev    bool
	BearerPending bool
	RotateDue     bool
	// DeviceID is the cloud device id the till joined with ("" for a row
	// enrolled before migration 118, or by a till that sent none).
	DeviceID string
}

// Till roles (ut-docs#2781): the values tills.role and
// pending_pairings.requested_role accept (migration 067's CHECK).
const (
	TillRoleAdditional = "additional"
	TillRoleSatellite  = "satellite"
)

// TillRoleCardReader is a PAIRING role only (ut-docs#6538, ADR-0198 §6.2): a
// phone that takes card taps and holds no shop data. It is never a till role
// (tills.role stays additional|satellite), so it can never enrol a till.
const TillRoleCardReader = "card_reader"

// ValidTillRole reports whether role is one of the two till roles.
func ValidTillRole(role string) bool {
	return role == TillRoleAdditional || role == TillRoleSatellite
}

// ValidPairingRole reports whether role is a role a pairing request can ask
// for: a till role or card_reader. The empty role is never valid here.
func ValidPairingRole(role string) bool {
	return ValidTillRole(role) || role == TillRoleCardReader
}

// InsertTill enrols a replica as an additional till, granting it the next
// receipt prefix (EnrolTillPrefix); the caller hashes the bearer.
func (r *TillsRepo) InsertTill(ctx context.Context, name, bearerHash string) (string, error) {
	id, _, _, err := r.EnrolTillPrefix(ctx, name, bearerHash, TillRoleAdditional, "")
	return id, err
}

// RoleByID returns an enrolled till's role; ok is false for an unknown id.
func (r *TillsRepo) RoleByID(ctx context.Context, id string) (role string, ok bool, err error) {
	err = r.db.QueryRowContext(ctx, `SELECT role FROM tills WHERE id = ?`, id).Scan(&role)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("till role: %w", err)
	}
	return role, true, nil
}

// SetRole changes an enrolled till's role (ut-docs#2781) and returns the
// role it had before. ok is false for an unknown id. Writing the same role
// back is a no-op: migration 067's trigger bumps sync_admin_version only on
// a real change. The caller validates the role.
func (r *TillsRepo) SetRole(ctx context.Context, id, role string) (old string, ok bool, err error) {
	if !ValidTillRole(role) {
		return "", false, fmt.Errorf("set till role: invalid role %q", role)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, fmt.Errorf("set till role: %w", err)
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT role FROM tills WHERE id = ?`, id).Scan(&old)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("set till role: %w", err)
	}
	if old != role {
		if _, err = tx.ExecContext(ctx, `UPDATE tills SET role = ? WHERE id = ?`, role, id); err != nil {
			return "", false, fmt.Errorf("set till role: %w", err)
		}
	}
	if err = tx.Commit(); err != nil {
		return "", false, fmt.Errorf("set till role: %w", err)
	}
	return old, true, nil
}

// UpdateName sets an enrolled till's display name to the name that till
// reports for itself (ut-docs#3294). It writes only when the name really
// changed, so a repeated report never bumps sync_admin_version (migration
// 023's tills trigger fires on a name change); changed says whether it did.
// The caller validates the name.
func (r *TillsRepo) UpdateName(ctx context.Context, id, name string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE tills SET name = ? WHERE id = ? AND name IS NOT ?`, name, id, name)
	if err != nil {
		return false, fmt.Errorf("update till name: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update till name: %w", err)
	}
	return n > 0, nil
}

// ListTills returns enrolled tills, newest first.
func (r *TillsRepo) ListTills(ctx context.Context) ([]TillRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT id, name, enrolled_at, COALESCE(last_seen_at, ''), role, COALESCE(device_id, '')
FROM tills ORDER BY enrolled_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("list tills: %w", err)
	}
	defer rows.Close()
	var out []TillRow
	for rows.Next() {
		var t TillRow
		if err := rows.Scan(&t.ID, &t.Name, &t.EnrolledAt, &t.LastSeenAt, &t.Role, &t.DeviceID); err != nil {
			return nil, fmt.Errorf("scan till: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// NameTakenExcept reports whether a name is taken (case-insensitively, as
// enrolment compares it), skipping the row whose id is exceptID (none
// when blank): a joined till's synced roster holds its own row, which its
// own rename must not collide with (ut-docs#3308). The fold is done in Go
// (strings.EqualFold), not SQL lower(), which only folds ASCII and would miss
// "Ünite" vs "ünite" on the tr/fa/ar installs.
func (r *TillsRepo) NameTakenExcept(ctx context.Context, name, exceptID string) (bool, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, name FROM tills`)
	if err != nil {
		return false, fmt.Errorf("till name taken: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, existing string
		if err := rows.Scan(&id, &existing); err != nil {
			return false, fmt.Errorf("scan till name: %w", err)
		}
		if exceptID != "" && id == exceptID {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(existing), strings.TrimSpace(name)) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("till name taken: %w", err)
	}
	return false, nil
}

// MarkTLSPinned records that the till authenticated a sync request over
// pinned LAN TLS (ADR-0114 §7, ut-docs#2737); idempotent. An unknown till id
// fails on the foreign key rather than leaving an orphan row.
func (r *TillsRepo) MarkTLSPinned(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO till_tls_pinned (till_id, pinned_at) VALUES (?, ?) ON CONFLICT(till_id) DO NOTHING`,
		id, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("mark till tls pinned: %w", err)
	}
	return nil
}

// AllTillsTLSPinned reports whether this main till has at least one enrolled
// till and every one of them has a till_tls_pinned row — the condition under
// which plain-HTTP peer sync closes entirely (ADR-0114 §7, ut-docs#4411).
// Zero tills is false: nothing yet shows the fleet speaks TLS.
func (r *TillsRepo) AllTillsTLSPinned(ctx context.Context) (bool, error) {
	var total, unpinned int
	err := r.db.QueryRowContext(ctx, `
SELECT COUNT(*), COALESCE(SUM(CASE WHEN p.till_id IS NULL THEN 1 ELSE 0 END), 0)
FROM tills t LEFT JOIN till_tls_pinned p ON p.till_id = t.id`).Scan(&total, &unpinned)
	if err != nil {
		return false, fmt.Errorf("all tills tls pinned: %w", err)
	}
	return total > 0 && unpinned == 0, nil
}

// TouchLastSeen refreshes a till's last_seen_at without a bearer lookup —
// the main-till link (ADR-0114) calls it for a linked till's frames, so
// table-claim TTLs keep treating a linked till as alive. last_seen_at is a
// redactCol, so this never bumps sync_admin_version (migration 023).
func (r *TillsRepo) TouchLastSeen(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE tills SET last_seen_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return fmt.Errorf("touch till last seen: %w", err)
	}
	return nil
}

// DeleteTill revokes a replica's enrolment.
func (r *TillsRepo) DeleteTill(ctx context.Context, id string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("delete till: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM tills WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete till: %w", err)
	}
	// ut-docs#7597: its failure counts go with it; its quarantined entries
	// stay (ADR-0065).
	if _, err := tx.ExecContext(ctx, `DELETE FROM sync_journal_failures WHERE till_id = ?`, id); err != nil {
		return fmt.Errorf("delete till journal failures: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("delete till: %w", err)
	}
	return nil
}

// SeenWithin reports whether the till was last seen no longer ago than d
// before now (a till never seen is not).
func (t TillRow) SeenWithin(now time.Time, d time.Duration) bool {
	seen, err := time.Parse(time.RFC3339, t.LastSeenAt)
	return err == nil && now.Sub(seen) <= d
}

// TillByName finds an enrolled till by name, trimmed and case-insensitive
// (the same fold NameTaken uses).
func (r *TillsRepo) TillByName(ctx context.Context, name string) (TillRow, bool, error) {
	list, err := r.ListTills(ctx)
	if err != nil {
		return TillRow{}, false, fmt.Errorf("till by name: %w", err)
	}
	for _, t := range list {
		if strings.EqualFold(strings.TrimSpace(t.Name), strings.TrimSpace(name)) {
			return t, true, nil
		}
	}
	return TillRow{}, false, nil
}

// TillByDeviceID finds the enrolled till that joined with deviceID (ut-docs#7097,
// migration 118). An empty id never matches (rows enrolled earlier hold "").
func (r *TillsRepo) TillByDeviceID(ctx context.Context, deviceID string) (TillRow, bool, error) {
	if deviceID == "" {
		return TillRow{}, false, nil
	}
	var id string
	err := r.db.QueryRowContext(ctx, `SELECT id FROM tills WHERE device_id = ? LIMIT 1`, deviceID).Scan(&id)
	if err == sql.ErrNoRows {
		return TillRow{}, false, nil
	}
	if err != nil {
		return TillRow{}, false, fmt.Errorf("till by device id: %w", err)
	}
	list, err := r.ListTills(ctx)
	if err != nil {
		return TillRow{}, false, fmt.Errorf("till by device id: %w", err)
	}
	for _, t := range list {
		if t.ID == id {
			return t, true, nil
		}
	}
	return TillRow{}, false, nil
}

// SetDeviceID records the device id a till joined with. CALLERS MUST HOLD PROOF
// (a manager's approval naming the device, or a cloud answer): never pass a
// device id read from a till's own request body (ut-docs#7654). One device id belongs to
// one till row, the first to claim it: a later row asserting the same id gets
// none, so a lookup by device id is never ambiguous and a self-asserted id never
// moves a device id off the till that really holds it (ut-docs#7097 review).
func (r *TillsRepo) SetDeviceID(ctx context.Context, id, deviceID string) error {
	if _, err := r.db.ExecContext(ctx, `
UPDATE tills SET device_id = ? WHERE id = ?
  AND NOT EXISTS (SELECT 1 FROM tills WHERE device_id = ? AND id <> ?)`, deviceID, id, deviceID, id); err != nil {
		return fmt.Errorf("set till device id: %w", err)
	}
	return nil
}

// BackfillDeviceIDs fills EMPTY tills.device_id values from the cloud's fleet
// list (till id -> device id as the account recorded it; ut-docs#7654). It is
// the proof for rows enrolled before the id was recorded (migration 118) or
// without an approval that named the device. Never overwrites a held id, never
// gives one device id to two rows (first claim wins), ignores unknown till ids.
// It returns how many rows it filled.
func (r *TillsRepo) BackfillDeviceIDs(ctx context.Context, tillToDevice map[string]string) (int, error) {
	filled := 0
	for tillID, dev := range tillToDevice {
		dev = strings.TrimSpace(dev)
		if tillID == "" || dev == "" || len(dev) > 64 {
			continue
		}
		res, err := r.db.ExecContext(ctx, `
UPDATE tills SET device_id = ? WHERE id = ? AND COALESCE(device_id, '') = ''
  AND NOT EXISTS (SELECT 1 FROM tills WHERE device_id = ? AND id <> ?)`, dev, tillID, dev, tillID)
		if err != nil {
			return filled, fmt.Errorf("backfill till device id: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			filled += int(n)
		}
	}
	return filled, nil
}

// ReplaceEnrolmentDevice moves a till row's device id to the new device after a
// manager approved "replace this old entry" (ut-docs#7098). It is used ONLY in
// that approved branch (a self-asserted id never reaches it) and returns the
// id it replaced so the register link can keep it as superseded_by. An id held
// by another row is refused and nothing changes.
func (r *TillsRepo) ReplaceEnrolmentDevice(ctx context.Context, id, newDeviceID string) (oldDeviceID string, err error) {
	if newDeviceID == "" {
		return "", nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("replace till device id: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(device_id, '') FROM tills WHERE id = ?`, id).Scan(&oldDeviceID); err != nil {
		return "", fmt.Errorf("replace till device id: %w", err)
	}
	var held int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tills WHERE device_id = ? AND id <> ?`, newDeviceID, id).Scan(&held); err != nil {
		return "", fmt.Errorf("replace till device id: %w", err)
	}
	if held > 0 {
		return "", fmt.Errorf("replace till device id: held by another till")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tills SET device_id = ? WHERE id = ?`, newDeviceID, id); err != nil {
		return "", fmt.Errorf("replace till device id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("replace till device id: %w", err)
	}
	return oldDeviceID, nil
}

// ErrTillStillLive: the till to replace was seen too recently to be gone.
var ErrTillStillLive = errors.New("till is still live")

// ReplaceEnrolment re-enrols an existing till on a new device (ut-docs#7057,
// ut-docs#5058): same till id, name and receipt prefix, a new bearer, the old
// bearer and its TLS pin gone, in one transaction. An unknown id is an error,
// and so is a till seen since liveSince: the check is inside the UPDATE, so a
// device that came back between the caller's look and this write is not
// taken over (ErrTillStillLive).
func (r *TillsRepo) ReplaceEnrolment(ctx context.Context, id, bearerHash, role string, liveSince time.Time) error {
	if !ValidTillRole(role) {
		return fmt.Errorf("replace enrolment: invalid role %q", role)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("replace enrolment: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, `
UPDATE tills SET bearer_hash = ?, role = ?, bearer_issued_at = ?, bearer_prev_hash = NULL, bearer_prev_expires_at = NULL, last_seen_at = ?
WHERE id = ? AND (last_seen_at IS NULL OR last_seen_at < ?)`, bearerHash, role, now, now, id, liveSince.UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("replace enrolment: update: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var one int
		if qerr := tx.QueryRowContext(ctx, `SELECT 1 FROM tills WHERE id = ?`, id).Scan(&one); qerr == nil {
			return ErrTillStillLive
		}
		return fmt.Errorf("replace enrolment: till %s not found", id)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM till_tls_pinned WHERE till_id = ?`, id); err != nil {
		return fmt.Errorf("replace enrolment: clear pin: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("replace enrolment: commit: %w", err)
	}
	return nil
}

// ReceiptPrefixOf returns the receipt prefix a till was granted ("" if none).
func (r *TillsRepo) ReceiptPrefixOf(ctx context.Context, id string) (string, error) {
	var p string
	err := r.db.QueryRowContext(ctx, `SELECT receipt_prefix FROM tills WHERE id = ?`, id).Scan(&p)
	if err != nil && err != sql.ErrNoRows {
		return "", fmt.Errorf("receipt prefix of till: %w", err)
	}
	return p, nil
}
