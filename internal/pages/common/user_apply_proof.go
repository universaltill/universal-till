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

// UserApplyProofRequired reports whether the setting is on. Unset, any
// other value or a read error counts as off (a read error is logged).
func (d *Deps) UserApplyProofRequired(ctx context.Context) bool {
	if d == nil || d.Db == nil {
		return false
	}
	v, _, err := data.NewSettingsRepo(d.Db).Get(ctx, KeyUserApplyProofRequired)
	if err != nil {
		logging.L().Warnf("user apply proof: read setting: %v", err)
		return false
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "on":
		return true
	}
	return false
}
