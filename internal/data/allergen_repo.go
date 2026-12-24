package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/allergens"
)

// The records that carry an allergen declaration (ut-docs#8365).
const (
	AllergenItem    = "item"
	AllergenVariant = "variant"
	AllergenOption  = "option"
)

// ErrAllergenRecordNotFound: the item, variant or option does not exist.
var ErrAllergenRecordNotFound = errors.New("allergen declaration: record not found")

// allergenSQL is a fixed allow-list: the kind picks whole statements, never
// a table name spliced into SQL.
var allergenSQL = map[string]struct{ get, set, all string }{
	AllergenItem: {
		`SELECT allergen_declaration FROM items WHERE id = ?`,
		`UPDATE items SET allergen_declaration = ? WHERE id = ?`,
		`SELECT id, allergen_declaration FROM items WHERE allergen_declaration IS NOT NULL`,
	},
	AllergenVariant: {
		`SELECT allergen_declaration FROM item_variants WHERE id = ?`,
		`UPDATE item_variants SET allergen_declaration = ? WHERE id = ?`,
		`SELECT id, allergen_declaration FROM item_variants WHERE allergen_declaration IS NOT NULL`,
	},
	AllergenOption: {
		`SELECT allergen_declaration FROM item_modifier_options WHERE id = ?`,
		`UPDATE item_modifier_options SET allergen_declaration = ? WHERE id = ?`,
		`SELECT id, allergen_declaration FROM item_modifier_options WHERE allergen_declaration IS NOT NULL`,
	},
}

// AllergenEdit is one edit of a declaration: Seen is what the editing person
// had in front of them, Next what they want; nil = not declared.
type AllergenEdit struct {
	Seen, Next *allergens.Declaration
	// Actor is the user who made the edit, for the audit ("" = my. or the
	// system).
	Actor string
	// base, when set, is the value before the save this edit is part of: a
	// rename earlier in the same save has already cleared the stored value
	// (migration 179's triggers), and the person saw the old one.
	base    *allergens.Declaration
	hasBase bool
}

// AllergenRepo reads and writes allergen declarations; the only code that
// touches the allergen_declaration columns (migration 179).
type AllergenRepo struct{ db *sql.DB }

func NewAllergenRepo(db *sql.DB) *AllergenRepo { return &AllergenRepo{db: db} }

// Get returns a record's declaration (nil = not declared); found is false
// when there is no such record.
func (r *AllergenRepo) Get(ctx context.Context, kind, id string) (d *allergens.Declaration, found bool, err error) {
	return getAllergens(ctx, r.db, kind, id)
}

// All returns every declared record of kind by id. A record that is missing
// from the map is not declared.
func (r *AllergenRepo) All(ctx context.Context, kind string) (map[string]*allergens.Declaration, error) {
	q, ok := allergenSQL[kind]
	if !ok {
		return nil, fmt.Errorf("allergen declaration: unknown kind %q", kind)
	}
	rows, err := r.db.QueryContext(ctx, q.all)
	if err != nil {
		return nil, fmt.Errorf("allergen declarations: %w", err)
	}
	defer rows.Close()
	out := map[string]*allergens.Declaration{}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, fmt.Errorf("allergen declarations: %w", err)
		}
		if d := allergens.Parse(raw); d != nil {
			out[id] = d
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("allergen declarations: %w", err)
	}
	return out, nil
}

// Set applies one edit in its own transaction. conflict is true when the
// declaration changed since the person saw it: the record is then not
// declared (allergens.Resolve).
func (r *AllergenRepo) Set(ctx context.Context, kind, id string, seen, next *allergens.Declaration) (conflict bool, err error) {
	return r.SetAs(ctx, "", kind, id, seen, next)
}

// SetAs is Set on behalf of actor, who is named in the audit row written in
// the same transaction.
func (r *AllergenRepo) SetAs(ctx context.Context, actor, kind, id string, seen, next *allergens.Declaration) (conflict bool, err error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("allergen declaration: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if conflict, err = editAllergensTx(ctx, tx, kind, id, AllergenEdit{Seen: seen, Next: next, Actor: actor}); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("allergen declaration: commit: %w", err)
	}
	return conflict, nil
}

// Declared is Get without found, for callers that only compare a value
// (named apart from Get, which the settings-key scan reads as a settings
// read).
func (r *AllergenRepo) Declared(ctx context.Context, kind, id string) (*allergens.Declaration, error) {
	d, _, err := getAllergens(ctx, r.db, kind, id)
	return d, err
}

func getAllergens(ctx context.Context, q SyncQuerier, kind, id string) (*allergens.Declaration, bool, error) {
	s, ok := allergenSQL[kind]
	if !ok {
		return nil, false, fmt.Errorf("allergen declaration: unknown kind %q", kind)
	}
	var raw sql.NullString
	err := q.QueryRowContext(ctx, s.get, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("allergen declaration: read %s: %w", kind, err)
	}
	return allergens.Parse(raw.String), true, nil
}

func editAllergensTx(ctx context.Context, tx *sql.Tx, kind, id string, e AllergenEdit) (bool, error) {
	cur, found, err := getAllergens(ctx, tx, kind, id)
	if err != nil {
		return false, err
	}
	if !found {
		return false, ErrAllergenRecordNotFound
	}
	if e.hasBase {
		cur = e.base
	}
	next, conflict := allergens.Resolve(cur, e.Seen, e.Next)
	if _, err := tx.ExecContext(ctx, allergenSQL[kind].set, nullableString(next.Encode()), id); err != nil {
		return false, fmt.Errorf("allergen declaration: write %s: %w", kind, err)
	}
	// Who declared what, and when: it is food safety, so the audit row is
	// part of the same transaction and its error is the edit's error.
	if err := auditAllergensTx(ctx, tx, e.Actor, kind, id, "allergens_declared",
		map[string]any{"seen": e.Seen, "declared": e.Next, "stored": next, "conflict": conflict}); err != nil {
		return false, err
	}
	return conflict, nil
}

func auditAllergensTx(ctx context.Context, tx *sql.Tx, actor, kind, id, action string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("allergen audit: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_log (id, actor_id, entity_type, entity_id, action, data_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		uuid.NewString(), nullIfEmpty(actor), kind, id, action, string(raw), time.Now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("allergen audit: %w", err)
	}
	return nil
}

// clearStaleAllergensTx is for writers nobody confirms record by record (an
// import, a catalogue sync, the cloud pull): when one changes what the record
// is described as, it may be another product, and the declaration made for
// the old one must not stand. A rename clears in migration 179's triggers on
// every path; this covers the description and is harmless after a rename.
func clearStaleAllergensTx(ctx context.Context, tx *sql.Tx, kind, id string) error {
	cur, found, err := getAllergens(ctx, tx, kind, id)
	if err != nil || !found || cur == nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, allergenSQL[kind].set, nil, id); err != nil {
		return fmt.Errorf("allergen declaration: clear %s: %w", kind, err)
	}
	return auditAllergensTx(ctx, tx, "", kind, id, "allergens_cleared", map[string]any{"reason": "changed by an import or a sync", "was": cur})
}

// clearGroupOptionsAllergensTx clears, with an audit row each, the
// declarations of every option of a modifier group that is being renamed.
func clearGroupOptionsAllergensTx(ctx context.Context, tx *sql.Tx, groupID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM item_modifier_options WHERE group_id = ? AND allergen_declaration IS NOT NULL`, groupID)
	if err != nil {
		return fmt.Errorf("allergen declaration: group options: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("allergen declaration: group options: %w", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("allergen declaration: group options: %w", err)
	}
	for _, id := range ids {
		cur, _, err := getAllergens(ctx, tx, AllergenOption, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, allergenSQL[AllergenOption].set, nil, id); err != nil {
			return fmt.Errorf("allergen declaration: clear option: %w", err)
		}
		if err := auditAllergensTx(ctx, tx, "", AllergenOption, id, "allergens_cleared", map[string]any{"reason": "group renamed", "was": cur}); err != nil {
			return err
		}
	}
	return nil
}
