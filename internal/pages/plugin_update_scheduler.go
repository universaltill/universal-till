package pages

import (
	"context"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

// pluginUpdateCanonicalTypeLanguage is the one canonical type (per
// ADR-0002's plugin taxonomy) this scheduler auto-applies without asking. A
// language pack is content, not code, and a stale one silently degrades
// the product for exactly the non-English merchants we are trying to
// win (ut-docs#1953) — every other type only ever surfaces as a pending
// count; the merchant still applies those manually from /plugins. Shared
// with common.Deps.RefreshPendingUpdates (ut-docs#2787) via
// plugins.CanonicalTypeLanguage so the two packages can't drift apart.
const pluginUpdateCanonicalTypeLanguage = plugins.CanonicalTypeLanguage

// pluginUpdateCheckInitialDelay/pluginUpdateCheckInterval are vars, not
// consts, so a test can shrink both to observe StartPluginUpdateScheduler's
// actual timing (ut-docs#2299) — the production values (30s, 15m) are
// unchanged. Restore both (e.g. via t.Cleanup) after overriding.
var (
	pluginUpdateCheckInitialDelay = 30 * time.Second
	pluginUpdateCheckInterval     = 15 * time.Minute
)

// pluginApplyUpdateFn is applyPluginUpdate, indirected through a var so a
// test can fake the install outcome (success/failure) without a real
// signed marketplace artifact — same seam shape as update_api.go's
// autoUpdateApply. Restore the original value (e.g. via t.Cleanup) after
// overriding it.
var pluginApplyUpdateFn = applyPluginUpdate

// pluginUpdateTickFn is pluginUpdateCheckTick, indirected through a var so a
// test can observe WHEN StartPluginUpdateScheduler invokes it (e.g. a
// counting/signalling stub) without needing a real *common.Deps with a live
// DB and catalog repo — same seam shape as pluginApplyUpdateFn above.
// Restore the original value (e.g. via t.Cleanup) after overriding it.
var pluginUpdateTickFn = pluginUpdateCheckTick

// pluginUpdateNudge wakes StartPluginUpdateScheduler for one pass now
// (ut-docs#9045: the wizard just saved the shop's language) instead of waiting
// out its initial delay or interval. Package-level and buffered 1, as
// basePluginRetryNudge.
var pluginUpdateNudge = make(chan struct{}, 1)

// nudgePluginUpdate never blocks: a pass already pending covers it.
func nudgePluginUpdate() {
	select {
	case pluginUpdateNudge <- struct{}{}:
	default:
	}
}

// StartPluginUpdateScheduler runs the background installed-plugin update
// check (ut-docs#1953). Before this, plugins.UpdateChecker.CheckForUpdates
// had exactly one caller — the manual "Check for updates" button on
// /plugins — so a merchant who never opened that page never learned an
// update existed, and a language pack shipped weeks ago never reached
// their till. Shape mirrors StartBasePluginRetry exactly: a goroutine, a
// short initial delay, then a ticker, silent-and-retry, wg.Done() on
// ctx.Done(). Offline-first: a tick fills a COLD catalog cache once through
// CatalogRepository.GetOrFetch (ut-docs#7793), in this goroutine, never on the
// sale path and bounded by the catalog fetch timeout; a stale cache is served
// as it is and refreshed in the background, and with no cache and no network
// the check fails, is logged and the next tick tries again. Any failure here
// is logged, never surfaced to the merchant mid-sale.
func StartPluginUpdateScheduler(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.pluginUpdateScheduler")
		defer wg.Done()
		select {
		case <-time.After(pluginUpdateCheckInitialDelay):
		case <-pluginUpdateNudge:
		case <-ctx.Done():
			return
		}
		pluginUpdateTickFn(ctx, d)
		t := time.NewTicker(pluginUpdateCheckInterval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				pluginUpdateTickFn(ctx, d)
			case <-pluginUpdateNudge:
				pluginUpdateTickFn(ctx, d)
			case <-ctx.Done():
				return
			}
		}
	}()
}

// pluginUpdateCheckTick runs one scheduler pass: auto-applies every
// language-pack update found via the shared applyPluginUpdate path (same
// one the manual Update button uses), and leaves everything else — plus any
// language-pack update that failed to apply — as a pending count for the
// merchant to review manually from /plugins. Keeping the auto-apply set to
// "content, not code" is a deliberate, narrow product decision (ut-docs#1953),
// not an oversight: no other plugin type ever auto-applies without a human
// having a say.
func pluginUpdateCheckTick(ctx context.Context, d *common.Deps) {
	log := logging.L()
	// A recover() at the top keeps the offline-first "a background check
	// never disturbs the sale" promise honest, for the same reason
	// syncPullPlugins has one: this tick drives the very same
	// install-and-reload path, and an unrecovered panic in a goroutine
	// takes down the WHOLE till process — mid-sale, on a merchant's
	// counter — not just this loop. Log it and let the next tick retry
	// (ut-docs#1953 review).
	defer func() {
		if r := recover(); r != nil {
			log.Errorf("[PluginUpdateScheduler] recovered from panic (will retry next tick): %v", r)
		}
	}()
	if d.CatalogRepo == nil {
		return
	}

	// A replica till never applies a plugin update locally (ut-docs#460) —
	// applyPluginUpdate would just fail the replica guard for every one of
	// them. Still worth counting what's pending so a status chip can point
	// the operator at the primary, so only the auto-apply step below is
	// skipped for a replica, not the whole tick.
	mainTillURL := d.SyncPrimaryURL(ctx)
	isReplica := mainTillURL != ""

	if !isReplica && d.Settings != nil {
		installBuiltinLocaleBundle(ctx, d, time.Now()) // ut-docs#5479
	}

	locale, deviceArch := marketplace.TillCatalogKey(d.Cfg.DefaultLocale)
	checker := plugins.NewUpdateChecker(d.Db, d.CatalogRepo, locale, deviceArch).FetchingWhenCold()
	found, err := checker.CheckForUpdates(ctx)
	if err != nil {
		log.Warnf("[PluginUpdateScheduler] check failed: %v", err)
		return
	}

	pending := 0
	languagePending := false
	for _, u := range found {
		isLanguage := u.CanonicalType == pluginUpdateCanonicalTypeLanguage
		if isReplica || !isLanguage {
			pending++
			if isLanguage {
				// A joined till never applies a language-pack update itself
				// (ut-docs#460) — it waits for the main till, so this is
				// pending indefinitely rather than for one tick, and the
				// merchant deserves to know it's specifically the language
				// pack that's behind (ut-docs#2299), not just "N updates".
				languagePending = true
			}
			continue
		}
		if _, _, err := pluginApplyUpdateFn(ctx, d, u.PluginID); err != nil {
			log.Warnf("[PluginUpdateScheduler] auto-update of %s failed: %v", u.PluginID, err)
			pending++ // surface it rather than silently dropping a failed language-pack update
			languagePending = true
			continue
		}
		log.Infof("[PluginUpdateScheduler] auto-applied %s %s -> %s", u.PluginID, u.InstalledVersion, u.AvailableVersion)
	}
	// ut-docs#2783: a joined till publishes the main till's address with
	// the count, so the status-bar chip says updates come from the main till
	// (and links there) instead of offering updates it can't install.
	plugins.PublishPendingUpdates(plugins.PendingUpdateStatus{Count: pending, LanguagePending: languagePending, MainTillURL: mainTillURL})
}
