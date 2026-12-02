package common

import (
	"context"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/logging"
)

// KeyUserChangeNudge is the till setting that gates the user-change nudge on
// the main till and the pull-time session revoke on an additional till
// (ut-docs#2758, ADR-0115 §3 amendment). Default off: with it off nothing
// here changes behaviour.
const KeyUserChangeNudge = "sync.user_change_nudge"

// UserChangeNudgeEnabled reports whether the setting is on. A read error is
// logged and counts as off (fail to today's behaviour, never to a revoke).
func (d *Deps) UserChangeNudgeEnabled(ctx context.Context) bool {
	if d == nil || d.Db == nil {
		return false
	}
	v, _, err := data.NewSettingsRepo(d.Db).Get(ctx, KeyUserChangeNudge)
	if err != nil {
		logging.L().Warnf("user change nudge: read setting: %v", err)
		return false
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "on":
		return true
	}
	return false
}

// NudgeUserChange tells linked additional tills to pull the admin bundle
// now, after a user, PIN or role change has committed on this main till
// (ut-docs#2758). Latency only: the link carries no data (ADR-0114 §2), and
// a missed nudge or an offline additional till converges on its next poll,
// which also revokes the changed user's sessions. Non-blocking and nil-Link
// safe; call it only after the change committed.
func (d *Deps) NudgeUserChange(ctx context.Context) {
	if !d.UserChangeNudgeEnabled(ctx) {
		return
	}
	d.NudgeLink(fleetlink.ScopeAdmin)
}
