package data

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Settings history (ut-docs#8123, ADR-0254 §12-14): every change of a setting
// through SettingsRepo writes one row to setting_change_log in the SAME
// transaction as the change, so a history failure fails the write (fail
// closed) and a rollback drops the row.

// HistoryClass says how much of a change is kept.
type HistoryClass string

const (
	// HistoryFull keeps old and new value.
	HistoryFull HistoryClass = "full"
	// HistoryRedact keeps the fact of the change, never the values.
	HistoryRedact HistoryClass = "redact"
	// HistoryNone writes no row (cursors, counters, ids, last-run markers).
	HistoryNone HistoryClass = "none"
)

// Sources of a change (the column's CHECK also lists later ones).
const (
	SettingSourceUser          = "user"
	SettingSourceRemote        = "remote"
	SettingSourceShopTypeApply = "shop_type_apply"
	SettingSourceUndo          = "undo"
)

// settingHistoryMaxRunes is the longest value kept; a longer one is redacted,
// never truncated.
const settingHistoryMaxRunes = 256

// historyExcludePrefixes are non-registry families that are bookkeeping, not
// edits: they would flood the log (ADR-0254 §12). Exclusion beats redaction
// (writing nothing is stricter). A registry key decides for itself through
// settingHistoryClasses.
var historyExcludePrefixes = []string{
	"sync.", "cloudsync.", "sales_mirror.", "restore.", "till_identity.",
	"lan_discovery.", "tour.", "i18n.", "template.", "notices.lang", "notices.rev",
	"notices.relayed", "backup.offsite.", "backup.last_", "backup.copy_reminder_since",
	"registration.last_", "registration.notice_", "registration.auto_registered",
	"marketplace.device", "marketplace.terms_", "marketplace.enrolled_at",
	"marketplace.paired_at", "update.auto_last_attempt", "update.follow_",
	"update.available", "shop.template_", "shop.till_no_high_water",
	"shop.details.cloud_", "shop.notice.", "shop.context.", "shop.registers.",
}

// historyRedactPrefixes: the families no shop template may seed (the same
// list as shoptemplate.seedDenyPrefixes; a test compares them) plus invoice,
// store and marketplace.
var historyRedactPrefixes = []string{
	"payment.", "payments.", "fiscal.", "tax.", "vat.", "auth.", "staff.", "pin.",
	"permission.", "security.", "cloud.", "registration.", "privacy.", "backup.",
	"invoice.", "store.", "marketplace.",
}

func hasAnyPrefix(key string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

func historyRedactPrefixed(key string) bool { return hasAnyPrefix(key, historyRedactPrefixes) }

// SettingHistoryClassOf returns how a change of key is logged. A registry key
// uses its settingHistoryClasses entry, but never full when it is secret or in
// a redacted family; any other key is none when excluded, else redacted.
func SettingHistoryClassOf(key string) HistoryClass {
	if s, ok := LookupAgentSetting(key); ok {
		c, known := settingHistoryClasses[key]
		if !known {
			return HistoryRedact
		}
		if c == HistoryFull && (s.Secret || s.Tier == SettingTierSecret || historyRedactPrefixed(key)) {
			return HistoryRedact
		}
		return c
	}
	if hasAnyPrefix(key, historyExcludePrefixes) {
		return HistoryNone
	}
	return HistoryRedact
}

// SettingChangeContext is who or what is making a settings change.
type SettingChangeContext struct {
	Source          string
	ActorRole       string
	ActorRef        string
	GroupID         string
	TemplateID      string
	TemplateVersion int
}

type settingChangeKey struct{}

func settingChangeOf(ctx context.Context) SettingChangeContext {
	if c, ok := ctx.Value(settingChangeKey{}).(SettingChangeContext); ok {
		return c
	}
	return SettingChangeContext{}
}

// SettingChangeFromContext returns ctx's change context with defaults: source
// user, actor role system, no actor ref, no group.
func SettingChangeFromContext(ctx context.Context) SettingChangeContext {
	c := settingChangeOf(ctx)
	if c.Source == "" {
		c.Source = SettingSourceUser
	}
	if c.ActorRole == "" {
		c.ActorRole = "system"
	}
	return c
}

// WithSettingActor stamps the staff member making the change.
func WithSettingActor(ctx context.Context, role, ref string) context.Context {
	c := settingChangeOf(ctx)
	c.ActorRole, c.ActorRef = role, ref
	return context.WithValue(ctx, settingChangeKey{}, c)
}

// WithSettingSource stamps the source of the change (and, for a shop template,
// its id and version). A remote change never carries an actor: the cloud's
// created_by is not stored (ADR-0254 A2).
func WithSettingSource(ctx context.Context, source, templateID string, templateVersion int) context.Context {
	c := settingChangeOf(ctx)
	c.Source, c.TemplateID, c.TemplateVersion = source, templateID, templateVersion
	return context.WithValue(ctx, settingChangeKey{}, c)
}

// normalised is applied at write time, so a later WithSettingActor
// cannot give a remote change an actor.
func (c SettingChangeContext) normalised() SettingChangeContext {
	if c.Source == SettingSourceRemote {
		c.ActorRole, c.ActorRef = "system", ""
	}
	return c
}

// WithSettingGroup gives ctx a group id (one user action), keeping an existing one.
func WithSettingGroup(ctx context.Context) context.Context {
	c := settingChangeOf(ctx)
	if c.GroupID != "" {
		return ctx
	}
	c.GroupID = uuid.NewString()
	return context.WithValue(ctx, settingChangeKey{}, c)
}

// readSettingForHistory reads the stored value of key through q.
func readSettingForHistory(ctx context.Context, q SyncQuerier, key string) (string, bool, error) {
	return AgentSettingRaw(ctx, q, key)
}

// recordSettingChange writes the history row for a change of key from old to
// new (an absent side is !ok), inside the caller's transaction. It reports
// nothing for a no-op, an excluded key, or a shop-wide key on an additional
// till (such a till logs only its own per-till keys; shop-wide values arrive
// from the main till, whose history is the record).
func recordSettingChange(ctx context.Context, q SyncQuerier, key, oldV string, oldOK bool, newV string, newOK bool, now time.Time) error {
	if oldOK == newOK && oldV == newV {
		return nil
	}
	class := SettingHistoryClassOf(key)
	if class == HistoryNone {
		return nil
	}
	scope := "shop"
	if SettingScope(key) == SettingPerTill {
		scope = "till"
	} else if url, _, err := AgentSettingRaw(ctx, q, "sync.primary_url"); err != nil {
		return err
	} else if strings.TrimSpace(url) != "" {
		return nil
	}
	redacted := class == HistoryRedact ||
		utf8.RuneCountInString(oldV) > settingHistoryMaxRunes || utf8.RuneCountInString(newV) > settingHistoryMaxRunes
	var oldArg, newArg any
	if !redacted {
		if oldOK {
			oldArg = oldV
		}
		if newOK {
			newArg = newV
		}
	}
	c := SettingChangeFromContext(ctx).normalised()
	if c.GroupID == "" {
		c.GroupID = uuid.NewString()
	}
	var tmpl, tmplVer any
	if c.TemplateID != "" {
		tmpl, tmplVer = c.TemplateID, c.TemplateVersion
	}
	_, err := q.ExecContext(ctx, `
INSERT INTO setting_change_log
	(entry_id, at, group_id, scope, kind, key, old_value, new_value, old_default, new_default,
	 redacted, source, template_id, template_version, actor_role, actor_ref)
VALUES (?, ?, ?, ?, 'setting', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, uuid.NewString(), now.UTC().Format(settingHistoryTimeLayout), c.GroupID, scope, key, oldArg, newArg,
		b2i(!oldOK), b2i(!newOK), b2i(redacted), c.Source, tmpl, tmplVer, c.ActorRole, c.ActorRef)
	if err != nil {
		if isNoHistoryTable(err) {
			return nil // a database older than migration 149 (hand-built test schemas); the migrated till always has it
		}
		return err
	}
	return nil
}

// settingHistoryTimeLayout is fixed width, so string comparison orders by time.
const settingHistoryTimeLayout = "2006-01-02T15:04:05.000Z"

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func isNoHistoryTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table: setting_change_log")
}
