package data

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// InstallStatusRow mirrors plugin_install_status: the marketplace installer's
// bookkeeping, one row per listing this till has interacted with.
type InstallStatusRow struct {
	ListingID      string
	PluginID       string
	PluginName     string
	TargetVersion  string
	CurrentVersion string
	State          string
	MessageKey     string
	Retryable      bool
	UpdatedAt      string
}

type InstallStatusRepo struct {
	db *sql.DB
}

func NewInstallStatusRepo(db *sql.DB) *InstallStatusRepo {
	return &InstallStatusRepo{db: db}
}

// Upsert writes a listing's install-status row. Lifecycle fields (state,
// versions, message, retryable) always overwrite; the IDENTITY fields
// plugin_id and plugin_name overwrite only when the incoming value is
// non-blank. Several install-flow call sites save lifecycle-only records
// (a Requested marker, a classified failure) before/without knowing which
// plugin the listing resolves to — a blank identity there means "not known
// at this call site", never "forget it". Letting it clobber a stored
// identity broke replica pruning permanently: convergePluginSet's prune
// loop needs the record's plugin_id to uninstall a listing the primary
// removed (ut-docs#368, second review round BLOCKER). SQLite's COALESCE
// only special-cases NULL — these columns arrive as the empty string —
// hence the explicit CASE. Rows are only ever forgotten wholesale
// (DeleteForPlugin).
func (r *InstallStatusRepo) Upsert(ctx context.Context, row InstallStatusRow) error {
	retryable := 0
	if row.Retryable {
		retryable = 1
	}
	_, err := r.db.ExecContext(ctx, `
INSERT INTO plugin_install_status
    (listing_id, plugin_id, plugin_name, target_version, current_version,
     state, message_key, retryable, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(listing_id) DO UPDATE SET
    plugin_id = CASE WHEN excluded.plugin_id != '' THEN excluded.plugin_id ELSE plugin_id END,
    plugin_name = CASE WHEN excluded.plugin_name != '' THEN excluded.plugin_name ELSE plugin_name END,
    target_version = excluded.target_version,
    current_version = excluded.current_version,
    state = excluded.state,
    message_key = excluded.message_key,
    retryable = excluded.retryable,
    updated_at = excluded.updated_at`,
		row.ListingID, row.PluginID, row.PluginName, row.TargetVersion,
		row.CurrentVersion, row.State, row.MessageKey, retryable, row.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert install status: %w", err)
	}
	return nil
}

const installStatusCols = `listing_id, COALESCE(plugin_id,''), COALESCE(plugin_name,''),
COALESCE(target_version,''), COALESCE(current_version,''), state,
COALESCE(message_key,''), retryable, updated_at`

func scanInstallStatus(scan func(dest ...any) error) (InstallStatusRow, error) {
	var row InstallStatusRow
	var retryable int
	err := scan(&row.ListingID, &row.PluginID, &row.PluginName, &row.TargetVersion,
		&row.CurrentVersion, &row.State, &row.MessageKey, &retryable, &row.UpdatedAt)
	row.Retryable = retryable != 0
	return row, err
}

func (r *InstallStatusRepo) Get(ctx context.Context, listingID string) (InstallStatusRow, bool, error) {
	row, err := scanInstallStatus(r.db.QueryRowContext(ctx,
		`SELECT `+installStatusCols+` FROM plugin_install_status WHERE listing_id = ?`, listingID).Scan)
	if err == sql.ErrNoRows {
		return InstallStatusRow{}, false, nil
	}
	if err != nil {
		return InstallStatusRow{}, false, fmt.Errorf("get install status: %w", err)
	}
	return row, true, nil
}

func (r *InstallStatusRepo) List(ctx context.Context) ([]InstallStatusRow, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+installStatusCols+` FROM plugin_install_status`)
	if err != nil {
		return nil, fmt.Errorf("list install status: %w", err)
	}
	defer rows.Close()
	var out []InstallStatusRow
	for rows.Next() {
		row, err := scanInstallStatus(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scan install status: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// DeleteForListing removes one listing's record, only while it still names pluginID
// (compare-and-delete: a concurrent re-key/reinstall to another plugin is kept). ut-docs#7034.
func (r *InstallStatusRepo) DeleteForListing(ctx context.Context, listingID, pluginID string) error {
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM plugin_install_status WHERE listing_id = ? AND plugin_id = ?`, listingID, pluginID)
	if err != nil {
		return fmt.Errorf("delete install status for listing: %w", err)
	}
	return nil
}

// DeleteForPlugin removes records for a plugin id (records are keyed by
// listing id; uninstall clears by the installed plugin's id).
func (r *InstallStatusRepo) DeleteForPlugin(ctx context.Context, pluginID string) error {
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM plugin_install_status WHERE plugin_id = ?`, pluginID)
	if err != nil {
		return fmt.Errorf("delete install status: %w", err)
	}
	return nil
}

// DeleteFailedForListings removes the FAILED records of the given listings
// in one statement and reports how many rows went. Till-local bookkeeping,
// not business data (ut-docs#7769: stale "install failed" rows of
// cloud-hosted listings). Rows in any other state (an active row maps a
// listing to its installed plugin) are left alone.
func (r *InstallStatusRepo) DeleteFailedForListings(ctx context.Context, listingIDs []string) (int64, error) {
	if len(listingIDs) == 0 {
		return 0, nil
	}
	args := make([]any, 0, len(listingIDs))
	for _, id := range listingIDs {
		args = append(args, id)
	}
	q := `DELETE FROM plugin_install_status WHERE state = 'failed' AND listing_id IN (?` +
		strings.Repeat(",?", len(listingIDs)-1) + `)`
	res, err := r.db.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, fmt.Errorf("delete failed install status for listings: %w", err)
	}
	return res.RowsAffected()
}
