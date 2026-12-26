package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
)

// Selected is o of this group as chosen for a sale line.
func (g ModifierGroup) Selected(o ModifierOption) SelectedModifier {
	return SelectedModifier{
		GroupID: g.ID, OptionID: o.ID, GroupName: g.Name, OptionName: o.Name,
		PriceDeltaMinor: o.PriceDeltaMinor, TaxCodeID: o.TaxCodeID, TaxRateBP: o.TaxRateBP,
	}
}

// ErrOptionTaxCodeInvalid reports a tax code that does not exist on this till
// or is switched off.
var ErrOptionTaxCodeInvalid = errors.New("this tax code does not exist on this till or is off")

// OptionTaxCodeChange is one option whose tax code changed ("" = none).
type OptionTaxCodeChange struct {
	OptionID string `json:"option_id"`
	From     string `json:"from"`
	To       string `json:"to"`
}

// SetOptionTaxCodes sets the tax codes of a modifier group's options by option
// id, "" = none, all or nothing. An option not named keeps its code. It
// answers what changed: nothing when it is applied again.
func (r *ModifierRepo) SetOptionTaxCodes(ctx context.Context, groupID string, codes map[string]string) ([]OptionTaxCodeChange, error) {
	return r.withOptionTx(ctx, func(tx *sql.Tx) ([]OptionTaxCodeChange, error) {
		if ok, err := rowExists(ctx, tx, `SELECT 1 FROM item_modifier_groups WHERE id = ?`, groupID); err != nil {
			return nil, fmt.Errorf("option tax codes: %w", err)
		} else if !ok {
			return nil, ErrModifierGroupNotFound
		}
		return setOptionTaxCodesTx(ctx, tx, groupID, codes, false)
	})
}

// SaveOptionWithTaxCode creates (create) or updates one option together with
// its tax code, so no option is ever stored without the code the person chose
// for it.
func (r *ModifierRepo) SaveOptionWithTaxCode(ctx context.Context, create bool, o ModifierOption, taxCodeID string) ([]OptionTaxCodeChange, error) {
	return r.withOptionTx(ctx, func(tx *sql.Tx) ([]OptionTaxCodeChange, error) {
		var err error
		if create {
			_, err = createOption(ctx, tx, o.ID, o.GroupID, o.Name, o.PriceDeltaMinor, o.SortOrder)
		} else {
			err = updateOption(ctx, tx, o.ID, o.Name, o.PriceDeltaMinor, o.SortOrder, o.IsActive)
		}
		if err != nil {
			return nil, err
		}
		return setOptionTaxCodesTx(ctx, tx, o.GroupID, map[string]string{o.ID: taxCodeID}, false)
	})
}

func (r *ModifierRepo) withOptionTx(ctx context.Context, f func(*sql.Tx) ([]OptionTaxCodeChange, error)) ([]OptionTaxCodeChange, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("option tax codes: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	changed, err := f(tx)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("option tax codes: commit: %w", err)
	}
	return changed, nil
}

// setOptionTaxCodesTx: allowOff takes a code that is switched off too, for the
// catalogue feed: the shop's catalogue has it on the option already.
func setOptionTaxCodesTx(ctx context.Context, tx *sql.Tx, groupID string, codes map[string]string, allowOff bool) ([]OptionTaxCodeChange, error) {
	ids := make([]string, 0, len(codes))
	for id := range codes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var changed []OptionTaxCodeChange
	for _, id := range ids {
		var stored string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(tax_code_id, '') FROM item_modifier_options WHERE id = ? AND group_id = ?`, id, groupID).Scan(&stored)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("option %s is not in this modifier group on this till", id)
		}
		if err != nil {
			return nil, fmt.Errorf("option tax codes: read: %w", err)
		}
		code := codes[id]
		if code == stored {
			continue // also keeps a code that was switched off since
		}
		if code != "" {
			ok, err := rowExistsArgs(ctx, tx, `SELECT 1 FROM tax_codes WHERE id = ? AND (is_active = 1 OR ?)`, code, allowOff)
			if err != nil {
				return nil, fmt.Errorf("option tax codes: %w", err)
			}
			if !ok {
				return nil, fmt.Errorf("option %s: %w", id, ErrOptionTaxCodeInvalid)
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE item_modifier_options SET tax_code_id = ? WHERE id = ?`, nullableString(code), id); err != nil {
			return nil, fmt.Errorf("option tax codes: write: %w", err)
		}
		changed = append(changed, OptionTaxCodeChange{OptionID: id, From: stored, To: code})
	}
	return changed, nil
}

// OptionTaxCode is an option's stored tax code, "" for none.
func (r *ModifierRepo) OptionTaxCode(ctx context.Context, optionID string) (string, error) {
	var code string
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(tax_code_id, '') FROM item_modifier_options WHERE id = ?`, optionID).Scan(&code)
	if err != nil {
		return "", fmt.Errorf("option tax code: %w", err)
	}
	return code, nil
}
