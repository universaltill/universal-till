package common

import (
	"context"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// KeyUserApplyProofRequired is the till setting that makes the main till
// require the acting operator's PIN (actor_pin) on POST
// /api/sync/users/apply (ut-docs#7416, ADR-0115 §1 amendment 2026-12-04).
// Default off: with it off the endpoint behaves exactly as before. No
// Settings screen yet, so it is not in the settings registry.
const KeyUserApplyProofRequired = "users.apply_elevation_required"

// KeyUserApplyPINRecheck is the shop-wide switch for the sealed-PIN
// uniqueness re-check on the main till (ut-docs#7417, ADR-0115 §1 amendment
// 2026-12-05). Default off: with it off a set_pin behaves exactly as before
// on both sides. No Settings screen yet, so it is not in the settings
// registry.
const KeyUserApplyPINRecheck = "users.apply_pin_recheck"

// KeySettingsApplyProofRequired is the sibling switch for POST
// /api/sync/settings/apply (ut-docs#7905, ADR-0115 §1 amendment 2026-12-11):
// the main till then verifies the PIN of the operator holding "settings"
// (actor_pin). Separate from users.apply_elevation_required on purpose:
// settings has ~45 additional-till call sites, so enabling the users proof
// must not silently break every additional-till Settings save. Default off;
// no Settings screen yet, so it is not in the settings registry.
const KeySettingsApplyProofRequired = "settings.apply_elevation_required"

// SettingsApplyProofRequired reports whether settings.apply_elevation_required
// is on, with the same off-by-default reading as UserApplyProofRequired.
func (d *Deps) SettingsApplyProofRequired(ctx context.Context) bool {
	return d.settingOn(ctx, KeySettingsApplyProofRequired, "settings apply proof")
}

// UserApplyProofRequired reports whether the setting is on. Unset, any
// other value or a read error counts as off (a read error is logged).
func (d *Deps) UserApplyProofRequired(ctx context.Context) bool {
	return d.settingOn(ctx, KeyUserApplyProofRequired, "user apply proof")
}

// UserApplyPINRecheck reports whether users.apply_pin_recheck is on, with
// the same off-by-default reading as UserApplyProofRequired.
func (d *Deps) UserApplyPINRecheck(ctx context.Context) bool {
	return d.settingOn(ctx, KeyUserApplyPINRecheck, "user apply pin recheck")
}

func (d *Deps) settingOn(ctx context.Context, key, what string) bool {
	if d == nil || d.Db == nil {
		return false
	}
	v, _, err := data.NewSettingsRepo(d.Db).Get(ctx, key)
	if err != nil {
		logging.L().Warnf("%s: read setting: %v", what, err)
		return false
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "on":
		return true
	}
	return false
}
