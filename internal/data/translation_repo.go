package data

import (
	"context"
	"database/sql"

	"github.com/universaltill/universal-till/internal/localetag"
)

// TranslationRepo persists shop translation overrides (docs repo:
// architecture/translation-editor.md). Overrides sit above base locale files
// and plugin overlays in the translator's lookup order.
type TranslationRepo struct {
	db *sql.DB
}

func NewTranslationRepo(db *sql.DB) *TranslationRepo {
	return &TranslationRepo{db: db}
}

// ListOverrides returns every override as locale -> key -> value, the shape
// config.I18n.SetShopOverrides consumes.
// A language tag is one however it was spelled when saved (ut-docs#8880):
// locales come back normalised, and where two spellings hold the same key the
// latest edit wins.
func (r *TranslationRepo) ListOverrides(ctx context.Context) (map[string]map[string]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT locale, key, value FROM translation_overrides ORDER BY updated_at, locale`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]string{}
	for rows.Next() {
		var locale, key, value string
		if err := rows.Scan(&locale, &key, &value); err != nil {
			return nil, err
		}
		locale = localetag.Normalize(locale)
		if out[locale] == nil {
			out[locale] = map[string]string{}
		}
		out[locale][key] = value
	}
	return out, rows.Err()
}

// sameLocaleSQL matches a stored locale with a normalised one.
const sameLocaleSQL = `lower(replace(locale, '_', '-')) = ?`

// SetOverride creates or replaces one override, dropping other spellings of
// the same language's row.
func (r *TranslationRepo) SetOverride(ctx context.Context, locale, key, value, actorID, now string) error {
	locale = localetag.Normalize(locale)
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM translation_overrides WHERE `+sameLocaleSQL+` AND key = ? AND locale <> ?`, locale, key, locale); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO translation_overrides (locale, key, value, updated_at, updated_by)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(locale, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at, updated_by = excluded.updated_by
`, locale, key, value, now, actorID); err != nil {
		return err
	}
	return tx.Commit()
}

// ClearOverride removes one override (the string falls back to its base or
// plugin value). Returns whether a row existed.
func (r *TranslationRepo) ClearOverride(ctx context.Context, locale, key string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM translation_overrides WHERE `+sameLocaleSQL+` AND key = ?`, localetag.Normalize(locale), key)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
