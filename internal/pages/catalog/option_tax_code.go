package catalog

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

var errOptionTaxOff = errors.New("option tax codes are switched off")

// optionTaxErrorKey is the text of a refusal the person can act on, "" for
// any other error.
func optionTaxErrorKey(err error) string {
	switch {
	case errors.Is(err, errOptionTaxOff):
		return "catalog.modifiers.tax_code_off"
	case errors.Is(err, data.ErrOptionTaxCodeInvalid):
		return "catalog.modifiers.tax_code_invalid"
	case errors.Is(err, data.ErrNameInvalidCharacters):
		return "common.error.name_invalid_characters"
	}
	return ""
}

// saveOptionTaxCode saves an option form that carries the tax code field.
// While the switch is off a code can only be kept or taken off.
func saveOptionTaxCode(r *http.Request, d *common.Deps, repo *data.ModifierRepo, opt data.ModifierOption, code string) error {
	ctx := r.Context()
	create := opt.ID == ""
	if create {
		opt.ID = uuid.NewString()
	}
	if code != "" && !entitlement.OptionTaxCodes(ctx, data.NewSettingsRepo(d.Db)) {
		stored := ""
		if !create {
			var err error
			if stored, err = repo.OptionTaxCode(ctx, opt.ID); err != nil {
				return err
			}
		}
		if code != stored {
			return errOptionTaxOff
		}
	}
	changed, err := repo.SaveOptionWithTaxCode(ctx, create, opt, code)
	if err != nil || len(changed) == 0 {
		return err
	}
	if err := data.NewPOSRepo(d.Db).InsertAudit(ctx, nil, auth.UserID(r), "modifier_group", opt.GroupID, "option_tax_codes_changed",
		map[string]any{"options": changed}, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
		logging.L().Warnf("catalog: audit option tax code: %v", err)
	}
	return nil
}
