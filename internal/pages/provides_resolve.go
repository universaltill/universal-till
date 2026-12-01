package pages

import (
	"context"
	"database/sql"
	"slices"
	"sync/atomic"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ADR-0129 §2/§5.4 (ut-docs#3180 part 6a): core pages find "the plugin that
// provides X" through the manifest's `provides`/`markets` (with the legacy
// shim for the pre-field first-party plugins), never by plugin-id literal.

// aiProviderDB is the DB behind isAIProvider. settingNoticeKey has no ctx
// and no deps, so pages.Init hands the DB over once (the shape of
// data.SetCoreViewShopContext / httpx.InitRailVisibility). nil = no source.
var aiProviderDB atomic.Pointer[sql.DB]

func setAIProviderDB(db *sql.DB) { aiProviderDB.Store(db) }

// activeAIProvider is the one ACTIVE plugin providing `ai` (background
// removal reads its image_* settings). Several: the lowest id wins, with a
// warning (ADR-0129 §2). A lookup error or none gives ok=false.
func activeAIProvider(ctx context.Context, repo *data.PluginRepo) (id string, ok bool) {
	ids, err := repo.PluginsProviding(ctx, plugins.CapabilityAI, true)
	if err != nil || len(ids) == 0 {
		return "", false
	}
	if len(ids) > 1 {
		logging.L().Warnf("[plugins] several active ai providers %v: using %s (ADR-0129 §2)", ids, ids[0])
	}
	return ids[0], true
}

// isAIProvider reports whether pluginID provides `ai`, installed active or
// not: the hosted-provider data-protection notice must not vanish because
// the plugin was switched off while its key field is still editable. No DB
// source installed, or a lookup error, gives false.
func isAIProvider(pluginID string) bool {
	db := aiProviderDB.Load()
	if db == nil || pluginID == "" {
		return false
	}
	ids, err := data.NewPluginRepo(db).PluginsProviding(context.Background(), plugins.CapabilityAI, false)
	return err == nil && slices.Contains(ids, pluginID)
}

// fiscalRegisterTileVisible reports whether the /menu "Fiscal register"
// tile shows: exactly one active plugin provides `fiscal.register` for the
// shop's country (compared exactly as stored; "" never matches). Several
// resolve none (ADR-0129 §2); a lookup error fails closed, so a broken
// lookup never advertises a page whose data source isn't there.
//
// ut-docs#1084: ADR-0050 Decision 1 places the §146a Abs. 4 AO data this
// page captures in the country plugin, so a shop with the country set and
// zero plugins must not see the tile (ut-docs#1026). Not applied to the
// page's own route: direct navigation to /fiscal-register has never been
// gated either (see registerFiscalRegisterDE), and the page is a manual
// screenshot topic whose docs-shots till never has a plugin installed
// (playwright.docs.config.ts), so gating the route would make it
// unscreenshotable. Tracked as the remaining half of ut-docs#1026.
func fiscalRegisterTileVisible(ctx context.Context, d *common.Deps, country string) bool {
	if country == "" {
		return false
	}
	ids, err := data.NewPluginRepo(d.Db).ProvidersForMarket(ctx, plugins.CapabilityFiscalRegister, true, country)
	if err != nil {
		return false
	}
	if len(ids) > 1 {
		logging.L().Warnf("[plugins] several fiscal.register providers %v: resolving none (ADR-0129 §2)", ids)
		return false
	}
	return len(ids) == 1
}
