package catalog

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

var errOptionTaxOff = errors.New("option tax codes are switched off")

// errOptionTaxTills: these additional tills would still charge the item's code.
type errOptionTaxTills []data.OptionTaxTill

func (e errOptionTaxTills) Error() string { return "tills too old for option tax codes: " + e.names() }

func (e errOptionTaxTills) names() string {
	n := make([]string, len(e))
	for i, t := range e {
		n[i] = t.Name
	}
	return strings.Join(n, ", ")
}

// optionTaxPageData is what the Modifiers page says about additional tills that
// are too old. An additional till does not know its siblings: nothing there.
func optionTaxPageData(ctx context.Context, d *common.Deps, on bool) (blocking []data.OptionTaxTill, old string, err error) {
	if d.SyncPrimaryURL(ctx) != "" {
		return nil, "", nil
	}
	tills, now := data.NewTillsRepo(d.Db), time.Now()
	names, err := tills.TillsWithoutOptionTax(ctx, now)
	if err != nil || !on {
		return nil, strings.Join(names, ", "), err
	}
	blocking, err = tills.OptionTaxTills(ctx, now)
	return blocking, strings.Join(names, ", "), err
}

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
	if code != "" {
		stored := ""
		if !create {
			var err error
			if stored, err = repo.OptionTaxCode(ctx, opt.ID); err != nil {
				return err
			}
		}
		if code != stored {
			if !entitlement.OptionTaxCodes(ctx, data.NewSettingsRepo(d.Db)) {
				return errOptionTaxOff
			}
			list, err := data.NewTillsRepo(d.Db).OptionTaxTills(ctx, time.Now())
			if err != nil {
				return err
			}
			if len(list) > 0 {
				return errOptionTaxTills(list)
			}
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
