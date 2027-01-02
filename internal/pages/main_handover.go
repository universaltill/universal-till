package pages

// Main-till handover on the till (ADR-0234, ut-docs#7374 and #7376).
//
// The cloud's check-in answer vouches for the shop's designated main till
// (cloudsync.Hooks.MainDesignation). When the owner has switched
// tills.main_handover_enabled on this till (default off, ADR-0234 section
// 11), the till follows it: the designated replica promotes in place, the old
// main and every other till point at the new main. Nothing is deleted, no
// snapshot replaces the database, and the till keeps selling (ADR-0003).
// Every change of the recording main is logged with its date and time (the
// till's side of the fiscal change log, section 7; Local shops upload it when
// the cloud is next reachable).

import (
	"context"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/handover"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

const (
	// fiscalChangeAction is the audit_log action of one main-till change.
	fiscalChangeAction = "fiscal_main_change"
	// Reasons of a change (ADR-0234 section 7).
	reasonCloudDesignation = "cloud_designation"
	reasonLocalPromote     = "local_promote"
	// actorCloud is the entry's actor when the cloud's designation moved the role.
	actorCloud = "cloud"
)

// promoteReplicaNow is the in-place promotion both the manager's Promote
// button (Local shops, ADR-0234 section 10) and the cloud's designation use:
// the sync identity goes, the copy of the shop's sales becomes this till's
// record, nothing is deleted. It never changes a sale's till_id (ADR-0234
// section 6: every record keeps its till id).
func promoteReplicaNow(ctx context.Context, d *common.Deps, actorID string) (salesMirrorAdoption, error) {
	if err := data.NewSettingsRepo(d.Db).PromoteReplica(ctx); err != nil {
		return salesMirrorAdoption{}, err
	}
	// ut-docs#5074 M6: a no-op when the copy was never on.
	adopted := adoptSalesMirrorOnPromote(ctx, d, actorID)
	// ut-docs#2753: no longer a replica, so no main till vouches for it.
	enroll.ForgetReplicaVouch()
	resolveReplicaSyncProblems()
	return adopted, nil
}

func handoverEnabled(ctx context.Context, d *common.Deps) bool {
	if d.Settings == nil {
		return false
	}
	v, ok, err := d.Settings.Get(ctx, handover.SettingEnabled)
	return err == nil && ok && strings.TrimSpace(v) == "1"
}

func ownDeviceID(ctx context.Context, d *common.Deps) string {
	if v, ok, _ := d.Settings.Get(ctx, "marketplace.device_id"); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return strings.TrimSpace(enroll.CurrentStatus().DeviceID)
}

// primaryHostPort turns sync.primary_url into host:port for comparison with
// the cloud's LAN address.
func primaryHostPort(u string) string {
	u = strings.TrimSpace(u)
	for _, p := range []string{"https://", "http://"} {
		u = strings.TrimPrefix(u, p)
	}
	return strings.TrimRight(u, "/")
}

// applyMainDesignation is cloudsync.Hooks.MainDesignation. It returns what it
// did (ActionNone when the switch is off or nothing changed). It never blocks
// a sale and never trusts anything but the cloud's validated block.
func applyMainDesignation(ctx context.Context, d *common.Deps, des handover.Designation) handover.Action {
	if d == nil || d.Settings == nil || !handoverEnabled(ctx, d) {
		return handover.ActionNone
	}
	primary := strings.TrimSpace(d.SyncPrimaryURL(ctx))
	followed, _, _ := d.Settings.Get(ctx, handover.SettingFollowedDevice)
	local, _, _ := d.Settings.Get(ctx, handover.SettingLocallyPromoted)
	self := handover.Self{
		Enabled:          true,
		DeviceID:         ownDeviceID(ctx, d),
		IsMain:           primary == "",
		PrimaryAddr:      primaryHostPort(primary),
		FollowedDeviceID: strings.TrimSpace(followed),
	}
	if local = strings.TrimSpace(local); local != "" {
		self.LocallyPromoted = true
		if local != handover.LocallyPromotedUnknown {
			self.StaleMainDeviceID = local
		}
	}
	if self.LocallyPromoted && self.DeviceID != "" {
		mark := local
		switch {
		case des.MainDeviceID == self.DeviceID:
			// The cloud names this till: its designation has caught up with
			// the promotion made on the till.
			mark = ""
		case self.StaleMainDeviceID == "":
			// The first designation seen since the promotion is the one that
			// was stale then: remember which device it names.
			mark = des.MainDeviceID
		case self.StaleMainDeviceID != des.MainDeviceID:
			// The cloud names a third device: the owner decided again after
			// the promotion, so this till follows (never two mains).
			mark = ""
			self.LocallyPromoted, self.StaleMainDeviceID = false, ""
		}
		if mark != local {
			if err := d.Settings.Set(ctx, handover.SettingLocallyPromoted, mark); err != nil {
				logging.L().Warnf("main handover: could not update the promoted-on-the-till mark: %v", err)
			}
		}
	}
	action := handover.Decide(self, des)
	now := time.Now().UTC()
	switch action {
	case handover.ActionBecomeMain:
		if _, err := promoteReplicaNow(ctx, d, ""); err != nil {
			logging.L().Warnf("main handover: promote on the cloud's designation failed (still a replica): %v", err)
			return handover.ActionNone
		}
		_ = d.Settings.Set(ctx, handover.SettingFollowedDevice, des.MainDeviceID)
		logMainChange(ctx, d, now, actorCloud, reasonCloudDesignation, followedOrAddr(self.FollowedDeviceID, self.PrimaryAddr), self.DeviceID, des.LinkVersion)
		reconcileSigningProof(ctx, d) // the old main's signing account is not on this till (ut-docs#8922)
	case handover.ActionDemote, handover.ActionFollow:
		// In place: only the pointer moves. Records, outbox, till id and
		// register stay; a demoted main is no longer the recorder, because
		// the whole till treats "has a sync.primary_url" as "not the main".
		if err := d.Settings.Set(ctx, "sync.primary_url", "http://"+des.LANAddress); err != nil {
			logging.L().Warnf("main handover: could not point at the new main till: %v", err)
			return handover.ActionNone
		}
		_ = d.Settings.Set(ctx, handover.SettingFollowedDevice, des.MainDeviceID)
		if action == handover.ActionDemote {
			if err := d.Settings.Set(ctx, handover.SettingWasMain, self.DeviceID); err != nil {
				logging.L().Warnf("main handover: could not note that this till was the main till: %v", err)
			}
			logMainChange(ctx, d, now, actorCloud, reasonCloudDesignation, self.DeviceID, des.MainDeviceID, des.LinkVersion)
		}
	case handover.ActionWait:
		logging.L().Infof("main handover: waiting for the new main till's address (designated %s)", des.MainDeviceID)
	}
	return action
}

func followedOrAddr(followed, addr string) string {
	if followed != "" {
		return followed
	}
	return addr
}

// markLocallyPromoted records that the manager promoted this till on the till
// (handover.SettingLocallyPromoted). staleMain is the device id of the main it
// followed until now when the till knows it ("" otherwise): the designation
// the cloud may still answer with. Written after the promotion, whose identity
// reset clears the till's sync settings.
func markLocallyPromoted(ctx context.Context, d *common.Deps, staleMain string) {
	if d == nil || d.Settings == nil {
		return
	}
	if staleMain = strings.TrimSpace(staleMain); staleMain == "" {
		staleMain = handover.LocallyPromotedUnknown
	}
	if err := d.Settings.Set(ctx, handover.SettingLocallyPromoted, staleMain); err != nil {
		logging.L().Warnf("main handover: could not mark the till as promoted on the till: %v", err)
	}
}

// logMainChange writes one fiscal change-log entry (ADR-0234 section 7) as an
// audit row: date and time (UTC), actor, old and new till, reason, whether a
// German fiscal posture is configured here, and the link_version it came
// with. Append-only; the TSE serial and counters are filled by the TSE side
// when it is ready to sign (ADR-0234 section 8), never invented here.
func logMainChange(ctx context.Context, d *common.Deps, at time.Time, actor, reason, oldTill, newTill string, linkVersion int64) {
	entry := map[string]any{
		"at":           at.Format(time.RFC3339),
		"actor":        actor,
		"old_till":     oldTill,
		"new_till":     newTill,
		"reason":       reason,
		"link_version": linkVersion,
		"provider":     fiscalProviderLabel(ctx, d),
	}
	// The cloud is not a user row: its designation is the actor in the entry,
	// and audit_log's own actor stays empty (a foreign key to users).
	auditActor := actor
	if actor == actorCloud {
		auditActor = ""
	}
	err := data.NewPOSRepo(d.Db).InsertAudit(ctx, nil, auditActor, "till", newTill, fiscalChangeAction, entry, at.Format(time.RFC3339), "")
	if err != nil {
		logging.L().Warnf("main handover: change log entry not written: %v", err)
	}
}

// germanFiscalShop reports whether this till is configured for the German
// signing device (ADR-0083 posture row), the only case where the TSE card
// guidance applies. Germany is shadow only; this is a reminder, no claim.
func germanFiscalShop(ctx context.Context, d *common.Deps) bool {
	if d == nil || d.Settings == nil {
		return false
	}
	v, ok, err := d.Settings.Get(ctx, fiscal.SigningDeviceConfiguredKey("DE"))
	return err == nil && ok && (v == "1" || v == "true")
}

func fiscalProviderLabel(ctx context.Context, d *common.Deps) string {
	if germanFiscalShop(ctx, d) {
		return "other" // cryptovision / fiskaly told apart by the TSE side
	}
	return "none"
}

// tseGuidanceHTML is the guidance shown in the handover flow of a German
// fiscal till (ADR-0234 section 8): the TSE card works in one till only and
// moves with the main. It says nothing about fiskaly: that hand-off is not
// built (sandbox only, ADR-0234 section 8). Empty for any other shop and
// while tills.main_handover_enabled is off.
func tseGuidanceHTML(ctx context.Context, d *common.Deps, locale string) string {
	// Behind the switch like the rest of the one-step handover (ADR-0234
	// section 11): the wording is legal text that waits for Skill(legal) and
	// the owner's OK, so no shop sees it while the feature is dark.
	if !handoverEnabled(ctx, d) || !germanFiscalShop(ctx, d) {
		return ""
	}
	return fmt.Sprintf(`<p class="muted" role="note">%s</p>`, html.EscapeString(httpx.T(locale, "tills.handover.tse_guidance")))
}
