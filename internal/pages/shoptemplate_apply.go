package pages

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
	"github.com/universaltill/universal-till/internal/shopoverrides"
	"github.com/universaltill/universal-till/internal/shoptemplate"
)

// shopTemplateFor resolves the template for a shop type (nil = none). It is
// a seam: the integration wires it to the loaded, catalog-validated set
// (TemplateState, S5); until then, and in any build where the set failed to
// load, no template means nothing is seeded.
var shopTemplateFor = func(d *common.Deps, shopType string) *shoptemplate.Resolved {
	if d == nil || d.ShopTemplates == nil {
		return nil
	}
	return d.ShopTemplates.ForType(shopType)
}

// templateSettingsStore adapts the settings repository to
// shoptemplate.SettingsStore.
type templateSettingsStore struct{ d *common.Deps }

func (a templateSettingsStore) Get(ctx context.Context, k string) (string, bool, error) {
	return a.d.Settings.Get(ctx, k)
}

func (a templateSettingsStore) Set(ctx context.Context, k, v string) error {
	// settings-write:allow apply-once template seed; applyShopTemplate only runs on a main/single till (never one that follows a main till)
	return a.d.Settings.Set(ctx, k, v)
}

func (a templateSettingsStore) SetPerTill(ctx context.Context, k, v string) error {
	// settings-write:allow per-till seed (theme and its marker, data.PerTillSettingPrefixes); this till's own key
	return a.d.Settings.Set(ctx, k, v)
}

// applyShopTemplate seeds the shop type's apply-once defaults (ADR-0190,
// S6). Main or single till writes the ledger and shop-wide values; a till
// that follows a main till gets those through the admin bundle and seeds only
// its own per-till theme; local and
// offline; failure is logged and never blocks setup or a sale.
func applyShopTemplate(ctx context.Context, d *common.Deps, shopType string) {
	if d == nil || d.Settings == nil {
		return
	}
	r := shopTemplateFor(d, shopType)
	if r == nil {
		return
	}
	if tillFollowsMain(ctx, d) {
		// A satellite never writes shop-wide keys or the ledger (the main till
		// owns them); it seeds only its own per-till theme (design section 3
		// point 4).
		if err := shoptemplate.ApplyPerTill(ctx, templateSettingsStore{d}, r); err != nil {
			logging.L().Warnf("setup: seed per-till theme for shop_type %q: %v", shopType, err)
		}
		return
	}
	if err := shoptemplate.Apply(ctx, templateSettingsStore{d}, r); err != nil {
		logging.L().Warnf("setup: apply shop template %q for shop_type %q: %v", r.ID(), shopType, err)
		return
	}
	// Republish the live order-type mode when the template seeded it.
	if v, _, err := d.Settings.Get(ctx, data.OrderTypePromptModeKey); err == nil && v != "" {
		httpx.InitOrderTypePromptMode(v)
	}
	republishSeededState(ctx, d)
}

// republishSeededState copies the state-backed keys a template may seed
// (stock tracking, browsing mode) from the store into the live state, so live
// state equals the seeded rows. Without it the next unrelated SaveState would
// write the stale in-memory defaults over them (ut-docs#7908).
func republishSeededState(ctx context.Context, d *common.Deps) {
	if v, ok, err := d.Settings.Get(ctx, common.KeyAllowNegativeInventory); err == nil && ok {
		if b, perr := strconv.ParseBool(v); perr == nil {
			d.UpdateState(func(s *common.RuntimeState) { s.AllowNegativeInventory = b })
		}
	}
	if v, ok, err := d.Settings.Get(ctx, common.KeyBrowsingMode); err == nil && ok && strings.TrimSpace(v) != "" {
		d.UpdateState(func(s *common.RuntimeState) { s.BrowsingMode = common.ClampBrowsingMode(v) })
	}
}

// seedJoinedTillTemplate seeds the per-till template keys (the theme) of a
// till that joined a main till after setup (ADR-0190, ADR-0171 §4). The join
// replaces this till's database with the main till's snapshot at restart, so
// the first-run wizard's applyShopTemplate never ran here; the shop type
// arrives with the snapshot or a later admin pull. Main/single tills do
// nothing (the wizard or the type-change flow owns their seeding), and
// applyShopTemplate sends a satellite only to ApplyPerTill, which is
// once-per-till (marker) and never writes a shop-wide key or the ledger.
func seedJoinedTillTemplate(ctx context.Context, d *common.Deps) {
	if d == nil || d.Settings == nil || !tillFollowsMain(ctx, d) {
		return
	}
	shopType, _, err := d.Settings.Get(ctx, common.KeyShopType)
	if err != nil || shopType == "" {
		return
	}
	r := shopTemplateFor(d, shopType)
	if r == nil {
		return
	}
	// ApplyPerTill directly, not applyShopTemplate: a promotion clearing the
	// primary URL between the check above and a second tillFollowsMain check
	// would otherwise run the full main-till Apply (ledger + shop-wide keys).
	before, _, _ := d.Settings.Get(ctx, common.KeyTheme)
	if err := shoptemplate.ApplyPerTill(ctx, templateSettingsStore{d}, r); err != nil {
		logging.L().Warnf("join: seed per-till theme for shop_type %q: %v", shopType, err)
		return
	}
	// A seeded theme is effective now, not at the next restart: republish it to
	// the live state and the cached error-page theme (as the settings save does).
	if after, _, err := d.Settings.Get(ctx, common.KeyTheme); err == nil && after != "" && after != before {
		d.UpdateState(func(s *common.RuntimeState) { s.Theme = after })
		httpx.InitTheme(after)
	}
}

// migrateShopOverrides runs the one-time, idempotent move of the shop's old
// Menu hide/restore keys and ledger deviations into shop.overrides (ADR-0254
// decision 9). Main or single till only: an additional till receives the
// document with the admin bundle. A failure is logged and retried next boot.
func migrateShopOverrides(ctx context.Context, st *settings.Store) {
	if st == nil {
		return
	}
	if replica, err := st.IsReplica(ctx); err != nil || replica {
		return
	}
	n, err := shopoverrides.Migrate(data.WithChange(ctx, data.ChangeContext{Source: data.ChangeSourceMigration, ActorRole: "system"}), st, time.Now())
	if err != nil {
		logging.L().Errorf("shop overrides migration: %v", err)
		return
	}
	if n > 0 {
		logging.L().Infof("shop overrides migration: %d override(s) created from the old settings", n)
	}
}

// setupSettingHistory installs the user resolver for the history recorder and
// runs the retention job at boot and then daily (ADR-0254 decision 14, narrowed to 7 days by the owner on 2026-12-12). The
// job is bounded by construction (the last 7 days, ChangeLogRetention, plus a row ceiling); a failure is logged.
func setupSettingHistory(ctx context.Context, st *settings.Store) {
	installSettingHistoryActor()
	if st == nil {
		return
	}
	// The cache of the shop-type defaults starts from the code seed, so a fresh
	// till with no cloud has every default (never over a row already there).
	if err := st.SeedShopTypeDefaults(ctx); err != nil {
		logging.L().Warnf("shop type defaults: seed: %v", err)
	}
	prune := func() {
		if n, err := st.PruneChangeLog(ctx, time.Now()); err != nil {
			logging.L().Warnf("setting history: prune: %v", err)
		} else if n > 0 {
			logging.L().Infof("setting history: pruned %d old row(s)", n)
		}
	}
	prune()
	go func() {
		defer logging.RecoverAndLog("pages.setting_history_prune")
		t := time.NewTicker(24 * time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				prune()
			}
		}
	}()
}

// installSettingHistoryActor tells the recorder who the signed-in user of a
// request context is (the role label and the opaque id, never a name or PIN).
func installSettingHistoryActor() {
	data.SetChangeActorResolver(func(c context.Context) (string, string, bool) {
		u, ok := auth.FromContext(c)
		if !ok || u.ID == "" {
			return "", "", false
		}
		return u.Role, u.ID, true
	})
}
