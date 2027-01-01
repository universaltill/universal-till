package data

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/shopoverrides"
	"github.com/universaltill/universal-till/internal/shoptemplate"
)

// ShopTypeDefault is one cached shop-type default: the value a shop of
// ShopType starts with for a template-defaultable setting. Version 0 is the
// code seed; a cloud row has the cloud's version (> 0).
type ShopTypeDefault struct {
	ShopType, Key, Value string
	Version              int
	UpdatedAt            string
}

// ShopTypeKey is the shop-wide setting holding the shop's type.
const ShopTypeKey = "shop.type"

// SeedShopTypeDefaults writes the code-embedded defaults (the embedded
// templates) into shop_type_default at version 0, never over a row already
// there (a cloud version stays). Idempotent; the code seed is also the fallback
// when the table has no row, so a fresh till with no cloud works either way.
func (r *SettingsRepo) SeedShopTypeDefaults(ctx context.Context) error {
	defs, err := ShopTypeMatrix()
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for typ, kv := range defs {
		for k, v := range kv {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO shop_type_default (shop_type, setting_key, value, version, updated_at) VALUES (?,?,?,0,?)`, typ, k, v, now); err != nil {
				return fmt.Errorf("seed shop type default: %w", err)
			}
		}
	}
	return tx.Commit()
}

// ReplaceCloudShopTypeDefaults makes the cached cloud defaults equal to the
// cloud's snapshot (the cloud's answer is the whole truth, so a default the
// admin removed disappears and the code seed shows through again). A row is
// taken only when its key is a whitelisted seed key with an allowed value (the
// same closed list the code seed obeys: a cloud edit can never reach a denied
// family or a per-till key). Code-seed rows (version 0) are never touched.
// Returns the number of rows kept.
func (r *SettingsRepo) ReplaceCloudShopTypeDefaults(ctx context.Context, rows []ShopTypeDefault) (int, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM shop_type_default WHERE version > 0`); err != nil {
		return 0, err
	}
	n := 0
	for _, d := range rows {
		typ := strings.TrimSpace(d.ShopType)
		if typ == "" || !shoptemplate.SeedValueValid(d.Key, d.Value) || shoptemplate.IsPerTillSeedKey(d.Key) {
			continue
		}
		v := d.Version
		if v < 1 {
			v = 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO shop_type_default (shop_type, setting_key, value, version, updated_at) VALUES (?,?,?,?,?)
ON CONFLICT(shop_type, setting_key) DO UPDATE SET value = excluded.value, version = excluded.version, updated_at = excluded.updated_at`, typ, d.Key, d.Value, v, now); err != nil {
			return 0, fmt.Errorf("replace shop type default: %w", err)
		}
		n++
	}
	return n, tx.Commit()
}

// editedDefaultVersion is the first version of a cloud row that staff changed
// in admin. Version 1 is the cloud's unedited copy of some till release's
// built-in value and version 0 a built-in value cached at an earlier boot, so
// neither beats the value this release has built in (ut-docs#9076).
const editedDefaultVersion = 2

// IsEditedShopTypeDefault reports whether a cloud row of this version was
// changed in admin.
func IsEditedShopTypeDefault(version int) bool { return version >= editedDefaultVersion }

// ShopTypeDefaults lists the defaults of a shop type, key -> value: a row
// edited in admin, else the built-in value, else (a type this till does not
// know) the unedited row.
func (r *SettingsRepo) ShopTypeDefaults(ctx context.Context, shopType string) (map[string]string, error) {
	out := map[string]string{}
	if code, err := ShopTypeMatrix(); err == nil {
		for k, v := range code[shopType] {
			out[k] = v
		}
	}
	rows, err := r.db.QueryContext(ctx, `SELECT setting_key, value, version FROM shop_type_default WHERE shop_type = ?`, shopType)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		var version int
		if err := rows.Scan(&k, &v, &version); err != nil {
			return nil, err
		}
		if _, builtIn := out[k]; builtIn && !IsEditedShopTypeDefault(version) {
			continue
		}
		out[k] = v
	}
	return out, rows.Err()
}

// EffectiveValue is the value a shop runs with for a template-defaultable key:
// the shop's own override, else the baseline its type gave it when first
// applied, else the type's default (see ShopTypeDefaults). ok
// is false when no layer has a value (the registry default then applies).
func (r *SettingsRepo) EffectiveValue(ctx context.Context, key string) (string, bool, error) {
	if !shopoverrides.IsTemplateDefault(key) {
		return "", false, nil
	}
	rawDoc, _, err := r.getRaw(ctx, shopoverrides.Key)
	if err != nil {
		return "", false, err
	}
	doc := shopoverrides.Parse(rawDoc)
	if v, ok := doc.Get(shopoverrides.KindSetting, key); ok {
		return v, true, nil
	}
	rawLedger, _, err := r.getRaw(ctx, shopoverrides.LedgerKey)
	if err != nil {
		return "", false, err
	}
	if base, ok := shopoverrides.LedgerSeeded(rawLedger); ok {
		if v := base[key]; v != "" {
			return v, true, nil
		}
	}
	typ, _, err := r.getRaw(ctx, ShopTypeKey)
	if err != nil {
		return "", false, err
	}
	typ = strings.TrimSpace(typ)
	if typ == "" {
		return "", false, nil
	}
	defaults, err := r.ShopTypeDefaults(ctx, typ)
	if err != nil {
		return "", false, err
	}
	if v := defaults[key]; v != "" {
		return v, true, nil
	}
	return "", false, nil
}
