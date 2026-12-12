package data

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/shopoverrides"
)

// The shop's setting history (ADR-0254 decision 12, ut-docs#8123; sync-ready
// per ADR-0255). One recorder, here, inside the settings repository's write
// path: it runs in the same transaction as the setting it describes, so no
// write a manager can make is missed and no row exists for a write that
// rolled back.

// History sources (the `source` column).
const (
	ChangeSourceUser          = "user"
	ChangeSourceShopTypeApply = "shop_type_apply"
	ChangeSourceReset         = "reset"
	ChangeSourceTemplate      = "template_version"
	ChangeSourceUndo          = "undo"
	ChangeSourceMigration     = "migration"
)

// Retention (ADR-0254 decision 14): 90 days or 5,000 rows, whichever is
// smaller; a row younger than MinKeepAge is never pruned.
const (
	ChangeLogMaxAge  = 90 * 24 * time.Hour
	ChangeLogMaxRows = 5000
	ChangeLogMinKeep = 7 * 24 * time.Hour
	maxLoggedValue   = 256
)

// ChangeContext says who and why for the writes made with the context that
// carries it. A write whose context has neither a ChangeContext nor a
// signed-in user (a background job, a sync pull) is not history.
type ChangeContext struct {
	Source          string // one of ChangeSource*; "" is "user"
	GroupID         string // rows of one action share it; "" = the recorder makes one per write
	ActorRole       string // role label at the time; never a name or a PIN
	ActorRef        string // opaque staff id; "" is the system
	TemplateID      string
	TemplateVersion int
	Scope           string // "shop" (default) or "till"
}

type changeCtxKey struct{}

// WithChange returns ctx carrying cc.
func WithChange(ctx context.Context, cc ChangeContext) context.Context {
	return context.WithValue(ctx, changeCtxKey{}, cc)
}

// NewChangeGroupID is a fresh id for the rows of one action.
func NewChangeGroupID() string { return uuid.NewString() }

// changeActorResolver finds the signed-in user of a request context; the
// pages package installs it (data cannot import auth).
var changeActorResolver func(ctx context.Context) (role, ref string, ok bool)

// SetChangeActorResolver installs the resolver (once, at start).
func SetChangeActorResolver(f func(ctx context.Context) (role, ref string, ok bool)) {
	changeActorResolver = f
}

func changeFrom(ctx context.Context) (ChangeContext, bool) {
	cc, ok := ctx.Value(changeCtxKey{}).(ChangeContext)
	if !ok {
		if changeActorResolver == nil {
			return ChangeContext{}, false
		}
		role, ref, found := changeActorResolver(ctx)
		if !found {
			return ChangeContext{}, false
		}
		cc = ChangeContext{ActorRole: role, ActorRef: ref}
	} else if cc.ActorRole == "" && cc.ActorRef == "" && changeActorResolver != nil {
		if role, ref, found := changeActorResolver(ctx); found {
			cc.ActorRole, cc.ActorRef = role, ref
		}
	}
	if cc.Source == "" {
		cc.Source = ChangeSourceUser
	}
	if cc.Scope == "" {
		cc.Scope = "shop"
	}
	return cc, true
}

// Keys that are machinery, not a choice the shop made: never logged.
var historyNoisePrefixes = []string{
	"sync.", "tour.", "lan_discovery.", "diagnostics.", "install.", "cloudsync.",
	"marketplace.", "template.", "shop.overrides", "shop.template_", "shop.legacy_layout_off",
	"shop.items_demotion", "menu.", "setup.", "locations.", "till.", "fiscal.pending",
}

var historyNoiseSuffixes = []string{"_at", "_cursor", "_generation", "_count", "_seen", "_epoch", "_state"}

// Families whose values are never recorded: payments, tax, staff, PIN,
// credentials (the denied families of ADR-0254 decision 3) and personal
// contact or receipt text. The key is recorded, the value is not.
var historyRedactPrefixes = []string{
	"payment.", "payments.", "fiscal.", "tax.", "vat.", "auth.", "staff.", "pin.", "permission.",
	"security.", "cloud.", "registration.", "privacy.", "backup.", "users.",
	"store.name", "store.address", "store.phone", "store.email", "store.contact", "store.vat",
	"store.tax", "store.company", "shop.details", "shop.address", "receipt.header", "receipt.footer",
	"receipt.voucher_slip_text", "delivery.",
}

var historyRedactContains = []string{"token", "secret", "password", "bearer", "credential", "apikey", "api_key", "pin_", "_pin", "email", "phone", "address"}

// HistoryPolicy says whether a settings key is recorded and whether its
// values are withheld.
func HistoryPolicy(key string) (logged, redacted bool) {
	if key == "" || key == shopoverrides.MigratedKey {
		return false, false
	}
	for _, p := range historyNoisePrefixes {
		if strings.HasPrefix(key, p) {
			return false, false
		}
	}
	for _, s := range historyNoiseSuffixes {
		if strings.HasSuffix(key, s) {
			return false, false
		}
	}
	for _, p := range historyRedactPrefixes {
		if strings.HasPrefix(key, p) {
			return true, true
		}
	}
	lk := strings.ToLower(key)
	for _, c := range historyRedactContains {
		if strings.Contains(lk, c) {
			return true, true
		}
	}
	if meta, ok := registryEntry(key); ok && meta.Tier == SettingTierSecret {
		return true, true
	}
	return true, false
}

// registryEntry is the settings-registry row of key.
func registryEntry(key string) (AgentSetting, bool) {
	for _, s := range AgentSettings {
		if s.Key == key {
			return s, true
		}
	}
	return AgentSetting{}, false
}

// historyWanted reports whether a write made with ctx is recorded.
func historyWanted(ctx context.Context) bool {
	_, ok := changeFrom(ctx)
	return ok
}

// ChangeLogRow is one history row as stored.
type ChangeLogRow struct {
	ID                     int64
	EntryID, At, GroupID   string
	Scope, Kind, Key       string
	OldValue, NewValue     string
	OldDefault, NewDefault bool
	Redacted               bool
	Source                 string
	TemplateID             string
	TemplateVersion        int
	ActorRole, ActorRef    string
	UndoneBy               string
	Rev                    int
	SyncState              string
}

type pendingChange struct {
	kind, key, oldV, newV string
	oldSet, newSet        bool
	redacted              bool
}

// collectHistoryOlds reads the stored value of every loggable key of kv and
// the old overrides document (when kv writes it), before the upserts.
func collectHistoryOlds(ctx context.Context, tx SyncQuerier, kv map[string]string) (olds map[string]string, oldDoc string, err error) {
	olds = map[string]string{}
	for k := range kv {
		if k == shopoverrides.Key {
			if oldDoc, err = txGet(ctx, tx, k); err != nil {
				return nil, "", err
			}
			continue
		}
		if logged, _ := HistoryPolicy(k); !logged {
			continue
		}
		v, err := txGet(ctx, tx, k)
		if err != nil {
			return nil, "", err
		}
		olds[k] = v
	}
	return olds, oldDoc, nil
}

func clip(v string, redacted bool) (string, bool) {
	if redacted || len(v) > maxLoggedValue {
		return "", true
	}
	return v, false
}

// recordChanges writes the history rows for a write whose stored values were
// in olds (keys) and oldDoc (overrides document) before it.
func recordChanges(ctx context.Context, tx SyncQuerier, kv, olds map[string]string, oldDoc string, now time.Time) error {
	cc, ok := changeFrom(ctx)
	if !ok {
		return nil
	}
	var rows []pendingChange
	for k, oldV := range olds {
		newV := kv[k]
		if oldV == newV {
			continue
		}
		_, red := HistoryPolicy(k)
		ov, r1 := clip(oldV, red)
		nv, r2 := clip(newV, red)
		rows = append(rows, pendingChange{kind: shopoverrides.KindSetting, key: k, oldV: ov, newV: nv,
			oldSet: oldV != "", newSet: newV != "", redacted: red || r1 || r2})
	}
	if raw, has := kv[shopoverrides.Key]; has {
		before, after := shopoverrides.Parse(oldDoc), shopoverrides.Parse(raw)
		seen := map[string]bool{}
		for _, doc := range []shopoverrides.Doc{before, after} {
			for _, tile := range doc.Keys(shopoverrides.KindMenu) {
				if seen[tile] {
					continue
				}
				seen[tile] = true
				ov, oHas := before.Get(shopoverrides.KindMenu, tile)
				nv, nHas := after.Get(shopoverrides.KindMenu, tile)
				if ov == nv && oHas == nHas {
					continue
				}
				rows = append(rows, pendingChange{kind: shopoverrides.KindMenu, key: tile, oldV: ov, newV: nv, oldSet: oHas, newSet: nHas})
			}
		}
	}
	if len(rows) == 0 {
		return nil
	}
	group := cc.GroupID
	if group == "" {
		group = NewChangeGroupID()
	}
	at := now.UTC().Format(time.RFC3339)
	for _, p := range rows {
		var ov, nv any
		if p.oldSet && !p.redacted {
			ov = p.oldV
		}
		if p.newSet && !p.redacted {
			nv = p.newV
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO setting_change_log
 (entry_id, at, group_id, scope, kind, key, old_value, new_value, old_default, new_default, redacted,
  source, template_id, template_version, actor_role, actor_ref, rev, sync_state, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,1,'local',?)`,
			uuid.NewString(), at, group, cc.Scope, p.kind, p.key, ov, nv,
			b2i(!p.oldSet), b2i(!p.newSet), b2i(p.redacted),
			cc.Source, cc.TemplateID, cc.TemplateVersion, cc.ActorRole, cc.ActorRef, at); err != nil {
			return err
		}
	}
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// PruneChangeLog applies the retention bound: rows older than 90 days go, then
// the oldest rows beyond 5,000; a row younger than 7 days is never pruned.
// Returns the number of rows removed.
func (r *SettingsRepo) PruneChangeLog(ctx context.Context, now time.Time) (int64, error) {
	return r.pruneChangeLog(ctx, now, ChangeLogMaxAge, ChangeLogMaxRows, ChangeLogMinKeep)
}

func (r *SettingsRepo) pruneChangeLog(ctx context.Context, now time.Time, maxAge time.Duration, maxRows int, minKeep time.Duration) (int64, error) {
	old := now.Add(-maxAge).UTC().Format(time.RFC3339)
	young := now.Add(-minKeep).UTC().Format(time.RFC3339)
	var removed int64
	res, err := r.db.ExecContext(ctx, `DELETE FROM setting_change_log WHERE at < ? AND at < ?`, old, young)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	removed += n
	res, err = r.db.ExecContext(ctx, `
DELETE FROM setting_change_log
WHERE at < ? AND id NOT IN (SELECT id FROM setting_change_log ORDER BY id DESC LIMIT ?)`, young, maxRows)
	if err != nil {
		return removed, err
	}
	n, _ = res.RowsAffected()
	return removed + n, nil
}

// ChangeLogSince lists rows newer than since, newest first (the Recent
// changes view reads only this local table, so it works offline).
func (r *SettingsRepo) ChangeLogSince(ctx context.Context, since time.Time, limit int) ([]ChangeLogRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT id, entry_id, at, group_id, scope, kind, key, old_value, new_value, old_default, new_default, redacted,
       source, template_id, template_version, actor_role, actor_ref, undone_by, rev, sync_state
FROM setting_change_log WHERE at >= ? ORDER BY id DESC LIMIT ?`, since.UTC().Format(time.RFC3339), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChangeLogRow
	for rows.Next() {
		var c ChangeLogRow
		var ov, nv sql.NullString
		var od, nd, red int
		if err := rows.Scan(&c.ID, &c.EntryID, &c.At, &c.GroupID, &c.Scope, &c.Kind, &c.Key, &ov, &nv, &od, &nd, &red,
			&c.Source, &c.TemplateID, &c.TemplateVersion, &c.ActorRole, &c.ActorRef, &c.UndoneBy, &c.Rev, &c.SyncState); err != nil {
			return nil, err
		}
		c.OldValue, c.NewValue = ov.String, nv.String
		c.OldDefault, c.NewDefault, c.Redacted = od == 1, nd == 1, red == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

// MarkChangeUndone sets the back-link of a row to the entry_id of its undo
// row and bumps rev (the one permitted update; a 'sent' row goes back to
// 'pending' so the cloud learns of it).
func (r *SettingsRepo) MarkChangeUndone(ctx context.Context, entryID, undoEntryID string) error {
	_, err := r.db.ExecContext(ctx, `
UPDATE setting_change_log
SET undone_by = ?, rev = rev + 1, updated_at = ?,
    sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END
WHERE entry_id = ? AND undone_by = ''`, undoEntryID, time.Now().UTC().Format(time.RFC3339), entryID)
	return err
}

// ChangeLogGroup lists the rows of one group, oldest first.
func (r *SettingsRepo) ChangeLogGroup(ctx context.Context, groupID string) ([]ChangeLogRow, error) {
	rows, err := r.ChangeLogSince(ctx, time.Unix(0, 0), 10000)
	if err != nil {
		return nil, err
	}
	var out []ChangeLogRow
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].GroupID == groupID {
			out = append(out, rows[i])
		}
	}
	return out, nil
}
