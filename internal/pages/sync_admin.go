package pages

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/clock"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/bundled"
	"github.com/universaltill/universal-till/internal/secrets"
)

// LAN sync D2b + D4 (ADR-0011): the primary serves its admin state
// (catalog, users, shop settings, translations) as one fingerprinted
// bundle; replicas poll it and apply wholesale — primary wins, deletes
// propagate. The sync chip surfaces state without ever blocking checkout
// (ADR-0003).

// adminBundleResponse is the wire shape of GET /api/sync/admin.
type adminBundleResponse struct {
	Version   string           `json:"version"`
	Unchanged bool             `json:"unchanged"`
	Bundle    data.AdminBundle `json:"bundle"`
	// Role is the REQUESTING till's own role on the main till's roster
	// (ut-docs#2781: additional | satellite), sent on every answer,
	// unchanged polls included — the joined till keeps it as
	// sync.till_role (rememberOwnTillRole). Empty from an older main till.
	// fleetlink.Hello.Role is not wired for this yet (ut-docs#2741).
	Role string `json:"role"`
}

// stockBundleResponse is the wire shape of GET /api/sync/stock (D3b).
type stockBundleResponse struct {
	Version   string           `json:"version"`
	Unchanged bool             `json:"unchanged"`
	Bundle    data.StockBundle `json:"bundle"`
}

// pluginsBundleResponse is the wire shape of GET /api/sync/plugins
// (ut-docs#460): the primary's active marketplace-plugin registry.
type pluginsBundleResponse struct {
	Version   string             `json:"version"`
	Unchanged bool               `json:"unchanged"`
	Bundle    data.PluginsBundle `json:"bundle"`
}

// cloudLinksBundleResponse is the wire shape of GET /api/sync/cloud-links
// (ut-docs#7183, ADR-0162 §4 amendment 2026-12-10): the main till's
// cloud_links mapping, read-only.
type cloudLinksBundleResponse struct {
	Version   string                `json:"version"`
	Unchanged bool                  `json:"unchanged"`
	Bundle    data.CloudLinksBundle `json:"bundle"`
}

// secretsKeyResponse is the wire shape of GET /api/sync/secrets-key
// (ADR-0082, ut-docs#1739): the primary's shop-scoped plugin-settings data
// key, base64. No `?have=` fingerprint — a replica fetches this exactly once
// (secrets.KeyStore persists it) rather than polling it every tick.
type secretsKeyResponse struct {
	Key string `json:"key"`
}

// SyncSettingsReader is the slice of settings access SecretsKeyFetcher
// needs — satisfied by *settings.Store and *data.SettingsRepo alike, so the
// startup wiring in internal/app can hand over whichever it already holds.
type SyncSettingsReader interface {
	Get(ctx context.Context, key string) (string, bool, error)
}

// SecretsKeyFetcher returns the replica-side fetch closure a
// secrets.KeyStore calls on first use when no local key file exists: one
// GET {sync.primary_url}/api/sync/secrets-key with the till's sync bearer —
// the same request pattern syncPullPlugins uses against /api/sync/plugins.
// sync.primary_url / sync.bearer are read at CALL time, not captured, so a
// re-enrolment (or a first enrolment after boot) is honoured without
// rebuilding the store.
//
// Not a replica right now (no primary URL / bearer configured) → returns
// (nil, nil): the store's "decline" convention, which makes it
// self-generate exactly as a standalone till would. Any transport or
// protocol failure is returned as an error; the store's negative cache
// keeps retries to one attempt per 30s floor, so a plugin hammering
// settings_get on a replica with an unreachable primary never turns into
// a request storm.
func SecretsKeyFetcher(settingsReader SyncSettingsReader, client *http.Client) func(ctx context.Context) ([]byte, error) {
	return func(ctx context.Context) ([]byte, error) {
		get := func(k string) string {
			v, _, _ := settingsReader.Get(ctx, k)
			return strings.TrimSpace(v)
		}
		primary, bearer := get("sync.primary_url"), get("sync.bearer")
		if primary == "" || bearer == "" {
			return nil, nil
		}
		url := strings.TrimSuffix(primary, "/") + "/api/sync/secrets-key"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("primary unreachable: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			// 404 = a not-yet-upgraded primary; same wait-quietly stance as
			// syncPullPlugins — the store's retry floor paces the next try.
			return nil, fmt.Errorf("primary answered %s", resp.Status)
		}
		var out struct {
			Data secretsKeyResponse `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			return nil, fmt.Errorf("bad response: %w", err)
		}
		key, err := base64.StdEncoding.DecodeString(out.Data.Key)
		if err != nil {
			return nil, fmt.Errorf("bad key encoding: %w", err)
		}
		if len(key) != secrets.KeySize {
			return nil, fmt.Errorf("primary returned a %d-byte key, want %d", len(key), secrets.KeySize)
		}
		return key, nil
	}
}

// registerSyncAdmin returns its SyncAdminRepo so the main-till link
// (sync_link.go) shares the one generation-keyed bundle cache.
func registerSyncAdmin(mux *http.ServeMux, d *common.Deps) *data.SyncAdminRepo {
	tills := data.NewTillsRepo(d.Db)
	adminRepo := data.NewSyncAdminRepo(d.Db)
	posRepo := data.NewPOSRepo(d.Db)

	// Primary side: admin-state bundle. `?have=` lets a replica poll
	// cheaply — matching fingerprint returns no body worth applying.
	mux.HandleFunc("GET /api/sync/admin", func(w http.ResponseWriter, r *http.Request) {
		till, ok := syncTill(w, r, tills)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "unauthorized"})
			return
		}
		d.NoteTillIdle(till.ID, r.Header.Get(tillIdleHeader) == "1")
		// ut-docs#1368: check the fingerprint FIRST — on an unchanged poll
		// (the common case) this alone answers the request from the
		// generation cache, with no table scan and no re-marshal/re-hash of
		// the bundle. Only a real change (or the very first poll) needs
		// DumpAdmin too, and that call then hits the same cache this one
		// just populated.
		fp, err := adminRepo.AdminFingerprint(r.Context())
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "sync.error.server", "sync_admin", err)
			return
		}
		resp := adminBundleResponse{Version: fp, Role: till.Role}
		if r.URL.Query().Get("have") == fp {
			resp.Unchanged = true
		} else {
			bundle, err := adminRepo.DumpAdmin(r.Context())
			if err != nil {
				common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "sync.error.server", "sync_admin", err)
				return
			}
			resp.Bundle = bundle
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": resp, "error": nil})
	})

	// Primary side: shop-wide stock levels (D3b). Every till's sale journal
	// lands here, so this aggregate is the authoritative on-hand; replicas
	// poll it and correct their local levels to match.
	stockRepo := data.NewSyncStockRepo(posRepo)
	mux.HandleFunc("GET /api/sync/stock", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := syncTill(w, r, tills); !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "unauthorized"})
			return
		}
		bundle, err := stockRepo.DumpStock(r.Context())
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "sync.error.server", "sync_admin", err)
			return
		}
		resp := stockBundleResponse{Version: bundle.Fingerprint()}
		if r.URL.Query().Get("have") == resp.Version {
			resp.Unchanged = true
		} else {
			resp.Bundle = bundle
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": resp, "error": nil})
	})

	// Primary side: the active marketplace-plugin registry (ut-docs#460,
	// ADR-0011 amendment 2026-08-08). Same auth and same `?have=`
	// fingerprint poll as the admin/stock bundles. Registry only — never
	// plugin bytes: a replica converges by re-fetching each listing from
	// the marketplace itself through the Ed25519-verified installer.
	pluginsRepo := data.NewSyncPluginsRepo(d.Db)
	mux.HandleFunc("GET /api/sync/plugins", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := syncTill(w, r, tills); !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "unauthorized"})
			return
		}
		bundle, err := dumpPluginSet(r.Context(), pluginsRepo)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "sync.error.server", "sync_admin", err)
			return
		}
		resp := pluginsBundleResponse{Version: bundle.Fingerprint()}
		if r.URL.Query().Get("have") == resp.Version {
			resp.Unchanged = true
		} else {
			resp.Bundle = bundle
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": resp, "error": nil})
	})

	// ut-docs#7183 (ADR-0162 §4 amendment 2026-12-10): the main till's
	// cloud_links, read-only, so a replica that is later promoted holds the
	// link of every row the main created after the join. Same auth and
	// `?have=` poll as /api/sync/plugins; served to every joined till (any
	// of them may be promoted). 409 from a till that is itself a replica.
	linksRepo := data.NewSyncCloudLinksRepo(d.Db)
	linksWire := &cloudLinksWire{} // ut-docs#8088: encode once per fingerprint
	mux.HandleFunc("GET /api/sync/cloud-links", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := syncTill(w, r, tills); !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "unauthorized"})
			return
		}
		if primary, _, _ := d.Settings.Get(r.Context(), "sync.primary_url"); strings.TrimSpace(primary) != "" {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "replica"})
			return
		}
		bundle, fp, err := linksRepo.Dump(r.Context())
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "sync.error.server", "sync_admin", err)
			return
		}
		if r.URL.Query().Get("have") == fp {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": cloudLinksBundleResponse{Version: fp, Unchanged: true}, "error": nil})
			return
		}
		raw, gz, err := linksWire.body(bundle, fp)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "sync.error.server", "sync_admin", err)
			return
		}
		writeCloudLinks(w, r, raw, gz)
	})

	// Primary side: the cloud notice rows a satellite shows (ut-docs#7579,
	// ADR-0193 amendment 2026-12-06). Content only, never marks or local rows.
	// 403 to an additional till (it pulls its own; an empty 200 would wipe
	// rows through Mirror), 409 from a till that is itself a replica.
	mux.HandleFunc("GET /api/sync/notices", func(w http.ResponseWriter, r *http.Request) {
		till, ok := syncTill(w, r, tills)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "unauthorized"})
			return
		}
		if primary, _, _ := d.Settings.Get(r.Context(), "sync.primary_url"); strings.TrimSpace(primary) != "" {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "not_main"})
			return
		}
		if till.Role != data.TillRoleSatellite {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "not_satellite"})
			return
		}
		resp, err := cloudsync.NoticeRelaySet(r.Context(), d.Db, clock.Now())
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "sync.error.server", "sync_admin", err)
			return
		}
		if r.URL.Query().Get("have") == resp.Version {
			resp.Unchanged, resp.Items = true, nil
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": resp, "error": nil})
	})

	// Primary side: the shop-scoped plugin-settings encryption key (ADR-0082,
	// ut-docs#1739). Same bearer auth as every other /api/sync route. The
	// primary generates the key on first use if none exists yet
	// (secrets.KeyStore.Load), so a replica enrolled before the primary ever
	// stored a secret still receives the key the primary will use. Global
	// plugin_settings rows travel to replicas sealed (sync_admin_repo.go's
	// admin bundle ships value_json raw); this is what lets the replica open
	// them. Raw key bytes, base64 — no fingerprint/`?have=`, this is
	// fetch-once-then-persist, not a bundle.
	mux.HandleFunc("GET /api/sync/secrets-key", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := syncTill(w, r, tills); !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "unauthorized"})
			return
		}
		ks := secrets.Default()
		if ks == nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "sync.error.server", "sync_admin", secrets.ErrNoStore)
			return
		}
		key, err := ks.Load(r.Context())
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "sync.error.server", "sync_admin", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": secretsKeyResponse{Key: base64.StdEncoding.EncodeToString(key)}, "error": nil})
	})

	// D4 status chip (nav, both sides). Renders empty unless this till is
	// a replica or a primary with enrolled tills.
	mux.HandleFunc("GET /ui/sync-chip", func(w http.ResponseWriter, r *http.Request) {
		get := func(k string) string {
			v, _, _ := d.Settings.Get(r.Context(), k)
			return strings.TrimSpace(v)
		}
		if primary := d.SyncPrimaryURL(r.Context()); primary != "" {
			queued, _ := countQueuedSales(r.Context(), posRepo)
			fresh := withinLast(get("sync.last_contact_at"), 90*time.Second)
			// A restored copy has no bearer or till id (ut-docs#5162).
			rejoin := replicaUnpaired(r.Context(), d)
			// A sale the main till refuses as too large holds the queue
			// (ut-docs#5428): same warn hook, no separate text.
			held := get(salesPushHeldKey) != ""
			class := "ok"
			if !fresh || rejoin || held {
				class = "warn"
			}
			label := get("sync.till_name")
			if label == "" {
				label = strings.TrimSuffix(get("sync.receipt_prefix"), "-")
			}
			httpx.RenderPartial("ui/partials/sync_chip.html", map[string]any{
				// ut-docs#3079: /tills and /sync-quarantine are
				// sync_management-gated; a viewer without it (a cashier)
				// gets the same chip as status, not a link into a refusal.
				"canManage": canPerform(d, r, "sync_management"),
				"isReplica": true,
				"class":     class,
				"label":     label,
				"queued":    queued,
				"offline":   !fresh,
				"rejoin":    rejoin,
			})(w, r)
			return
		}
		list, err := tills.ListTills(r.Context())
		// ut-docs#1133 (ADR-0065 follow-up): read the quarantine count
		// BEFORE the empty-roster early return below, and let a nonzero
		// count alone justify rendering the chip. A quarantined entry
		// outlives the till that caused it -- an operator revoking the
		// misbehaving replica (the obvious response) leaves ListTills
		// empty while the ledger gap the quarantine row records is still
		// real, and the old ordering (early-return before this read) made
		// the chip vanish in exactly that case, silently undoing the
		// "standing, always-rendered signal" this feature exists to add
		// (independent review, 2026-08-26). Best-effort like the rest of
		// this handler: a read error just leaves quarantined at 0 rather
		// than failing the whole chip render.
		quarantined, qErr := posRepo.CountJournalQuarantine(r.Context())
		if qErr != nil {
			logging.L().Errorf("count sync journal quarantine: %v", qErr)
			quarantined = 0
		}
		// ut-docs#1551: same "read before the early return, let a nonzero
		// count alone justify rendering" reasoning as quarantined above —
		// a shop's very FIRST pairing attempt happens before any till is
		// enrolled (list is empty), which is exactly the case a manager
		// most needs to see. Best-effort: a read error leaves this at 0
		// rather than failing the whole chip render, same as quarantined.
		pending, pErr := data.NewPairingRepo(d.Db).ListPendingReadOnly(r.Context())
		if pErr != nil {
			logging.L().Errorf("list pending pairings: %v", pErr)
		}
		if (err != nil || len(list) == 0) && quarantined == 0 && len(pending) == 0 {
			w.WriteHeader(http.StatusOK)
			return
		}
		// ut-docs#1729: count the stale tills rather than just breaking on
		// the first. The count is what the chip now SAYS ("· 1 offline"),
		// which is the whole reason it stopped being a badge dot: an
		// offline satellite is a status a manager reads, not a request
		// they approve, and the dot it used to light could never be
		// cleared by any action.
		class := "ok"
		stale := 0
		for _, t := range list {
			if !withinLast(t.LastSeenAt, 2*time.Minute) {
				stale++
			}
		}
		if stale > 0 {
			class = "warn"
		}
		if quarantined > 0 || len(pending) > 0 {
			class = "warn"
		}
		// ut-docs#405: this used to show only a bare replica COUNT — there
		// was nowhere else to read a name from before #396 added
		// tillNameOrDefault. Now it shows the same "this till's own name"
		// every other identity surface (Settings, /tills) already shows.
		label := tillNameOrDefault(r.Context(), d, httpx.ResolveLocale(w, r))
		httpx.RenderPartial("ui/partials/sync_chip.html", map[string]any{
			"canManage":   canPerform(d, r, "sync_management"), // ut-docs#3079, see the replica branch
			"isReplica":   false,
			"class":       class,
			"label":       label,
			"count":       len(list),
			"stale":       stale,
			"pending":     len(pending),
			"quarantined": quarantined,
		})(w, r)
	})
	return adminRepo
}

// withinLast reports whether an RFC3339 timestamp is fresher than d.
func withinLast(ts string, d time.Duration) bool {
	t, err := time.Parse(time.RFC3339, ts)
	return err == nil && time.Since(t) < d
}

// runSyncLoop drives a sync tick every 30s until ctx ends — the shared
// harness of the journal push and the admin pull. wg registers the goroutine
// with app.Run's shutdown drain (ut-docs#153), same join shape as
// cloudsync.Start: wg.Add before the goroutine starts, wg.Done on every exit
// path, so a caller waiting on wg can prove this loop actually stopped
// before database.Close() runs. kick, when non-nil, requests one extra tick
// immediately (ut-docs#404: a replica pushes its journal right after a local
// sale instead of waiting out the 30s tick); nil means schedule-only — a nil
// channel never receives, so that select arm simply never fires.
func runSyncLoop(ctx context.Context, wg *sync.WaitGroup, kick <-chan struct{}, tick func()) {
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.syncLoop")
		defer wg.Done()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				tick()
			case <-kick:
				tick()
			}
		}
	}()
}

// The admin pull's polling floor (ADR-0114 §3): every 30 s as before while
// unlinked; every 5 min while the main-till link is up, since every change
// then arrives as a `sync` nudge that kicks a pull at once.
const (
	syncPullEvery       = 30 * time.Second
	syncPullEveryLinked = 5 * time.Minute
)

// StartSyncPull runs the replica-side drift loop: fetch the primary's admin
// bundle and apply it when the fingerprint moved — every 30 s, or every
// 5 min while linked (ADR-0114 §3), and at once on a link nudge
// (d.SyncPullNow). refresh re-derives in-memory state (theme, tax engine,
// i18n) after an apply. wg registers the loop with app.Run's shutdown drain
// (ut-docs#153) — the caller must pass bgCtx (not ctx), same requirement as
// StartCloudSync. d.LinkClient, when used, must be set before this runs.
func StartSyncPull(ctx context.Context, d *common.Deps, refresh func(context.Context), wg *sync.WaitGroup) {
	client := lantls.NewPeerClient(60 * time.Second)
	startSyncPullLoop(ctx, d, wg, syncPullEvery, syncPullEveryLinked, func() { syncPullTick(ctx, d, client, refresh) })
}

// startSyncPullLoop is StartSyncPull with the intervals and tick injectable
// for tests.
func startSyncPullLoop(ctx context.Context, d *common.Deps, wg *sync.WaitGroup, unlinked, linked time.Duration, tick func()) {
	if d.SyncPullNow == nil {
		d.SyncPullNow = make(chan struct{}, 1)
	}
	var reeval <-chan struct{}
	if d.LinkClient != nil {
		reeval = d.LinkClient.LinkChanged()
	}
	runPullLoop(ctx, wg, d.SyncPullNow, reeval, syncPullInterval(d, unlinked, linked), tick)
}

// syncPullInterval picks the polling floor from the link's state.
func syncPullInterval(d *common.Deps, unlinked, linked time.Duration) func() time.Duration {
	return func() time.Duration {
		if d.LinkClient != nil && d.LinkClient.Linked() {
			return linked
		}
		return unlinked
	}
}

// runPullLoop is runSyncLoop with a variable interval: tick every
// interval(), at once on kick, and on reeval re-read interval() — a link
// that just dropped brings the short interval back measured from the last
// tick, not after the long one runs out. Same wg join shape as runSyncLoop.
func runPullLoop(ctx context.Context, wg *sync.WaitGroup, kick, reeval <-chan struct{}, interval func() time.Duration, tick func()) {
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.pullLoop")
		defer wg.Done()
		last := time.Now()
		timer := time.NewTimer(interval())
		defer timer.Stop()
		run := func() {
			tick()
			last = time.Now()
			timer.Reset(interval())
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				run()
			case <-kick:
				run()
			case <-reeval:
				if wait := interval() - time.Since(last); wait > 0 {
					timer.Reset(wait)
				} else {
					run()
				}
			}
		}
	}()
}

// syncPullTick is one tick of the replica-side drift loop, extracted from
// StartSyncPull so it can be driven directly in tests instead of only via
// the real 30s ticker.
func syncPullTick(ctx context.Context, d *common.Deps, client *http.Client, refresh func(context.Context)) {
	adminRepo := data.NewSyncAdminRepo(d.Db)
	posRepo := data.NewPOSRepo(d.Db)
	get := func(k string) string {
		v, _, _ := d.Settings.Get(ctx, k)
		return strings.TrimSpace(v)
	}
	// ut-docs#5896/#5903: a promote (ClearReplicaIdentity) can commit after
	// primary_url was read above. Every write below re-checks it in its own
	// transaction and, when refused, ends the tick here.
	promotedMidPull := func() {
		logging.L().Infof("sync pull: skipped, this till was promoted to main till during the pull")
	}
	primary, bearer := get("sync.primary_url"), get("sync.bearer")
	if primary == "" {
		// Standalone till: nothing to pull, but this loop runs on every
		// till, so it also drives the ambient look for a main till to join
		// (ut-docs#2721; rate-limited inside JoinWatch, nil-safe).
		d.JoinWatch.Tick(ctx)
		return
	}
	if bearer == "" {
		return
	}
	// ut-docs#7579: every exit, an unreachable main included, still deletes
	// the satellite's expired relayed rows locally (no-op unless it relays).
	defer func() { cloudsync.PurgeRelayed(ctx, d.Db, clock.Now()) }()
	// ut-docs#7183: fetched BEFORE the admin GET and applied AFTER the admin
	// apply (below), so a link or base may lag this till's catalogue rows
	// but never lead them (ADR-0162 §4 amendment 2026-12-10, item 3). A base
	// that led the rows would upload a stale value as a clean update. Do not
	// reorder. On every early return the fetched links are dropped.
	links, linksErr := fetchCloudLinks(ctx, d, client, primary, bearer)
	if linksErr != nil {
		// ut-docs#8088: the main did not answer at all (transport error), so
		// the admin GET would only wait out a second client timeout against
		// the same address. Report it exactly as the admin GET would and end
		// the tick; the next tick (or a link nudge) tries again.
		primaryContactFailed(ctx, d, linksErr.Error())
		return
	}
	url := strings.TrimSuffix(primary, "/") + "/api/sync/admin?have=" + get("sync.pull_version")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	if thisTillIdle(ctx, d) {
		req.Header.Set(tillIdleHeader, "1")
	}
	resp, err := client.Do(req)
	if err != nil {
		// ut-docs#2722: counts toward "main till unreachable" — WARN once
		// per outage, INFO for repeats, and after UnreachableThreshold
		// ticks a rate-limited mDNS search for the main till at a new
		// address (identity-matched and proven; see discovery.PrimaryWatch).
		primaryContactFailed(ctx, d, err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// Something answers at the stored address, but it isn't a till's
		// sync API — the main till's old port now belongs to another
		// program. Same as unreachable for re-discovery purposes.
		primaryContactFailed(ctx, d, "the stored address answers but is not a till ("+resp.Status+")")
		return
	}
	if resp.StatusCode != http.StatusOK {
		logging.L().Errorf("sync pull rejected: %s", resp.Status)
		return
	}
	var out struct {
		Data adminBundleResponse `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		logging.L().Errorf("sync pull: bad response: %v", err)
		return
	}
	// ut-docs#2781: this till's role as the main till holds it, on every
	// answer (unchanged or not).
	if err := rememberOwnTillRole(ctx, d, out.Data.Role); errors.Is(err, data.ErrNotReplica) {
		promotedMidPull()
		return
	}
	// The main till answered here; the asset sync and apply below can take
	// up to the client timeout, and a contact stamped after them would read
	// as contact after a link loss noticed meanwhile (ut-docs#2915 review).
	answeredAt := time.Now()
	now := answeredAt.UTC().Format(time.RFC3339)
	// Files ride alongside the row data: item and category photos can change
	// without moving the admin fingerprint, so this runs every tick
	// (the manifest is cheap; only missing/changed files download).
	if n := syncAssets(ctx, client, primary, bearer, newAssetPruner(d)); n > 0 {
		// New picture files: tiles cached or drawn without them redraw.
		if err := data.NewSellScreenRepo(d.Db).BumpGeneration(ctx); err != nil {
			logging.L().Warnf("sync pull: sell-screen refresh after %d new image(s): %v", n, err)
		}
	}
	if !out.Data.Unchanged {
		basketCustomers := basketCustomersKnown(ctx, d, posRepo) // ut-docs#3253
		applied, err := adminRepo.ApplyAdminWithResult(ctx, out.Data.Bundle)
		if errors.Is(err, data.ErrNotReplica) {
			// ut-docs#5896: promoted to main till while this pull was in
			// flight. Benign race, not a failure. This till is no longer a
			// replica, so stop here: no pull_version / last_pull_at /
			// admin_pulled audit / refresh / last_pull_ok_at / main contact
			// (promote just wiped those sync.* keys), and no plugin or stock
			// pull from the old main.
			promotedMidPull()
			return
		}
		if err != nil {
			logging.L().Errorf("sync pull: apply failed: %v", err)
			// ut-docs#807: sync.last_contact_at deliberately NOT set here.
			// It backs the sync chip's freshness signal (withinLast check
			// below) — setting it unconditionally right after the HTTP
			// round-trip (the pre-#807 behavior) made the chip show healthy
			// contact even on a tick whose apply failed and whose
			// sync.pull_version never advanced, hiding a stuck admin pull.
			// Note this is a strict improvement, not a complete fix: an
			// otherwise-healthy replica whose sales journal is still
			// pushing normally also refreshes this same key from the push
			// side (sync_sales.go), which can mask a stuck admin pull too —
			// pre-existing, not introduced or fixed here.
			return
		}
		forgetCustomersGoneSince(ctx, d, posRepo, basketCustomers)
		revokeChangedUserSessions(ctx, d, posRepo, applied.ChangedUserIDs)
		// ut-docs#3435: a customer the primary erased reaches this till's
		// plugins too — the replica half of the erase handler's publish.
		for _, id := range applied.ErasedCustomerIDs {
			_, _ = plugins.SharedBus(d.Db).PublishCustomerErased(ctx, plugins.CustomerErasedEvent{CustomerID: id})
		}
		// The apply committed, but a promote can still land before these
		// bookkeeping keys: they re-check sync.primary_url in their own tx.
		switch err := d.Settings.SetIfReplica(ctx, map[string]string{
			"sync.pull_version": out.Data.Version,
			"sync.last_pull_at": now,
		}); {
		case errors.Is(err, data.ErrNotReplica):
			promotedMidPull()
			return
		case err != nil:
			logging.L().Errorf("sync pull: record pull version: %v", err)
		}
		_ = posRepo.InsertAudit(ctx, nil, "system", "till", get("sync.till_id"), "admin_pulled",
			map[string]any{"version": out.Data.Version}, now, "")
		refresh(ctx)
		logging.L().Infof("sync pull: admin state %s applied from the primary", out.Data.Version)
	}
	// Reached only when the poll round-tripped AND (nothing changed, or the
	// apply above actually succeeded) — see the early return in the failure
	// branch just above. sync.last_pull_ok_at is this fact alone: the link
	// (ADR-0114) refreshes last_contact_at between its 5-min pulls only
	// while this is recent (refreshLinkContact), so a link over a stuck
	// pull cannot keep the chip green.
	// Both keys commit together, only while this till is still a replica: on
	// an Unchanged answer this is the first guarded write of the tick.
	if err := recordMainContactIfReplica(ctx, d, answeredAt, now); errors.Is(err, data.ErrNotReplica) {
		promotedMidPull()
		return
	}
	primaryContactOK(ctx, d)

	// ut-docs#7183: the admin answer was unchanged or its apply committed, so
	// the links fetched before it can no longer lead the rows.
	if links != nil && !applyCloudLinks(ctx, d, links) {
		promotedMidPull()
		return
	}

	// ut-docs#460 — the plugin set follows the primary. Best-effort like
	// everything else in this tick: syncPullPlugins logs and returns on any
	// failure, never panics and never causes THIS function to return early,
	// so the stock section below still runs. Ordered after the admin apply
	// (a freshly propagated plugin's global plugin_settings rows land on a
	// subsequent admin pull, once installed locally) and before the stock
	// section (whose push-queue gate may legitimately end the tick).
	syncPullPlugins(ctx, d, client, primary, bearer)

	// ut-docs#7579: a satellite shows the main till's cloud notice rows.
	// After rememberOwnTillRole (a role change applies this tick) and before
	// the stock gate below, which may end the tick.
	syncPullNotices(ctx, d, client, primary, bearer)

	// D3b — stock levels follow the primary (it has every till's sale
	// journal, so its aggregate is the shop truth). Runs AFTER the admin
	// apply (corrections may reference freshly synced items/variants) and
	// only when this till's own journal is fully pushed — otherwise the
	// primary hasn't counted our latest sales yet and a correction would
	// briefly re-add sold stock.
	if queued, err := countQueuedSales(ctx, posRepo); err != nil || queued > 0 {
		return
	}
	// Same for a comp/waste removal the main till has not counted yet
	// (owner 2026-12-20): adopting its level would put the stock back.
	if pending, err := shrinkageStockPending(ctx, d, posRepo); err != nil || pending {
		return
	}
	stockRepo := data.NewSyncStockRepo(posRepo)
	surl := strings.TrimSuffix(primary, "/") + "/api/sync/stock?have=" + get("sync.stock_version")
	sreq, err := http.NewRequestWithContext(ctx, http.MethodGet, surl, nil)
	if err != nil {
		return
	}
	sreq.Header.Set("Authorization", "Bearer "+bearer)
	sresp, err := client.Do(sreq)
	if err != nil {
		return // primary just answered the admin poll; transient — next tick retries
	}
	defer sresp.Body.Close()
	if sresp.StatusCode != http.StatusOK {
		logging.L().Errorf("stock sync pull rejected: %s", sresp.Status)
		return
	}
	var sout struct {
		Data stockBundleResponse `json:"data"`
	}
	if err := json.NewDecoder(sresp.Body).Decode(&sout); err != nil {
		logging.L().Errorf("stock sync pull: bad response: %v", err)
		return
	}
	if sout.Data.Unchanged {
		return
	}
	locID, err := posRepo.EnsureStockLocation(ctx)
	if err != nil {
		logging.L().Errorf("stock sync pull: no stock location: %v", err)
		return
	}
	corrections, err := stockRepo.ApplyStockLevels(ctx, sout.Data.Bundle, locID, sout.Data.Version)
	if errors.Is(err, data.ErrNotReplica) {
		promotedMidPull()
		return
	}
	if err != nil {
		logging.L().Errorf("stock sync pull: apply failed, no corrections applied: %v", err)
		return
	}
	if corrections > 0 {
		logging.L().Infof("stock sync: %d level corrections applied from the primary (%s)", corrections, sout.Data.Version)
	}
}

// StartHeldOrderClaimReaffirm periodically re-affirms this till's PRIMARY-side
// table claim for every currently held order (ut-docs#1724) — the periodic
// sibling of Init's boot re-claim step (ut-docs#1704). See
// reaffirmHeldOrderTableClaims' doc comment (tables_claim_proxy.go) for what
// this mechanism actually protects against: RECOVERY of a claim row that
// went missing while this till couldn't reach the primary, bounded to
// roughly one tick interval instead of "until this till's next restart" (the
// only prior trigger). It is not, and cannot be, prevention of a live till's
// legitimate takeover — staleness is judged on tills.last_seen_at, which
// this till's own ordinary sync calls already refresh the moment
// connectivity returns, independent of this tick's cadence. Reuses the same
// 30s cadence as StartSyncPull/StartSyncPush for consistency, not because
// the interval itself bears on correctness. Safe to run unconditionally on
// every till, primary included: claimTableWriteThrough already no-ops to a
// plain local claim when there's no primary configured or it's unreachable,
// same as the boot re-claim step this mirrors. wg registers the goroutine
// with app.Run's shutdown drain, same join shape as every other Start* loop
// here.
func StartHeldOrderClaimReaffirm(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	posRepo := data.NewPOSRepo(d.Db)
	runSyncLoop(ctx, wg, nil, func() { heldOrderClaimReaffirmTick(ctx, d, posRepo) })
}

// heldOrderClaimReaffirmTick is one tick of StartHeldOrderClaimReaffirm,
// extracted so it can be driven directly in tests instead of only via the
// real 30s ticker (same shape as syncPullTick above). Short-circuits before
// any write-through call when there are no held orders at all — the common
// case — so a till with nothing parked pays only the one HeldSalesRepo.List
// read per tick, no extra network round trip.
func heldOrderClaimReaffirmTick(ctx context.Context, d *common.Deps, posRepo *data.POSRepo) {
	held, err := data.NewHeldSalesRepo(d.Db).List(ctx)
	if err != nil {
		logging.L().Errorf("periodic table-claim re-affirm: list held sales: %v", err)
		return
	}
	if len(held) == 0 {
		return
	}
	reaffirmHeldOrderTableClaims(ctx, d, posRepo, held, "periodic re-affirm", false)
}

// syncPullPlugins is the plugin-set section of syncPullTick (ut-docs#460,
// ADR-0011 amendment 2026-08-08): fetch the primary's active
// marketplace-plugin registry and converge this replica's installed set to
// it. Installs go through cloudInstallPlugin — the same
// download-token + Ed25519-verification MarketplaceInstaller path a manual
// install button click takes, just triggered by the tick instead of a
// manager; the primary never ships plugin bytes. Uninstalls go through
// cloudRemovePlugin, the shared uninstall core the manual handler and the
// cloud directive already use.
//
// Best-effort throughout: every failure is logged and skipped, and the
// pull fingerprint (sync.plugins_version) is only advanced once a tick
// converges with NO failures, so a transient marketplace outage is retried
// on every subsequent tick until the set matches. A recover() at the top
// keeps the "never panics" promise honest — runSyncLoop has no recover of
// its own, so a panic in the reload/install path would otherwise kill the
// whole sync loop for good. Never called on the checkout path.
//
// Steady state is NOT a no-op: an Unchanged poll only means the PRIMARY's
// set hasn't moved — it says nothing about local drift (a failed reload,
// anything that slips past the replica guards). The local half of this
// diff reads the plugins table (InstalledPluginVersion): both the version
// AND the install lifecycle state — a row that claims the right version
// while its FILES are missing/unloadable is flipped to
// install_state='broken' by WasmRuntime.Sync and treated as drift here
// (ut-docs#368: a join snapshot writes rows, never bytes — this is how
// such a plugin heals within one tick instead of hiding behind a
// version-only diff forever). The last-applied bundle
// rows are persisted locally
// (sync.plugins_bundle, alongside sync.plugins_version), and on an
// Unchanged response the same diff/converge loop re-runs against that
// cached row set every tick. The `?have=` fingerprint still saves the
// primary→replica payload; only the local diff (a few dozen rows, cheap
// version lookups) repeats.
//
// Scope boundary (intentional, ut-docs#460): only plugins with a
// listing_id — i.e. installed from the marketplace — propagate. A
// file-imported plugin (import-from-file / offline provisioning) has no
// listing on either side: the primary's dump can't include it (no
// plugin_install_status row exists), and the prune below only ever removes
// plugins named by a local install-status record, so a replica-local file
// import is never touched (and import-from-file stays usable on every
// till, replicas included). Provision those per till, as before.
func syncPullPlugins(ctx context.Context, d *common.Deps, client *http.Client, primary, bearer string) {
	defer func() {
		if r := recover(); r != nil {
			logging.L().Errorf("plugin sync: recovered from panic (will retry next tick): %v", r)
		}
	}()
	get := func(k string) string {
		v, _, _ := d.Settings.Get(ctx, k)
		return strings.TrimSpace(v)
	}
	url := strings.TrimSuffix(primary, "/") + "/api/sync/plugins?have=" + get("sync.plugins_version")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := client.Do(req)
	if err != nil {
		return // primary just answered the admin poll; transient — next tick retries
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// A not-yet-upgraded primary answers 404 here — quietly wait for it
		// to upgrade rather than spamming the log every 30s.
		if resp.StatusCode != http.StatusNotFound {
			logging.L().Errorf("plugin sync pull rejected: %s", resp.Status)
		}
		return
	}
	var out struct {
		Data pluginsBundleResponse `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		logging.L().Errorf("plugin sync pull: bad response: %v", err)
		return
	}

	if out.Data.Unchanged {
		// Primary unchanged — still reconcile locally against the cached
		// last-applied rows so local drift heals instead of hiding behind
		// the fingerprint forever.
		var cached data.PluginsBundle
		raw, _, _ := d.Settings.Get(ctx, "sync.plugins_bundle")
		if strings.TrimSpace(raw) == "" || json.Unmarshal([]byte(raw), &cached) != nil {
			// No usable cache (pre-cache release, or corrupt). Clear the
			// fingerprint so the next tick full-fetches and rebuilds it.
			_ = d.Settings.SetIfReplica(ctx, map[string]string{"sync.plugins_version": ""})
			return
		}
		if !stillReplica(ctx, d) {
			return
		}
		convergePluginSet(ctx, d, cached.Plugins)
		return
	}

	if !stillReplica(ctx, d) {
		return
	}
	if convergePluginSet(ctx, d, out.Data.Bundle.Plugins) {
		// Advance the fingerprint (and the reconcile cache) only on full
		// convergence, so any skipped install/uninstall is retried next
		// tick instead of silently forgotten behind an unchanged poll.
		kv := map[string]string{"sync.plugins_version": out.Data.Version}
		if raw, err := json.Marshal(out.Data.Bundle); err == nil {
			kv["sync.plugins_bundle"] = string(raw)
		}
		_ = d.Settings.SetIfReplica(ctx, kv)
	}
}

// fetchCloudLinks polls the main till's cloud-links bundle (ut-docs#7183).
// The bundle is nil on every non-answer: transport error, an older main's
// 401/404 (quiet, the replica keeps the links it got from the join), any other
// status (ERROR), a bad body, or `unchanged`. Best-effort for the links
// themselves; transportErr is set only when the main did not answer at all,
// so the tick can skip its admin GET instead of waiting out a second timeout
// (ut-docs#8088).
func fetchCloudLinks(ctx context.Context, d *common.Deps, client *http.Client, primary, bearer string) (out *cloudLinksBundleResponse, transportErr error) {
	defer func() {
		if r := recover(); r != nil {
			logging.L().Errorf("cloud links sync: recovered from panic (will retry next tick): %v", r)
			out, transportErr = nil, nil
		}
	}()
	have, _, _ := d.Settings.Get(ctx, data.SyncCloudLinksVersionKey)
	url := strings.TrimSuffix(primary, "/") + "/api/sync/cloud-links?have=" + strings.TrimSpace(have)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err // the tick reports an unreachable main and ends
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// A not-yet-upgraded main answers 401 (its auth middleware runs
		// before any mux 404 and does not know the path) or 404: quiet,
		// today's behaviour. A genuinely bad bearer is still reported by the
		// admin poll that follows in the same tick.
		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusUnauthorized {
			logging.L().Errorf("cloud links sync pull rejected: %s", resp.Status)
		}
		return nil, nil
	}
	var body struct {
		Data cloudLinksBundleResponse `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		logging.L().Errorf("cloud links sync pull: bad response: %v", err)
		return nil, nil
	}
	if body.Data.Unchanged {
		return nil, nil
	}
	return &body.Data, nil
}

// applyCloudLinks mirrors a fetched bundle onto this replica. It returns
// false only when this till was promoted meanwhile (the tick then ends); any
// other error is logged and never aborts the tick.
func applyCloudLinks(ctx context.Context, d *common.Deps, resp *cloudLinksBundleResponse) bool {
	err := data.NewSyncCloudLinksRepo(d.Db).Apply(ctx, resp.Bundle, resp.Version)
	if errors.Is(err, data.ErrNotReplica) {
		return false
	}
	if err != nil {
		logging.L().Errorf("cloud links sync: apply failed: %v", err)
	}
	return true
}

// stillReplica is the cheap re-check before the plugin converge (network
// installs, not transactional): a promote that wiped sync.plugins_version
// would otherwise make the old main's full set install/uninstall here.
// A promote landing DURING the converge is accepted (ut-docs#5903 F3).
func stillReplica(ctx context.Context, d *common.Deps) bool {
	ok, err := d.Settings.IsReplica(ctx)
	return err == nil && ok
}

// brokenRefetchMaxAttempts and brokenRefetchBackoffTicks bound the broken-
// plugin marketplace re-fetch (ut-docs#368 round-2 review): a plugin can be
// broken for a reason a re-fetch can never fix (e.g. a binary that installs
// fine but can never load on this device), and without a cap the loop would
// hit the marketplace on every 30s tick forever. After
// brokenRefetchMaxAttempts consecutive attempts without an observed heal,
// the loop attempts only every brokenRefetchBackoffTicks-th tick (~5 min at
// the 30s cadence) — degraded, not stopped, so a marketplace outage that
// merely OUTLASTS the burst still recovers on its own.
const (
	brokenRefetchMaxAttempts  = 5
	brokenRefetchBackoffTicks = 10
)

// restoreHeldNewerFn is the hold lookup behind skipHeldNewerRefetch — a seam
// so tests can hold a plugin without a restore (ut-docs#7612).
var restoreHeldNewerFn = plugins.RestoreHeldNewer

// skipHeldNewerRefetch reports whether a broken plugin must NOT be re-fetched
// this tick: it is held as 'newer' after a restore (its database is newer than
// its code) and the marketplace offers the version already installed, so the
// download could never clear the hold (ut-docs#7612). A newer offered version
// is the only thing that releases it, and re-fetches as before.
func skipHeldNewerRefetch(pluginID, installedVersion, offeredVersion string) bool {
	return restoreHeldNewerFn(pluginID) && !plugins.VersionNewer(offeredVersion, installedVersion)
}

// pluginSyncInstall is convergePluginSet's marketplace install call — a
// package-level seam so tests can drive the follow path without the network
// (ut-docs#2984). Restore the original value (e.g. via t.Cleanup) after
// swapping it. inactive=true installs the plugin switched off (the main has
// it off, ut-docs#6930).
var pluginSyncInstall = cloudSyncInstallPluginVersion

// pluginSyncRemove is convergePluginSet's uninstall call — a seam so tests
// can fail it without a half-installed plugin on disk (ut-docs#2862).
var pluginSyncRemove = cloudRemovePlugin

// Problem-key prefixes for convergePluginSet's WARNs (ut-docs#2862); the
// suffix is the marketplace listing ID. A failure warns once while its key
// is open (a failure repeating every 30s tick would flood the 50-entry
// Problems ring) and is resolved when that listing converges, or when the
// primary stops listing it (the listing's own branch can never run again).
// The broken key is resolved by a successful re-fetch, so a plugin that
// re-breaks on every reload warns again per attempt — bounded by
// shouldRefetchBroken's backoff, which also ERRORs once the burst is spent.
const (
	pluginSyncBrokenKeyPrefix    = "plugin_sync.broken:"
	pluginSyncInstallKeyPrefix   = "plugin_sync.install:"
	pluginSyncUninstallKeyPrefix = "plugin_sync.uninstall:"
	pluginSyncStateKeyPrefix     = "plugin_sync.state:"
)

// warnPluginSyncOnce logs a plugin-sync failure as a keyed WARN the first
// time, and at INFO while that key is still open.
func warnPluginSyncOnce(key, format string, args ...any) {
	if logging.HasOpenProblem(key) {
		logging.L().Infof(format, args...)
		return
	}
	logging.L().WarnProblemf(key, format, args...)
}

// resolvePluginSyncListing closes a listing's broken-re-fetch and install
// problems: it is installed at the right version, or just was.
func resolvePluginSyncListing(listingID string) {
	n := logging.ResolveProblems(pluginSyncBrokenKeyPrefix + listingID)
	n += logging.ResolveProblems(pluginSyncInstallKeyPrefix + listingID)
	if n > 0 {
		logging.L().Infof("plugin sync: %s follows the primary again — %d earlier problem(s) resolved", listingID, n)
	}
}

// dumpPluginSet is the plugin set this till serves to its satellites: the
// marketplace-installed active plugins plus its enabled bundled first-party
// plugins (ADR-0194), so the main till's switch for those reaches them.
func dumpPluginSet(ctx context.Context, repo *data.SyncPluginsRepo) (data.PluginsBundle, error) {
	return repo.DumpActivePluginsWithSystem(ctx, bundled.IDs())
}

// bundledSyncFn is the boot-time embedded install, a seam for tests (the
// default test build embeds nothing).
var bundledSyncFn = bundled.Sync

// followBundledState applies the main till's choice for the bundled
// first-party plugins this build embeds (ADR-0194): ON when the main reports
// the plugin active (a row naming it, with or without a marketplace listing),
// OFF when it does not. The marketplace is never asked: only the embedded,
// lock-verified version runs here, whatever version the main holds. It
// reports whether every local state now matches; a failed write is not
// converged.
func followBundledState(ctx context.Context, d *common.Deps, rows []data.PluginSyncRow) (ok, changed bool) {
	if !bundled.Available() {
		return true, false
	}
	repo := data.NewPluginRepo(d.Db)
	syncRepo := data.NewSyncPluginsRepo(d.Db)
	want := make(map[string]bool, len(rows))
	for _, row := range rows {
		// A marketplace copy the main holds DISABLED does not switch the
		// bundled plugin on (ut-docs#6666); a row without the field (an
		// older main, a bundled-state row) keeps ADR-0194 §9's "named = on".
		want[row.PluginID] = want[row.PluginID] || row.Enabled == nil || *row.Enabled
	}
	// A row that arrived with a join snapshot or a restore (rows without
	// bytes: another version, another trust level, or broken) is put back on
	// the embedded, lock-verified plugin right away, not at the next boot.
	needsSync := false
	for _, id := range bundled.IDs() {
		locked, _ := bundled.LockedVersion(id)
		ver, state, found, err := syncRepo.InstalledPluginVersion(ctx, id)
		if err != nil || !found {
			continue
		}
		trust, _, _ := repo.PluginTrustLevel(ctx, id)
		if ver != locked || state == data.PluginStateBroken || trust != "system" {
			needsSync = true
		}
	}
	if needsSync {
		c, err := bundledSyncFn(ctx, d.Db)
		if err != nil {
			logging.L().Errorf("plugin sync: re-installing the embedded bundled plugins: %v", err)
			return false, c
		}
		changed = c
	}
	ok = true
	for _, id := range bundled.IDs() {
		trust, found, err := repo.PluginTrustLevel(ctx, id)
		if err != nil || !found || trust != "system" {
			continue // not installed here (yet): the boot sync installs it
		}
		cur, err := repo.PluginActive(ctx, id)
		if err != nil {
			logging.L().Errorf("plugin sync: read bundled state of %s: %v", id, err)
			ok = false
			continue
		}
		if cur == want[id] {
			continue
		}
		if err := repo.SetPluginActive(ctx, nil, id, want[id]); err != nil {
			logging.L().Errorf("plugin sync: set bundled %s active=%v: %v", id, want[id], err)
			ok = false
			continue
		}
		logging.L().Infof("plugin sync: bundled %s switched %s to follow the main till", id, map[bool]string{true: "on", false: "off"}[want[id]])
		changed = true
	}
	return ok, changed
}

// followMarketplaceState applies the main's enabled state (plugins.is_active)
// to every marketplace row installed here (ut-docs#6666, ADR-0011 §7). It is
// a separate pass over ALL rows, so another listing's failed install can
// never skip it. convergePluginSet runs it twice (ut-docs#6952): before the
// installs (beforeInstalls=true), so a main that swapped one exclusive
// provider for another converges in one tick (disables run first, so X's
// disable lands before Y's active install is gated), and again after them.
// The first pass defers an enable whose installed version differs from the
// main's: the install about to run lands it on at the main's version, and
// gating it on the old version here (e.g. a revoked release) would refuse it
// for a tick. The second pass applies it if that install failed, as before.
// Rows not installed here are skipped; an enable goes through the same gate as
// a manual one (pluginEnableRefusal) and fails closed under a keyed
// plugin_sync.state problem. A row without the field leaves local state alone.
// ok=false if any row could not be brought to the main's state; changed=true
// if any flip landed.
func followMarketplaceState(ctx context.Context, d *common.Deps, rows []data.PluginSyncRow, beforeInstalls bool) (ok, changed bool) {
	repo := data.NewPluginRepo(d.Db)
	syncRepo := data.NewSyncPluginsRepo(d.Db)
	ok = true
	var enables []data.PluginSyncRow
	flip := func(row data.PluginSyncRow, on bool) bool {
		if err := repo.SetPluginActive(ctx, nil, row.PluginID, on); err != nil {
			if on {
				warnPluginSyncOnce(pluginSyncStateKeyPrefix+row.ListingID, "plugin sync: could not switch %s (%s) on to follow the main till: %v",
					row.PluginName, row.ListingID, err)
			} else {
				warnPluginSyncOnce(pluginSyncStateKeyPrefix+row.ListingID, "plugin sync: the main till has %s (%s) off, but switching it off here failed, so it may still be on: %v",
					row.PluginName, row.ListingID, err)
			}
			ok = false
			return false
		}
		logging.L().Infof("plugin sync: %s switched %s to follow the main till", row.PluginID, map[bool]string{true: "on", false: "off"}[on])
		logging.ResolveProblems(pluginSyncStateKeyPrefix + row.ListingID)
		changed = true
		return true
	}
	for _, row := range rows {
		if row.Enabled == nil || row.ListingID == "" || row.PluginID == "" {
			continue
		}
		if bundled.Available() && bundled.IsBundled(row.PluginID) {
			continue // followBundledState owns it
		}
		version, _, installed, err := syncRepo.InstalledPluginVersion(ctx, row.PluginID)
		if err != nil {
			warnPluginSyncOnce(pluginSyncStateKeyPrefix+row.ListingID, "plugin sync: could not read the local state of %s (%s) to follow the main till: %v",
				row.PluginName, row.ListingID, err)
			ok = false
			continue
		}
		if !installed {
			continue // the install-failure problem already covers it
		}
		cur, err := repo.PluginActive(ctx, row.PluginID)
		if err != nil {
			warnPluginSyncOnce(pluginSyncStateKeyPrefix+row.ListingID, "plugin sync: could not read whether %s (%s) is on, to follow the main till: %v",
				row.PluginName, row.ListingID, err)
			ok = false
			continue
		}
		switch {
		case cur == *row.Enabled:
			logging.ResolveProblems(pluginSyncStateKeyPrefix + row.ListingID)
		case !*row.Enabled:
			flip(row, false) // phase A: a disable is always safe
		case beforeInstalls && version != row.Version:
			// The upgrade install below lands it on at the main's version;
			// the after-installs pass covers a failed install.
		default:
			enables = append(enables, row)
		}
	}
	for _, row := range enables { // phase B: enables, after every disable
		if refusal := pluginEnableRefusal(ctx, d, row.PluginID); refusal != nil {
			warnPluginSyncOnce(pluginSyncStateKeyPrefix+row.ListingID, "plugin sync: cannot switch %s (%s) on to follow the main till: %v",
				row.PluginName, row.ListingID, refusal)
			ok = false
			continue
		}
		flip(row, true)
	}
	return ok, changed
}

// followStateInto runs followMarketplaceState and folds its result into
// convergePluginSet's converged/changed, reloading plugins after any flip.
func followStateInto(ctx context.Context, d *common.Deps, rows []data.PluginSyncRow, beforeInstalls bool, converged, changed *bool) {
	stateOK, stateChanged := followMarketplaceState(ctx, d, rows, beforeInstalls)
	if !stateOK {
		*converged = false
	}
	if stateChanged {
		*changed = true
		if err := d.ReloadPlugins(ctx); err != nil {
			logging.L().Warnf("plugin sync: reload after following the main till's enabled state: %v", err)
		}
	}
}

// relistSource finds the stale record of a plugin the main re-listed (ut-docs#7034):
// an Active record for row's plugin under a listing the main no longer lists, on
// this till. Several candidates: newest UpdatedAt, then the smaller listing id.
func relistSource(records map[string]plugins.InstallStatusRecord, inPrimary map[string]bool, row data.PluginSyncRow) (plugins.InstallStatusRecord, bool) {
	var best plugins.InstallStatusRecord
	found := false
	for id, rec := range records {
		if id == row.ListingID || inPrimary[id] || rec.State != plugins.InstallStateActive || rec.PluginID != row.PluginID {
			continue
		}
		if !found || rec.UpdatedAt > best.UpdatedAt || (rec.UpdatedAt == best.UpdatedAt && rec.ListingID < best.ListingID) {
			best, found = rec, true
		}
	}
	if found && best.ListingID == "" {
		return plugins.InstallStatusRecord{}, false
	}
	return best, found
}

// listingHeldByOther reports an Active record under row's listing id that
// belongs to a different plugin: it must never be overwritten (ut-docs#7034).
func listingHeldByOther(records map[string]plugins.InstallStatusRecord, row data.PluginSyncRow) bool {
	cur, ok := records[row.ListingID]
	return ok && cur.State == plugins.InstallStateActive && cur.PluginID != row.PluginID
}

// dropRelistedRecord deletes the stale record by listing id (ut-docs#7034).
func dropRelistedRecord(ctx context.Context, store *plugins.InstallStatusStore, d *common.Deps, src plugins.InstallStatusRecord, pluginID string) {
	if err := store.DeleteListing(ctx, src.ListingID, pluginID); err != nil {
		logging.L().Warnf("plugin sync: drop stale record %s of relisted %s (will retry): %v", src.ListingID, pluginID, err)
		return
	}
	clearBrokenRefetch(d, src.ListingID)
}

// rekeyRelisted re-keys a converged relisted plugin's record to the new
// listing: save L2 first, delete the stale one only if that succeeded, so the
// plugin always has an Active record (ut-docs#7034). Errors retry next tick.
func rekeyRelisted(ctx context.Context, store *plugins.InstallStatusStore, d *common.Deps, row data.PluginSyncRow, src plugins.InstallStatusRecord, version string) {
	name := src.PluginName
	if name == "" {
		name = row.PluginName
	}
	if err := store.Save(ctx, plugins.InstallStatusRecord{
		ListingID: row.ListingID, PluginID: row.PluginID, PluginName: name,
		CurrentVersion: version, State: plugins.InstallStateActive,
	}); err != nil {
		logging.L().Warnf("plugin sync: re-key %s to %s (will retry): %v", row.PluginID, row.ListingID, err)
		return
	}
	dropRelistedRecord(ctx, store, d, src, row.PluginID)
}

// convergePluginSet makes this till's marketplace-installed plugin set match
// the given primary registry rows — the shared diff loop of both the
// changed-bundle and steady-state (cached rows) paths of syncPullPlugins.
// "Match" covers install state, not just version: a locally-broken plugin at
// the otherwise-correct version (row present, binary missing/unloadable —
// ut-docs#368) is reconverged through the same verified re-fetch as a
// version mismatch. Returns true only if every needed install/uninstall
// succeeded.
func convergePluginSet(ctx context.Context, d *common.Deps, rows []data.PluginSyncRow) bool {
	repo := data.NewSyncPluginsRepo(d.Db)
	statusStore := plugins.NewInstallStatusStore(d.Db)
	converged := true
	changed := false // any install/uninstall landed: recompute the chip count

	// The bundled first-party plugins follow the main's switch and are never
	// fetched; their rows are not marketplace installs.
	bundledOK, bundledChanged := followBundledState(ctx, d, rows)
	if !bundledOK {
		converged = false
	}
	if bundledChanged {
		changed = true
		if err := d.ReloadPlugins(ctx); err != nil {
			logging.L().Warnf("plugin sync: reload after following the main till's bundled switch: %v", err)
		}
	}
	// The listings the primary has (bundled rows included; a bundled-state or
	// malformed row with no PluginID is not one), built first because the
	// prune below and the problem resolution at the end both read it.
	inPrimary := make(map[string]bool, len(rows))
	// The plugin ids those listings carry: a stale record for an old listing
	// of a plugin the primary now lists under a new one must not uninstall it
	// (ut-docs#7012).
	inPrimaryPlugin := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.ListingID == "" || row.PluginID == "" {
			continue
		}
		inPrimary[row.ListingID] = true
		inPrimaryPlugin[row.PluginID] = true
	}
	// Uninstalls: a listing this till holds as active that the primary no
	// longer has. Runs BEFORE the installs (ut-docs#7006): a main that swapped
	// exclusive owners by uninstalling X (no row for it any more) and installing
	// Y must have X gone before Y's active install, or PersistManifest's
	// exclusive-owner refusal fires on Y for one tick. Keyed off local
	// plugin_install_status records, so only marketplace-installed plugins can
	// ever be pruned (scope boundary above). NOTE: a record stays State=Active while its plugin is merely
	// BROKEN (installed but unloadable, plugins.install_state='broken') —
	// the install lifecycle and load health are separate facts, and
	// wasm Sync's markBroken must never demote the record to Failed, or this
	// loop skips the plugin forever and it can never be uninstalled from a
	// replica (round-2 review BLOCKER; replicas reject manual uninstall).
	records, err := statusStore.List(ctx)
	recordsOK := err == nil
	if err != nil {
		logging.L().Errorf("plugin sync: list local install records: %v", err)
		converged = false
		records = nil
	}
	pendingUninstall := make(map[string]bool)
	for listingID, rec := range records {
		if inPrimary[listingID] || rec.State != plugins.InstallStateActive || rec.PluginID == "" {
			continue
		}
		// ut-docs#7012: the primary re-listed this plugin under a new listing
		// id. Removing by PluginID would drop its settings and storage. The
		// install loop below is a no-op for L2 at the same version and an
		// in-place upgrade otherwise. The stale record is left alone here;
		// the install loop re-keys it to L2 (relistSource, ut-docs#7034) and
		// deletes it by listing id (ClearForPlugin would also drop L2's
		// record). Until then it keeps P prunable once the primary drops it.
		if inPrimaryPlugin[rec.PluginID] {
			continue
		}
		pendingUninstall[listingID] = true
		if _, err := pluginSyncRemove(ctx, d, rec.PluginID); err != nil {
			warnPluginSyncOnce(pluginSyncUninstallKeyPrefix+listingID, "plugin sync: uninstall %s (removed on the primary) failed (will retry): %v",
				rec.PluginID, err)
			converged = false
			continue
		}
		// A plugin pruned while in the broken-re-fetch backoff would
		// otherwise leave its stale attempt counter behind forever — the
		// healthy-reconvergence path is the only other place that clears it.
		clearBrokenRefetch(d, listingID)
		logging.L().Infof("plugin sync: uninstalled %s to follow the primary", rec.PluginID)
		if logging.ResolveProblems(pluginSyncUninstallKeyPrefix+listingID) > 0 {
			logging.L().Infof("plugin sync: uninstall of %s succeeded — earlier problem resolved", rec.PluginID)
		}
		changed = true
	}
	// The main's enabled state, applied to every listing independent of the
	// install results below (ut-docs#6666), first, after the prune and BEFORE
	// the installs (ut-docs#6952): a main that swapped exclusive owners (layout preset X
	// off, preset Y on; likewise two fiscal-sign plugins) must have X's
	// disable land before Y's active install, or PersistManifest's
	// exclusive-owner refusal fires on Y for one tick. This pass only touches
	// rows already installed here and defers an enable that an upgrade install
	// below will make; an install the main has off lands off (ut-docs#6930)
	// and one it has on lands on.
	followStateInto(ctx, d, rows, true, &converged, &changed)

	// Installs/updates: listing active on the primary, missing, at a
	// different version locally, or locally BROKEN (right version, files
	// missing/unloadable — ut-docs#368) → re-fetch from the marketplace
	// (verified), pinned to the PRIMARY's version — not the marketplace's
	// latest — so a primary deliberately held behind latest doesn't fork
	// its replicas. The broken case rides the exact same Ed25519-verified
	// cloudInstallPluginVersion path as a version mismatch: zero new
	// transfer mechanism, the install simply re-lands the files and flips
	// the row back to 'installed'.
	// The bundled first-party plugins are never fetched; their rows are not
	// marketplace installs.
	for _, row := range rows {
		if row.ListingID == "" || row.PluginID == "" {
			continue // a bundled-state row (handled above) or a malformed one
		}
		if bundled.Available() && bundled.IsBundled(row.PluginID) {
			// Never installed from the marketplace on this build; the listing
			// is not an install record here, so the prune loop above must not
			// see it as one either (it has none).
			continue
		}
		version, installState, installed, err := repo.InstalledPluginVersion(ctx, row.PluginID)
		if err != nil {
			logging.L().Errorf("plugin sync: read local state for %s: %v", row.PluginID, err)
			converged = false
			continue
		}
		if installed && version == row.Version && installState != data.PluginStateBroken {
			clearBrokenRefetch(d, row.ListingID)
			resolvePluginSyncListing(row.ListingID)
			if src, ok := relistSource(records, inPrimary, row); ok && !listingHeldByOther(records, row) {
				rekeyRelisted(ctx, statusStore, d, row, src, version)
			}
			continue
		}
		if installed && installState == data.PluginStateBroken {
			// Bounded retry (round-2 review): a re-fetch can't fix every
			// breakage (a binary that installs fine but can never load on
			// this device re-breaks on the very next reload), so past
			// brokenRefetchMaxAttempts consecutive attempts without an
			// observed heal the loop degrades to one attempt every
			// brokenRefetchBackoffTicks ticks instead of every tick.
			if skipHeldNewerRefetch(row.PluginID, version, row.Version) {
				// ut-docs#7612: held as 'newer' after a restore and the same
				// version is offered: a download cannot clear it. Not a
				// retry attempt (the backoff counter is untouched), logged once.
				warnPluginSyncOnce(pluginSyncBrokenKeyPrefix+row.ListingID, "plugin sync: %s (%s@%s) is held after a restore — its data is newer than this version; waiting for a newer version instead of re-fetching",
					row.PluginName, row.ListingID, row.Version)
				converged = false
				continue
			}
			if !shouldRefetchBroken(d, row.ListingID, row.Version) {
				converged = false // still broken — just not retrying this tick
				continue
			}
			warnPluginSyncOnce(pluginSyncBrokenKeyPrefix+row.ListingID, "plugin sync: %s (%s@%s) is broken locally (registered but not loadable) — re-fetching from the marketplace",
				row.PluginName, row.ListingID, row.Version)
		}
		// The main has it off (an explicit false — a missing field never means
		// off, ADR-0011 #6666 amendment): install it off, so it never runs here
		// and an exclusive group it shares with an active plugin cannot refuse it.
		inactive := row.Enabled != nil && !*row.Enabled
		// ut-docs#6928: the main's list of tenders it owns by this plugin; nil
		// (absent or empty) adopts nothing.
		var adopt []string
		if row.OwnedPaymentMethodIDs != nil {
			adopt = *row.OwnedPaymentMethodIDs
		}
		// ut-docs#7034: a relisted plugin (P's Active record sits under a
		// listing the main dropped) has no record under L2, so a failed or
		// mismatched install would uninstall P or record a Failed L2. Pre-adopt
		// L2 as a copy of the stale record first: the install then sees a prior
		// good version and rolls back, and P always has an Active record.
		src, relisted := relistSource(records, inPrimary, row)
		if relisted && listingHeldByOther(records, row) {
			relisted = false // L2 belongs to another plugin: never overwrite or drop for it
		}
		preAdopted := false
		if cur, ok := records[row.ListingID]; relisted && !(ok && cur.State == plugins.InstallStateActive && cur.PluginID == row.PluginID) {
			adopted := src
			adopted.ListingID, adopted.UpdatedAt = row.ListingID, ""
			if installed {
				adopted.CurrentVersion = version
			}
			if adopted.PluginName == "" {
				adopted.PluginName = row.PluginName
			}
			adopted.TargetVersion, adopted.MessageKey, adopted.Retryable = "", "", false
			adopted.State = plugins.InstallStateActive
			if err := statusStore.Save(ctx, adopted); err != nil {
				logging.L().Warnf("plugin sync: adopt %s record for relisted %s (skipping install this tick): %v", row.ListingID, row.PluginID, err)
				converged = false
				continue
			}
			preAdopted = true
		}
		// Checked before the download: this till already refused this version
		// as needing a newer till; only a restart (a new till) tries again.
		if _, refused := tillTooOldRefusals.Load(tillTooOldKey(row.ListingID, row.Version)); refused {
			converged = false
			continue
		}
		if _, err := pluginSyncInstall(ctx, d, row.ListingID, row.Version, inactive, adopt); err != nil {
			// ADR-0169: a plugin that runs in the cloud (type `channel`) can
			// never be installed on a till, so there is nothing to follow —
			// not a failure to retry every tick.
			if errors.Is(err, plugins.ErrCloudHostedPlugin) || errors.Is(err, plugins.ErrTestOnlyPlugin) {
				logging.L().Infof("plugin sync: %s (%s) runs in the cloud, not on a till — nothing to follow", row.PluginName, row.ListingID)
				if preAdopted {
					if derr := statusStore.DeleteListing(ctx, row.ListingID, row.PluginID); derr != nil {
						logging.L().Warnf("plugin sync: drop pre-adopted record %s: %v", row.ListingID, derr)
					}
				}
				continue
			}
			if errors.Is(err, plugins.ErrTillTooOld) {
				tillTooOldRefusals.Store(tillTooOldKey(row.ListingID, row.Version), true)
				warnPluginSyncOnce(pluginSyncInstallKeyPrefix+row.ListingID, "plugin sync: %s (%s@%s) needs a newer version of this till; update the till. Not downloaded again until then: %v",
					row.PluginName, row.ListingID, row.Version, err)
				converged = false
				continue
			}
			if errors.Is(err, plugins.ErrBadMinTill) {
				// The signed manifest of this version never changes.
				tillTooOldRefusals.Store(tillTooOldKey(row.ListingID, row.Version), true)
				warnPluginSyncOnce(pluginSyncInstallKeyPrefix+row.ListingID, "plugin sync: %s (%s@%s) gives a minimum till version that is not a version number; the publisher must fix it. Not downloaded again: %v",
					row.PluginName, row.ListingID, row.Version, err)
				converged = false
				continue
			}
			if errors.Is(err, errUrgentBusy) { // ADR-0287: a sale or payment is open; next tick again
				converged = false
				continue
			}
			warnPluginSyncOnce(pluginSyncInstallKeyPrefix+row.ListingID, "plugin sync: install %s (%s@%s) from the marketplace failed (will retry): %v",
				row.PluginName, row.ListingID, row.Version, err)
			converged = false
			continue
		}
		logging.L().Infof("plugin sync: installed %s (%s@%s) to follow the primary",
			row.PluginName, row.ListingID, row.Version)
		if relisted {
			// Only when the install left L2 Active for this plugin (a stub or
			// odd installer could leave another plugin's record there).
			if l2, ok, gerr := statusStore.Get(ctx, row.ListingID); gerr == nil && ok &&
				l2.State == plugins.InstallStateActive && l2.PluginID == src.PluginID {
				dropRelistedRecord(ctx, statusStore, d, src, row.PluginID)
			}
		}
		resolvePluginSyncListing(row.ListingID)
		changed = true
	}

	// Second pass, after the installs (the prune already ran, before them,
	// ut-docs#7006; it never touches a disabled-but-listed plugin): applies an
	// enable the first pass deferred whose upgrade install failed (the old version, as before
	// ut-docs#6952), and closes a state problem a successful install made moot.
	// A no-op for every row already at the main's state.
	followStateInto(ctx, d, rows, false, &converged, &changed)

	// A listing the primary dropped can never recover on its install/broken
	// branch (it is no longer visited), and one that is no longer a pending
	// uninstall — the primary re-added it, or its record went away or left
	// Active by another path (a cloud directive, a failed install) — never
	// reaches the uninstall branch again: close those keyed problems, or they
	// would stay open for good (ut-docs#2862). An unreadable records list
	// says nothing about pending uninstalls, so it closes none.
	if n := logging.ResolveProblemsWhere(func(key string) bool {
		if id, ok := strings.CutPrefix(key, pluginSyncBrokenKeyPrefix); ok {
			return !inPrimary[id]
		}
		if id, ok := strings.CutPrefix(key, pluginSyncInstallKeyPrefix); ok {
			return !inPrimary[id]
		}
		if id, ok := strings.CutPrefix(key, pluginSyncStateKeyPrefix); ok {
			return !inPrimary[id]
		}
		if id, ok := strings.CutPrefix(key, pluginSyncUninstallKeyPrefix); ok {
			return inPrimary[id] || (recordsOK && !pendingUninstall[id])
		}
		return false
	}); n > 0 {
		logging.L().Infof("plugin sync: %d problem(s) for listings the primary dropped or re-added resolved", n)
	}
	if changed {
		// The status-bar chip's pending count ("Updates are installed from
		// the main till (N)") is the scheduler's marketplace-vs-installed
		// check, recomputed every 15 min; following just changed what is
		// installed, so recompute it now rather than show a stale count
		// (ut-docs#2984). On a replica the tick only counts — it never
		// applies an update (ut-docs#460).
		pluginUpdateTickFn(ctx, d)
	}
	return converged
}

// shouldRefetchBroken reports whether this tick may attempt a marketplace
// re-fetch for a broken plugin, and does the attempt bookkeeping when it
// says yes. The first brokenRefetchMaxAttempts consecutive ticks attempt
// every time (covers the ordinary join-snapshot heal, which succeeds on
// attempt one); past that, only every brokenRefetchBackoffTicks-th tick
// attempts, and the first skipped tick logs — at error level, distinct from
// the per-attempt warn — that automatic recovery is not progressing.
// Counted per listing+version, in memory (Deps.BrokenRefetch); the counter
// clears when convergePluginSet later observes the plugin healthy, or when
// the primary moves the listing to a different version.
func shouldRefetchBroken(d *common.Deps, listingID, version string) bool {
	d.BrokenRefetchMu.Lock()
	defer d.BrokenRefetchMu.Unlock()
	if d.BrokenRefetch == nil {
		d.BrokenRefetch = map[string]*common.BrokenRefetchState{}
	}
	st := d.BrokenRefetch[listingID]
	if st == nil || st.Version != version {
		st = &common.BrokenRefetchState{Version: version}
		d.BrokenRefetch[listingID] = st
	}
	if st.Attempts < brokenRefetchMaxAttempts {
		st.Attempts++
		return true
	}
	st.TicksSkipped++
	if st.TicksSkipped >= brokenRefetchBackoffTicks {
		st.TicksSkipped = 0
		st.Attempts++ // stays past the cap: the slow cadence continues
		return true
	}
	if st.TicksSkipped == 1 {
		logging.L().Errorf("plugin sync: %s@%s is still broken after %d re-fetch attempts — automatic recovery is not progressing (a re-fetch can't fix a binary that can't load on this device); backing off to one attempt every %d ticks. Fix the cause (e.g. publish/install a compatible version on the primary) or re-install manually on the primary; restarting this till also resets the backoff",
			listingID, version, st.Attempts, brokenRefetchBackoffTicks)
	}
	return false
}

// clearBrokenRefetch forgets a listing's re-fetch attempt count once the
// plugin is observed installed-and-healthy at the primary's version.
func clearBrokenRefetch(d *common.Deps, listingID string) {
	d.BrokenRefetchMu.Lock()
	defer d.BrokenRefetchMu.Unlock()
	delete(d.BrokenRefetch, listingID)
}

// revokeChangedUserSessions signs out, on this additional till, every user
// whose pin_hash, is_active or role the committed admin pull changed or
// removed (ut-docs#2758, ADR-0115 §3 amendment). Gated by the till setting
// sync.user_change_nudge (default off: today's behaviour). The pull is the
// correctness path, so a missed main-till nudge or an offline additional
// till converges on its next poll. Logs and audits user ids only, never a
// PIN or a hash. Best-effort: a failure logs and the next pull cannot
// repeat it (the rows already match), so each failure is named.
func revokeChangedUserSessions(ctx context.Context, d *common.Deps, posRepo *data.POSRepo, ids []string) {
	if len(ids) == 0 || !d.UserChangeNudgeEnabled(ctx) {
		return
	}
	authRepo := data.NewAuthRepo(d.Db)
	now := time.Now().UTC().Format(time.RFC3339)
	for _, id := range ids {
		if err := authRepo.RevokeUserSessions(ctx, id); err != nil {
			logging.L().Errorf("sync pull: revoke sessions of user %s: %v", id, err)
			continue
		}
		if err := posRepo.InsertAudit(ctx, nil, "system", "user", id, "user_sessions_revoked_by_pull",
			map[string]any{"via": "admin_pull"}, now, ""); err != nil {
			logging.L().Warnf("sync pull: audit session revoke of user %s: %v", id, err)
		}
	}
	logging.L().Infof("sync pull: signed out %d user(s) whose sign-in changed on the main till", len(ids))
}
