package pages

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
	"github.com/universaltill/universal-till/internal/updates"
)

// ut-docs#1180: ADR-0025 decision 4 — a fiscal ("tax") plugin such as
// ut-plugin-tax-de (§12 UStG dine-in/takeaway VAT-rate-switching plus TSE
// signing and DSFinV-K export) must never be silently auto-installed. The
// one exception is ADR-0172's (tax_autoinstall.go): a free, first-party,
// non-fiscal tax plugin that names the shop's country in its `markets`
// installs itself at the end of setup and needs no tile. Everything else
// is PROMPTED here: a tile appears only when the marketplace actually has a
// tax-type listing that names the selected country in its `markets` and is
// not auto-installable, and it installs only on an explicit click. This mirrors setup_language_catalog.go's
// prompt-then-click-then-foreground-install-with-background-retry-fallback
// shape as closely as possible, reusing its helpers (resolveAndInstallBasePlugin,
// localeInList, loadPendingBasePlugins/savePendingBasePlugins) rather than a
// second install or retry mechanism.

// setupWizardTaxInstallTimeout bounds POST /api/setup/tax-plugin's one
// synchronous resolve+install attempt. Same value and reasoning as
// setupWizardLanguageInstallTimeout (setup_language_catalog.go): this is a
// FOREGROUND action the operator explicitly chose and is watching a spinner
// for, so it gets long enough to actually download a fiscal plugin on shop
// WiFi before falling back to the same background retry.
const setupWizardTaxInstallTimeout = 20 * time.Second

const (
	// setupTaxCatalogTTL/FetchTimeout/RetryInterval/MaxPages mirror
	// setupLanguageCatalogTTL/FetchTimeout/RetryInterval/MaxPages
	// (setup_language_catalog.go) exactly, same values and reasoning — a
	// separate cache rather than sharing the language one because the two
	// browse different Capability filters ("tax" vs "language") and must
	// never leak entries into each other.
	setupTaxCatalogTTL           = 5 * time.Minute
	setupTaxCatalogFetchTimeout  = 3 * time.Second
	setupTaxCatalogRetryInterval = 30 * time.Second
	setupTaxCatalogMaxPages      = 25

	// setupTaxCatalogStaleMax caps how old the cached catalog may be when a
	// refresh fails and the cache is served instead: past it the result reads
	// as unreachable (ok=false) so the wizard shows the Offline tile rather
	// than a cached miss's "not in the catalog yet" note while the till is
	// actually offline (ut-docs#3974). Deliberately NOT shared with the
	// language catalog, which keeps serving its cache indefinitely.
	setupTaxCatalogStaleMax = 15 * time.Minute
)

// setupTaxCatalogCache is the package-level, mutex-guarded TTL cache behind
// the wizard's tax-plugin tile — same shape and posture as
// setupLangCatalogCache.
var setupTaxCatalogCache struct {
	mu          sync.Mutex
	lastAttempt time.Time
	lastSuccess time.Time
	fetched     bool
	entries     []marketplace.PluginSummary
}

// resetSetupTaxCatalog clears the cache — tests only (the cache is
// package-global, so without this one test's catalog leaks into every other
// render within the TTL).
func resetSetupTaxCatalog() {
	c := &setupTaxCatalogCache
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastAttempt = time.Time{}
	c.lastSuccess = time.Time{}
	c.fetched = false
	c.entries = nil
}

// setupTaxCatalogEntries returns the cached tax-capability catalog, fetching
// (bounded) when the cache is cold or expired. ok=false means the catalog is
// unreachable AND nothing usable was cached: nothing ever cached, or a cache
// whose last success is setupTaxCatalogStaleMax old or older. Mirrors
// setupLanguageCatalogEntries (same TTL/pagination/offline-first posture; see
// that function's doc comment for the reasoning) with ONE deliberate
// divergence, the stale cap: the language catalog serves its last success
// forever, but here an hours-old "no DE tax listing" miss served while offline
// made the wizard say "the tax plugin isn't in the plugin catalog yet" on an
// offline till. Past the cap a failed refresh reads as unreachable instead, so
// the wizard shows the Offline tile (ut-docs#3974). The cache is not cleared;
// a later successful fetch replaces it.
func setupTaxCatalogEntries(ctx context.Context, d *common.Deps) (entries []marketplace.PluginSummary, ok bool) {
	c := &setupTaxCatalogCache
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	if c.fetched && now.Sub(c.lastSuccess) < setupTaxCatalogTTL {
		return c.entries, true
	}
	// serveCached is the one place the stale cap lives: every path that serves
	// the cache without a fresh success goes through it.
	serveCached := func() ([]marketplace.PluginSummary, bool) {
		if !c.fetched || now.Sub(c.lastSuccess) >= setupTaxCatalogStaleMax {
			return nil, false
		}
		return c.entries, true
	}
	if now.Sub(c.lastAttempt) < setupTaxCatalogRetryInterval {
		return serveCached()
	}
	c.lastAttempt = now

	if d.Cfg == nil || strings.TrimSpace(d.Cfg.Marketplace.EndpointURL) == "" {
		return serveCached()
	}

	fctx, cancel := context.WithTimeout(ctx, setupTaxCatalogFetchTimeout)
	defer cancel()
	// enroll.Effective, NOT enroll.EnsureRegistered — same ADR-0015 (lazy
	// store registration) reasoning as setupLanguageCatalogEntries: browsing
	// the catalog must never mint the shop's cloud store identity.
	effCfg := enroll.Effective(d.Cfg)
	client := marketplace.NewClient(&effCfg.Marketplace)
	var all []marketplace.PluginSummary
	pageToken := ""
	for page := 0; page < setupTaxCatalogMaxPages; page++ {
		resp, err := client.ListPlugins(fctx, &marketplace.ListPluginsRequest{Capability: []string{"tax"}, PageToken: pageToken})
		if err != nil {
			entries, ok := serveCached()
			served := "nothing"
			switch {
			case ok:
				served = "stale cache"
			case c.fetched:
				served = "nothing: cache past the stale cap"
			}
			logging.L().Warnf("setup wizard: tax catalog fetch failed (serving %s): %v", served, err)
			return entries, ok
		}
		all = append(all, resp.Plugins...)
		if resp.NextPageToken == "" {
			break
		}
		pageToken = resp.NextPageToken
	}
	c.entries = all
	c.fetched = true
	c.lastSuccess = now
	return c.entries, true
}

// installableTaxPlugin is the wizard's (at most one) tax-plugin tile: the
// country it's for, and the backing listing id (display/debug only — the
// install POST only needs country, re-resolving the listing server-side so
// the request body can't pick an arbitrary one).
type installableTaxPlugin struct {
	Country   string
	ListingID string
	// Offline (ut-docs#1512): the catalog could not be reached and nothing
	// is cached, or the cache is older than setupTaxCatalogStaleMax
	// (ut-docs#3974), so there is no listing to name yet. The tile still shows —
	// owner decision 2026-09-28, "always show the prompt" — with a "couldn't
	// check yet, we'll install it when you're online" note, and its button
	// queues the install for the #591 background retry with the operator's
	// consent. Without it a fully offline German first boot showed no
	// prompt at all, and #1506's queue-on-Skip/Next had no tile to hang off.
	Offline bool
	// Pending: the operator already consented (Offline tile) and the spec is
	// on the background retry list, so the tile says it is queued instead of
	// offering the button again (ut-docs#3243).
	Pending bool
}

// taxTileFor decides, from the tax-capability catalog, what the wizard's
// prompted tile offers for country (ADR-0172 §2, ADR-0129 §4): the
// highest-semver tax listing that NAMES the country in its `markets` (a
// listing with no markets is for every market and never prompts), or nil
// when there is none or when exactly one listing is eligible for an
// automatic install, which needs no tile (the plugin installs itself at the
// end of setup). Two eligible listings, or none, keep the prompt.
func taxTileFor(entries []marketplace.PluginSummary, country string) *marketplace.PluginSummary {
	var best *marketplace.PluginSummary
	eligible := 0
	for i := range entries {
		e := &entries[i]
		if e.CanonicalType != "tax" || !slices.ContainsFunc(e.Markets, func(m string) bool { return strings.EqualFold(m, country) }) {
			continue
		}
		if taxListingEligible(e, country) == "" {
			eligible++
		}
		if best == nil || updates.Newer(e.Version, best.Version) {
			best = e
		}
	}
	if eligible == 1 {
		return nil
	}
	return best
}

// setupInstallableTaxPlugin resolves the wizard's tile for country from the
// cached tax-capability catalog and the till's own install-status store,
// returning the single best (highest-semver) prompted match that isn't
// already installed, or nil when there's genuinely nothing to prompt:
//   - an active local plugin with a tax entry is meant for this country
//     (ADR-0129 markets, none = every market): nil, false, online or
//     offline, checked before the catalog (ut-docs#3211).
//   - the catalog is unreachable with nothing cached, or a cache older than
//     setupTaxCatalogStaleMax: for the one country whose step already hosts
//     the fiscal business-identity form (tseProvisionCountry) an Offline
//     tile, true (ut-docs#1512 — the operator is still prompted; the install
//     is queued for when the till is online). For any other country there
//     is nothing known to prompt: nil, true.
//   - no listing names this country in its markets, or exactly one is
//     eligible for the automatic install (taxTileFor): nil, false.
//   - the best match is already installed and active: nil, false — this is
//     what makes the tile disappear the moment install actually lands.
func setupInstallableTaxPlugin(ctx context.Context, d *common.Deps, country string) (plugin *installableTaxPlugin, catalogUnavailable bool) {
	country = strings.ToUpper(strings.TrimSpace(country))
	if country == "" {
		return nil, false
	}

	// ut-docs#3211: ask the till itself first whether an active tax plugin
	// for this country is already here — sideloaded from a file, a restored
	// DB, or a wizard re-run after a reset. Offline there is no listing id for
	// the install-status check below, and online that check only knows
	// marketplace installs, so without this the tile showed and its consent
	// or Skip queued a spurious second fiscal install. A read error fails
	// open to still prompting, same posture as the install-status check.
	if installed, err := data.NewPluginRepo(d.Db).HasActiveEntryTypeForMarket(ctx, "tax", country); err == nil && installed {
		return nil, false
	} else if err != nil {
		logging.L().Warnf("setup wizard: local tax plugin check failed (still prompting): %v", err)
	}

	entries, fetched := setupTaxCatalogEntries(ctx, d)
	if !fetched {
		if country == tseProvisionCountry {
			return &installableTaxPlugin{Country: country, Offline: true}, true
		}
		return nil, true
	}

	best := taxTileFor(entries, country)
	if best == nil {
		return nil, false
	}

	listingID := best.ListingID
	if listingID == "" {
		listingID = best.ID
	}
	// Already installed+active: nothing to prompt. Same posture as
	// resolveAndInstallBasePlugin's own idempotency check — a store read
	// error is treated as "not installed" (fail open to still prompting,
	// never fail closed hiding a real install action).
	if status, hadStatus, statusErr := plugins.NewInstallStatusStore(d.Db).Get(ctx, listingID); statusErr == nil && hadStatus && status.State == plugins.InstallStateActive && status.PluginID != "" {
		return nil, false
	}

	return &installableTaxPlugin{Country: country, ListingID: listingID}, false
}

// setupInstallableTaxPlugins is every prompted tile the wizard may need: one
// per country the catalog names a not-auto-installable tax listing for, plus
// the country whose step hosts the fiscal identity form (so its offline
// tile can show). The wizard renders them all and reveals the one for the
// country the operator picks, so a hand-picked country never depends on OS
// detection (ut-docs#1460). Sorted by country.
func setupInstallableTaxPlugins(ctx context.Context, d *common.Deps) []*installableTaxPlugin {
	candidates := map[string]bool{tseProvisionCountry: true}
	if entries, ok := setupTaxCatalogEntries(ctx, d); ok {
		for i := range entries {
			if entries[i].CanonicalType != "tax" {
				continue
			}
			for _, m := range entries[i].Markets {
				if m = strings.ToUpper(strings.TrimSpace(m)); m != "" {
					candidates[m] = true
				}
			}
		}
	}
	countries := make([]string, 0, len(candidates))
	for c := range candidates {
		countries = append(countries, c)
	}
	slices.Sort(countries)
	var tiles []*installableTaxPlugin
	for _, c := range countries {
		if t, _ := setupInstallableTaxPlugin(ctx, d, c); t != nil {
			tiles = append(tiles, t)
		}
	}
	return tiles
}

// setupTaxPluginQueued reports whether the operator's consent to this
// country's fiscal plugin is still waiting on the #591 pending list with no
// active local tax plugin for that country (ut-docs#3244). Step 3 renders its
// tile only from a catalog match, so with a reachable catalog that publishes
// no listing (#3210 keeps the spec pending then) the step would otherwise say
// nothing about the plugin. Read errors log and return false: this only adds a note,
// and the Settings chip stays the durable signal.
func setupTaxPluginQueued(ctx context.Context, d *common.Deps, country string) bool {
	country = strings.ToUpper(strings.TrimSpace(country))
	if country == "" {
		return false
	}
	installed, err := data.NewPluginRepo(d.Db).HasActiveEntryTypeForMarket(ctx, "tax", country)
	if err != nil {
		logging.L().Warnf("setup wizard: queued tax note suppressed (local tax plugin check failed): %v", err)
		return false
	}
	if installed {
		return false
	}
	pending, err := loadPendingBasePlugins(ctx, d)
	if err != nil {
		logging.L().Warnf("setup wizard: queued tax note suppressed (pending list unreadable): %v", err)
		return false
	}
	for _, spec := range pending {
		if spec.CanonicalType == "tax" && spec.Prompted && strings.EqualFold(spec.Market, country) {
			return true
		}
	}
	return false
}

// taxResumeCityParam carries step 2's town or city (ut-docs#7717) through
// step 3's tax-tile round-trip: the Install and Skip forms post it with the
// country, and renderWizard puts it back into the field. Without it every
// German setup lost the city and was sent back to step 2 at "Start selling".
// An unusable value is dropped, never echoed.
func taxResumeCityParam(r *http.Request) string {
	city, errKey := setupCity(r.PostFormValue("city"), true)
	if errKey != "" || city == "" {
		return ""
	}
	return "&city=" + url.QueryEscape(city)
}

// setupTaxPluginInstallHandler is POST /api/setup/tax-plugin (ut-docs#1180):
// the wizard's explicit "install the fiscal plugin" action. Auth-exempt on
// the same first-boot-only window as POST /api/setup/language —
// NeedsFirstBoot is the gate. Mirrors setupLanguageInstallHandler closely:
// same server-side re-derivation of locale from the posted country (never
// trust a client-posted locale/listing), same foreground-install-then-
// pending-fallback shape, reusing resolveAndInstallBasePlugin/
// loadPendingBasePlugins/savePendingBasePlugins rather than a second install
// or retry mechanism.
func setupTaxPluginInstallHandler(d *common.Deps, svc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		firstBoot, err := svc.NeedsFirstBoot(r.Context())
		if err != nil || !firstBoot {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		_ = r.ParseForm()
		country := strings.ToUpper(strings.TrimSpace(r.PostFormValue("country")))
		if !plausibleCountryCode(country) {
			// Genuinely forged — no country to resume the wizard on.
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		// Every redirect below carries the country back so renderWizard
		// resumes on step 3 with the operator's own pick intact, instead of
		// bouncing them to step 1 with the country re-detected from the OS.
		// This tile is not on step 1 like the language ones, so a bare
		// /setup would lose real work.
		resume := "/setup?tax_country=" + url.QueryEscape(country) + taxResumeCityParam(r)

		// Re-check via the SAME resolution the real UI's tile is rendered
		// from that this country genuinely has an installable match right
		// now — the request body never gets to pick an arbitrary listing,
		// and a forged/stale POST (a country with no current catalog match,
		// or one already installed since the tile rendered) is rejected
		// clean, same posture as the language handler's `known` check.
		match, _ := setupInstallableTaxPlugin(r.Context(), d, country)
		if match == nil {
			http.Redirect(w, r, resume, http.StatusSeeOther)
			return
		}

		spec := basePluginSpec{CanonicalType: "tax", Market: country, Prompted: true}
		// ut-docs#1512: the catalog is known unreachable (the re-resolve
		// above retried it, or served its cached miss if the last attempt
		// was under setupTaxCatalogRetryInterval ago), so the offline tile's
		// button is the operator's consent to install later — queue it for
		// the #591 background retry now rather than spend
		// setupWizardTaxInstallTimeout on a foreground attempt that is
		// unlikely to succeed. If the network came back in that window, the
		// retry installs it within one tick.
		//
		// ut-docs#4272: the same queue-for-later when the install would have
		// to register the shop with the cloud before it has a real name —
		// on a first boot store.name is still blank (075 clears 001's seed)
		// until POST /api/setup saves the owner's name, and registration
		// waits for that. Likewise while a my. pairing is held (ut-docs#5127):
		// registration is on hold until the pairing is saved.
		// installBasePluginsForSetup attempts every pending
		// spec right after the name is saved, so the plugin still installs
		// at the end of the wizard when the till is online.
		if match.Offline || enroll.RegistrationHeld() || enroll.AwaitingShopName(r.Context(), d.Cfg, d.Settings) {
			if err := addPendingBasePlugins(r.Context(), d, []basePluginSpec{spec}); err != nil {
				logging.L().Errorf("setup wizard: persist queued tax plugin install: %v", err)
			}
			http.Redirect(w, r, resume+"&tax_plugin_pending=1", http.StatusSeeOther)
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), setupWizardTaxInstallTimeout)
		err = resolveAndInstallBasePlugin(ctx, d, spec)
		cancel()
		if err == nil {
			http.Redirect(w, r, resume, http.StatusSeeOther)
			return
		}
		logging.L().Warnf("setup wizard: foreground install of tax/%s failed, joining background retry: %v", country, err)

		// Failure/timeout: join the EXISTING ut-docs#591 pending list — the
		// background retry (StartBasePluginRetry) and the Settings pending
		// chip both already act on it; no second retry mechanism. r.Context(),
		// not the (possibly expired) install ctx: the persist must still
		// work after a timeout.
		pending, loadErr := loadPendingBasePlugins(r.Context(), d)
		if loadErr != nil {
			logging.L().Errorf("setup wizard: load pending base plugins: %v", loadErr)
		}
		already := false
		for _, p := range pending {
			if p == spec {
				already = true
				break
			}
		}
		if !already {
			// ut-docs#3243: newly queued — no reason recorded yet.
			setBasePluginNotPublished(r.Context(), d, spec, false)
			if saveErr := savePendingBasePlugins(r.Context(), d, append(pending, spec)); saveErr != nil {
				logging.L().Errorf("setup wizard: persist pending tax plugin install: %v", saveErr)
			}
		}

		http.Redirect(w, r, resume+"&tax_plugin_pending=1", http.StatusSeeOther)
	}
}

// setupTaxPluginSkipHandler is POST /api/setup/tax-plugin-skip (ut-docs#1506):
// step 3's "Skip for now" action, when it's leaving a still-not-installed
// fiscal plugin behind. Before this handler existed, "Skip for now" only
// ever cleared the TSE business-identity fields and jumped to step 4 —
// the pending/retry list (StartBasePluginRetry, ut-docs#591) was populated
// SOLELY inside setupTaxPluginInstallHandler's failure branch above, so an
// operator who never pressed Install got no retry at all, despite the
// tile's own copy promising "we'll keep retrying in the background until
// you are [online]". A German shop could finish setup with no fiscal
// plugin, no queue entry and no warning (root-caused on a real pilot
// device — see the ticket).
//
// This makes the skip path feed the SAME pending list the install failure
// path does — one retry mechanism, two doors into it — via
// addPendingBasePlugins (setup_base_plugins.go), not a second
// load/dedupe/save sequence. Auth-exempt on the same first-boot-only
// window as its install sibling.
func setupTaxPluginSkipHandler(d *common.Deps, svc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		firstBoot, err := svc.NeedsFirstBoot(r.Context())
		if err != nil || !firstBoot {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		_ = r.ParseForm()
		country := strings.ToUpper(strings.TrimSpace(r.PostFormValue("country")))
		if !plausibleCountryCode(country) {
			// Genuinely forged — no country to resume the wizard on.
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		// tax_plugin_skip_ack=1 (distinct from tax_plugin_pending above) tells
		// renderWizard this round-trip was an explicit skip, not a failed
		// install attempt: it resumes on step 4 (where "Skip for now" was
		// always headed) instead of step 3, and shows the stronger
		// skip_warning copy instead of install_pending's softer "still
		// installing" note.
		resume := "/setup?tax_country=" + url.QueryEscape(country) + taxResumeCityParam(r) + "&tax_plugin_skip_ack=1"

		// Same re-check as the install handler: re-resolve against the real
		// catalog + install-status store rather than trusting the POST body,
		// so a forged/stale request (e.g. the plugin installed itself via the
		// background retry between page render and this click) queues
		// nothing extra.
		if match, _ := setupInstallableTaxPlugin(r.Context(), d, country); match != nil {
			spec := basePluginSpec{CanonicalType: "tax", Market: country, Prompted: true}
			if err := addPendingBasePlugins(r.Context(), d, []basePluginSpec{spec}); err != nil {
				logging.L().Errorf("setup wizard: persist skipped tax plugin as pending: %v", err)
			}
		}

		http.Redirect(w, r, resume, http.StatusSeeOther)
	}
}

// plausibleCountryCode: two upper-case ASCII letters, the only shape a
// market code (ISO 3166-1 alpha-2) or a posted tile country may take.
func plausibleCountryCode(c string) bool {
	return len(c) == 2 && c[0] >= 'A' && c[0] <= 'Z' && c[1] >= 'A' && c[1] <= 'Z'
}
