package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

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
}

// AllergenRepo reads and writes allergen declarations; the only code that
// touches the allergen_declaration columns (migration 175).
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
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("allergen declaration: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if conflict, err = editAllergensTx(ctx, tx, kind, id, AllergenEdit{Seen: seen, Next: next}); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("allergen declaration: commit: %w", err)
	}
	return conflict, nil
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
	next, conflict := allergens.Resolve(cur, e.Seen, e.Next)
	if _, err := tx.ExecContext(ctx, allergenSQL[kind].set, nullableString(next.Encode()), id); err != nil {
		return false, fmt.Errorf("allergen declaration: write %s: %w", kind, err)
	}
	return conflict, nil
}

// clearStaleAllergensTx is for writers nobody confirms record by record (an
// import, a catalogue sync, the cloud pull): when one changes what the record
// is called or described as, it may be another product, and the declaration
// made for the old one must not stand.
func clearStaleAllergensTx(ctx context.Context, tx *sql.Tx, kind, id string) error {
	if _, err := tx.ExecContext(ctx, allergenSQL[kind].set, nil, id); err != nil {
		return fmt.Errorf("allergen declaration: clear %s: %w", kind, err)
	}
	return nil
}
