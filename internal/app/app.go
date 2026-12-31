// Package app is the till's full boot sequence — config, DB/migrations,
// plugin host, marketplace enrolment, pages/mux, background jobs, and the
// HTTP server — factored out of main.go so it can be driven by more than
// one entry point. cmd/unitill-desktop already proves the shared-core
// pattern for desktop shells (spawn the same server binary, point a native
// WebView at localhost); mobile/mobile.go (ADR-0023, spec: the Android/iOS
// gomobile-bind shell) needs the identical boot sequence run IN-PROCESS
// instead, since a mobile app can't spawn a sibling binary — this package
// is what makes that possible without duplicating main.go's ~150 lines.
package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joho/godotenv"
	"github.com/universaltill/universal-till/internal/alerts"
	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/lanandroid"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/noticeread"
	"github.com/universaltill/universal-till/internal/pages"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/pihealth"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/bundled"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
	"github.com/universaltill/universal-till/internal/powerctl"
	"github.com/universaltill/universal-till/internal/procrestart"
	"github.com/universaltill/universal-till/internal/recovery"
	"github.com/universaltill/universal-till/internal/secrets"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/server"
	"github.com/universaltill/universal-till/internal/settings"
	"github.com/universaltill/universal-till/internal/termsnotice"
	"github.com/universaltill/universal-till/internal/updates"
)

// pagesInit is a seam over pages.Init: production always calls it exactly as
// pages.Init behaves, but a test can swap this var for a wrapper that
// observes the *common.Deps Run receives (e.g. to prove Run's shutdown
// actually drains deps.AsyncWork — see
// TestRun_WaitsForAsyncWorkBeforeClosingDatabase in app_test.go) without
// Run itself needing to export deps. Declared as `var x = pkg.Func` (not
// spelling out the func type) so this file doesn't need to import net/http
// just to name pages.Init's return type.
var pagesInit = pages.Init

// recoveryServe is a seam over recovery.Serve (same idiom as pagesInit): a
// test can swap it to observe that boot-failure recovery mode was entered
// without binding a real listener (ut-docs#7673).
var recoveryServe = recovery.Serve

// currencyDecimalsAtStart is a seam over pages.CheckCurrencyDecimalsAtStart.
var currencyDecimalsAtStart = pages.CheckCurrencyDecimalsAtStart

// noteNewerDataAtBoot is a seam over selfupdate.NoteNewerDataAtBoot.
var noteNewerDataAtBoot = selfupdate.NoteNewerDataAtBoot

// noteBootFailure tells selfupdate about a boot failure that may be a
// half-finished update: only "this build is older than the data" can be
// (ut-docs#8028).
func noteBootFailure(f recovery.Failure) {
	if f.Kind == recovery.KindAppOlderThanData {
		noteNewerDataAtBoot()
	}
}

// bootDBOptions: the live boot path takes the verified pre-migration copy
// (ut-docs#8150); no other caller of db.Open does.
var bootDBOptions = db.Options{PreMigrationSnapshot: true}

// raiseBootDiskProblem raises the disk.low Problem when the update was refused
// for lack of room to take the pre-migration copy (ut-docs#8150). One entry
// per episode: a Retry that fails the same way does not add another.
func raiseBootDiskProblem(err error) {
	if errors.Is(err, db.ErrMigrationDiskLow) && !server.DiskLowOpen(time.Now()) {
		logging.L().WarnDiskProblemf(server.ProblemKeyDiskLow, "database update waiting for free space: %v", err)
	}
}

// Run boots the till and blocks serving HTTP until ctx is cancelled (or a
// fatal startup error occurs). Every env var config.Init and its callees
// read (UT_DATA_DIR, UT_LISTEN_ADDR, UT_AUTH, UT_OPEN_BROWSER, ...) must be
// set by the caller BEFORE calling Run — this function reads process
// environment/config exactly once, the same way main() always has.
//
// Fatal startup errors return here instead of calling log.Fatalf (unlike
// the original main() body this was extracted from) — a mobile host process
// must never be os.Exit'd out from under its own app, and a CLI caller can
// still choose to log.Fatalf on the returned error itself.
func Run(parent context.Context) error {
	// Power panel "Close app": asking Run to stop is the same cancel Ctrl-C
	// and SIGTERM cause, so background work drains and SQLite closes cleanly.
	ctx, cancelRun := context.WithCancel(parent)
	defer cancelRun()
	powerctl.SetQuit(cancelRun)
	defer powerctl.SetQuit(nil)
	envFile := os.Getenv("UT_ENV_FILE")
	if envFile == "" {
		envFile = "pos.env"
	}
	// envFileUsed is the absolute path of the pos.env actually loaded, ""
	// when none was — logged in the startup line (ut-docs#2720): "which
	// pos.env did this till read, if any?" is the first question for a
	// till that talks to the wrong cloud (or none).
	envFileUsed := ""
	if err := godotenv.Load(envFile); err == nil {
		envFileUsed = envFile
		if abs, err := filepath.Abs(envFile); err == nil {
			envFileUsed = abs
		}
	}

	logging.Init()
	log := logging.L()

	log.Infof("Universal Till POS starting...")

	cfg, err := config.Init()
	if err != nil {
		return err
	}
	// ADR-0113 §1.6 (ut-docs#2795): on the public demo till every outbound
	// client and dial built by internal/netaccess denies, and every network
	// service start below is skipped. Set before anything can make a request;
	// cleared on return so a later Run in the same process starts clean.
	netaccess.SetDemo(cfg.Demo)
	defer netaccess.SetDemo(false)
	// ut-docs#3814: UT_LAN_DISCOVERY=0 (the e2e/docs-shots harness) silences
	// mDNS advertising and browsing for this process; cleared on return.
	discovery.SetLANDisabled(!cfg.LANDiscovery)
	defer discovery.SetLANDisabled(false)

	// Rotating, redacted log file under <data dir>/logs (ut-docs#2720): a
	// Windows GUI launch discards stdout, so without this a field till
	// leaves no trace at all. On for desktop/server OSes, off on
	// Android/iOS; UT_LOG_FILE=0 disables, UT_LOG_FILE=<path> relocates.
	// Best-effort — a till whose log folder can't be created still sells.
	if logPath, on := logging.ResolveFile(os.Getenv("UT_LOG_FILE"), cfg.DataDir, runtime.GOOS, "till.log"); on {
		if err := logging.AttachFile(logPath); err != nil {
			log.Warnf("log file unavailable (logging to stdout only): %v", err)
		} else {
			defer logging.DetachFile()
		}
	}
	// ut-docs#7911: name the running binary before anything can fail into
	// recovery mode, so till.log always says which build booted.
	exePath, _ := os.Executable()
	log.Infof("%s", bootIdentityLine(buildinfo.Version, exePath, cfg.DataDir))

	// Exclusive lock on the data directory (ut-docs#1097): must be acquired
	// before ANYTHING below touches cfg.DBPath's directory — the legacy-data
	// migration and pending-restore apply are exactly the kind of one-shot,
	// no-going-back file operations a second concurrent unitill-pos process
	// must never race. A port probe (the desktop shell's old signal for "is
	// a server already running") only answers whether something is
	// listening; this answers whether something already owns the data,
	// which is the question that actually decides whether it's safe to
	// proceed. Held for this whole function's lifetime via defer, released
	// after database.Close() below (declared first here so it unlocks last).
	dataDirLock, err := db.AcquireDataDirLock(cfg.DBPath)
	if err != nil {
		// ut-docs#7911: main's Fatalf runs after the log file is detached, so
		// without this till.log would show "starting" and no reason.
		if errors.Is(err, db.ErrDataDirLocked) {
			refusal := fmt.Errorf("another Universal Till server is already running against %s — refusing to start a second instance against the same data (ut-docs#1097): %w", filepath.Dir(cfg.DBPath), err)
			log.Errorf("%v", refusal)
			return refusal
		}
		log.Errorf("acquire data directory lock in %s: %v", filepath.Dir(cfg.DBPath), err)
		return fmt.Errorf("acquire data directory lock: %w", err)
	}
	defer dataDirLock.Release()

	// From here on, a failure is handled by ut-docs#1436/ADR-0075's
	// boot-failure recovery mode instead of exiting: this process already
	// exclusively owns the data directory (the lock above), so nothing
	// below can race a second writer the way #1097 did — every failure
	// past this point is retriable in place. db.ErrDataDirLocked above is
	// deliberately NOT part of this loop; see recovery.Classify's doc
	// comment for why that stays a hard exit.
	var database *db.DB
	restoreApplied := false
	progress := bootProgress(ctx)
	progress.DatabaseWork(true)
	// A crash between the two renames of a restore leaves no database file;
	// finish or undo it before anything below opens (and so creates) one
	// (ut-docs#5089).
	if recovered, recErr := db.RecoverInterruptedRestore(cfg.DBPath); recErr != nil {
		log.Errorf("restore: recover an interrupted restore: %v", recErr)
	} else if recovered {
		restoreApplied = true
	}
	// ut-docs#5058 UT-5: a staged JOIN wipes this database on the apply
	// below. Sales rung since it was staged go to the new main till first
	// (bounded, best effort; a failure is logged and they stay in the
	// pre-restore copy in the backups folder).
	if db.PendingRestore(cfg.DBPath) && !db.RestoreSwapPending(cfg.DBPath) {
		if _, statErr := os.Stat(db.ReplicaIdentityPath(cfg.DBPath)); statErr == nil {
			if old, openErr := openBootDB(ctx, cfg.DBPath); openErr == nil {
				pages.ReplayStagedJoinAtStart(ctx, old.DB, cfg.DBPath)
				_ = old.Close()
			} else {
				log.Errorf("join: open this till's database to send its latest sales before the join is applied: %v", openErr)
			}
		}
	}
	for {
		// Not while a restore swap is unfinished: a copied-in legacy DB would
		// hide the missing file and the journal would be dropped (ut-docs#5089).
		if !db.RestoreSwapPending(cfg.DBPath) {
			paths.MigrateLegacyData(cfg.DBPath)
		}

		var attemptErr error
		if applied, restoreErr := db.ApplyPendingRestore(cfg.DBPath); restoreErr != nil {
			attemptErr = fmt.Errorf("apply pending restore: %w", restoreErr)
		} else {
			if applied {
				log.Infof("staged backup restore applied to %s", cfg.DBPath)
				restoreApplied = true
			}
			// Put back the photos a restored backup carries (ut-docs#2724).
			// Every boot, so an interrupted restore finishes; best-effort,
			// never fatal — the till sells without photos.
			if n, assetErr := db.RestoreBackupAssets(cfg.DBPath, paths.Data("public", "assets")); assetErr != nil {
				log.Warnf("restore backup photos: %v", assetErr)
			} else if n > 0 {
				log.Infof("restored %d photo file(s) from the backup", n)
			}
			// Plugin databases and blobs a restored backup carries
			// (ut-docs#3157), before any plugin loads. Same terms.
			if n, pdErr := db.RestoreBackupPluginData(cfg.DBPath, paths.Data("plugin-data")); pdErr != nil {
				log.Warnf("restore backup plugin data: %v", pdErr)
			} else if n > 0 {
				log.Infof("restored %d plugin data file(s) from the backup", n)
			}
			// Best-effort housekeeping, never fatal: a sweep failure must
			// not block boot (offline-first — startup can't depend on this
			// succeeding).
			if n, sweepErr := db.SweepOrphanedJoinSnapshots(cfg.DBPath); sweepErr != nil {
				log.Warnf("sweep orphaned join snapshots: %v", sweepErr)
			} else if n > 0 {
				log.Infof("swept %d orphaned join-snapshot file(s)", n)
			}
			// Uploads a crash left mid-check (ut-docs#5070), same terms.
			if n, sweepErr := db.SweepOrphanedUploads(cfg.DBPath, time.Now()); sweepErr != nil {
				log.Warnf("sweep orphaned backup uploads: %v", sweepErr)
			} else if n > 0 {
				log.Infof("swept %d orphaned backup upload file(s)", n)
			}
			database, attemptErr = openBootDB(ctx, cfg.DBPath)
			if attemptErr == nil {
				// How many decimals the shop's currency is written with is
				// read (or decided once) before anything is served. A till
				// that cannot read it does not start: the boot-failure
				// screen below says so on the till and offers a retry.
				if cdErr := currencyDecimalsAtStart(ctx, database.DB, cfg); cdErr != nil {
					_ = database.Close()
					database = nil
					attemptErr = cdErr
				}
			}
		}

		progress.DatabaseWork(false)
		if attemptErr == nil {
			break
		}

		// A demo till fails closed (ADR-0113 §1.2): recovery mode's own
		// unauthenticated server would sit outside the demo middleware, and
		// the broker simply replaces a till that will not start.
		if cfg.Demo {
			return fmt.Errorf("boot failed in demo mode — refusing boot-failure recovery mode (ADR-0113): %w", attemptErr)
		}

		failure, recoverable := recovery.Classify(attemptErr)
		if !recoverable {
			return attemptErr
		}
		noteBootFailure(failure)
		raiseBootDiskProblem(attemptErr)
		result, recErr := recoveryServe(ctx, cfg, failure)
		if recErr != nil {
			return fmt.Errorf("boot-failure recovery mode: %w", recErr)
		}
		if result == recovery.Shutdown {
			// ctx was cancelled while recovery mode was serving (SIGTERM
			// etc.) — a clean shutdown, not a failure to report.
			return nil
		}
		// result == recovery.Retry: loop back and re-attempt.
		progress.DatabaseWork(true)
	}
	defer database.Close()
	if restoreApplied {
		rotateStockStreamAfterRestore(ctx, database.DB, log)
	}
	// ut-docs#6795: card payments the last run left pending need a manager.
	bootStartedAt := time.Now()
	markOrphanedTapAttempts(ctx, database.DB, bootStartedAt, log)

	// Public-demo start gate (ADR-0113 §1.2, ut-docs#2687): after the
	// database is open and migrated, before anything else touches it or
	// serves. Returned directly — outside the recovery loop above — so a
	// refusal is always a hard exit, never a recovery-mode server.
	if err := enforceDemoGate(ctx, cfg, database.DB); err != nil {
		return err
	}
	if cfg.Demo {
		log.Warnf("demo mode (ADR-0113): public try-the-till demo instance")
	}

	if applied, err := db.ApplyReplicaIdentity(database.DB, cfg.DBPath); err != nil {
		return err
	} else if applied {
		log.Infof("replica identity applied — this till is now part of the shop")
	}

	// ut-docs#5172: the LAN bearer lives under secrets/ (excluded from backup),
	// not in a settings row every DB backup would copy. After
	// ApplyReplicaIdentity (a fresh join writes the row, which this migrates)
	// and before anything reads settings or CheckRestoredInstall runs, so its
	// held check and its clear of sync.bearer both go through the file. A
	// failure keeps the row behaviour: sync must never break over this.
	if err := data.KeepSyncBearerOutOfDB(ctx, database.DB, paths.Data("secrets", "sync-bearer")); err != nil {
		log.Warnf("sync bearer stays in the database (ut-docs#5172): %v", err)
	}

	settingsStore := settings.NewStore(database.DB)

	// ut-docs#5157: a data folder restored onto another device (iCloud)
	// carries the old till's cloud identity. Detect it before anything reads
	// that identity: after ApplyPendingRestore/ApplyReplicaIdentity, before
	// LoadRuntimeConfig and enroll.Init (cfg still holds only the
	// environment's pins here). Outside Init so demo mode, which skips Init,
	// is covered too. Never blocks boot. The journal lookup keeps a restored
	// replica's sync.restored_since after the original's newest entry even if
	// the original's clock ran ahead (ut-docs#5185).
	// The number jump (ut-docs#5068) runs right after it, so a jump a detected
	// restore owes lands on this same boot (ut-docs#6294); nothing between
	// db.Open and here issues a receipt or Z number.
	bootRestoreChecks(ctx, cfg, database.DB, settingsStore, time.Now(), log)

	// Pinned LAN TLS (ADR-0114 §7, ut-docs#4092): once this till holds its
	// main till's pin, every replica → main till request goes over pinned
	// TLS. Read at request time, so a re-pairing or re-discovery applies to
	// the next request. During a key rotation the main till's announced
	// next pin is trusted too (ut-docs#4409).
	// Removed before the database closes.
	defer lantls.SetPeerSource(func(ctx context.Context) (lantls.PeerTarget, error) {
		var t lantls.PeerTarget
		var err error
		if t.PrimaryURL, _, err = settingsStore.Get(ctx, "sync.primary_url"); err != nil {
			return lantls.PeerTarget{}, err
		}
		if t.Pin, _, err = settingsStore.Get(ctx, discovery.PrimaryCertPinSettingKey); err != nil {
			return lantls.PeerTarget{}, err
		}
		if t.NextPin, _, err = settingsStore.Get(ctx, discovery.PrimaryCertNextPinSettingKey); err != nil {
			return lantls.PeerTarget{}, err
		}
		return t, nil
	})()

	if err := bootstrapPluginDirectories(); err != nil {
		return err
	}

	settingsStore.LoadRuntimeConfig(ctx, cfg)
	_ = settingsStore.SaveRuntimeConfig(ctx, cfg)

	// ut-docs#1728: one-time move of a never-chosen "utf8" printer charset
	// onto the code page this store's currency actually needs. Runs after
	// the two calls above so store.currency/store.locale are settled for
	// this boot. Best-effort — a settings fault must not stop the till
	// booting, and the pass retries on the next boot if it did not mark
	// itself done.
	if from, to, changed, err := settingsStore.AdoptDefaultPrinterCharset(ctx); err != nil {
		log.Errorf("adopt default printer charset: %v", err)
	} else if changed {
		log.Infof("printer charset %s -> %s: moved off the never-chosen utf8 default for this store's currency (ut-docs#1728)", from, to)
		// Audited like any other change to this setting — the operator sees
		// the Characters dropdown's value change, and the audit log has to
		// be able to say what changed it. Same "system" actor convention as
		// provision.go's own boot-time settings write. Best-effort: a
		// failed audit write must not stop the till booting.
		if err := data.NewPOSRepo(database.DB).InsertAudit(ctx, nil, "system", "settings", "printer.charset",
			"printer_settings_changed", map[string]any{
				"charset": to,
				"from":    from,
				"reason":  "default adopted for store currency/locale (ut-docs#1728)",
			}, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
			log.Errorf("audit printer charset adoption: %v", err)
		}
	}

	// ut-docs#3097: items created before #3087 may still have no SKU. After
	// ApplyReplicaIdentity above, so a till that just joined a shop is
	// already a replica here and is skipped. Best-effort, never fatal.
	backfillItemSKUsOnPrimary(ctx, database.DB, log)

	// ut-docs#5897: a till promoted before #5893 still advertises its former
	// main till's discovery id. Re-mint once, before the advertiser and the
	// HTTP server start. Best-effort, never fatal.
	repairInheritedDiscoveryIDOnPrimary(ctx, database.DB, log)

	// wg tracks the background goroutines this boot sequence starts —
	// directly (enroll/updates/alerts), via server.Start, or via pages.Init
	// (cloudsync, and since ut-docs#153 also StartSyncPush/StartSyncPull/
	// StartEODScheduler/StartAutoUpdateScheduler) — so Run can wait for them
	// to actually exit before its deferred database.Close() above runs.
	// Without this, "Run returned" didn't mean "nothing is still writing to
	// the data dir" (found 2026-07-30 via a mobile-shutdown CI flake).
	// deps.AsyncWork (pages.Init's second return value) is joined here too,
	// via its own drainBackgroundServices call below (ut-docs#513): it's a
	// SEPARATE WaitGroup tracking best-effort goroutines fired AFTER an HTTP
	// handler already responded — printReceiptAsync/printKitchenAsync
	// (ut-docs#425) and the invoice-issue print goroutine — which keep
	// touching Db/Settings on their own schedule and are never added to wg
	// itself (they aren't background *services* wg tracks, they're
	// per-request fire-and-forget work). Without draining it too, the same
	// "Run returned but something is still writing to the data dir" class of
	// bug wg's own comment above describes remains open for this second,
	// disconnected goroutine population.
	// The two goroutine classes that used to be exempt are covered too since
	// ut-docs#380: internal/plugins.Supervisor's monitorProcess goroutines are
	// joined by Supervisor.Shutdown itself (bounded by its ctx, called from
	// server.Start's wg-tracked graceful-shutdown goroutine, so waiting on wg
	// waits on it too). The wasm runtime's per-plugin event-channel drainers
	// are joined by pluginManager.Close — but NOT from that same server.Start
	// goroutine (ut-docs#503, a regression from #380/PR#268's original
	// wiring there): that goroutine fires on bgCtx.Done(), the SAME signal
	// that independently triggers every other service on this wg
	// (cloudsync's ticker included), and Close's ResetSubscribers() closes
	// the exact channels EventBus.publish sends on — publish releases its
	// lock before that send, so racing Close against a still-live publisher
	// is a real "send on closed channel" panic (reproduced directly against
	// that exact call path). pluginManager.Close is called below instead,
	// from THIS function's own deferred cleanup, strictly after
	// drainBackgroundServices — by then every wg member, including
	// server.Start's own shutdown goroutine and cloudsync's ticker, has
	// actually exited, not merely been asked to. (If drainBackgroundServices
	// itself times out, a wedged publisher can still be live when Close
	// runs and the panic window reopens on that doubly-degraded path — the
	// underlying fix belongs in EventBus.publish's lock-release-before-send
	// shape, not this sequencing.)
	//
	// bgCtx is independently cancellable from ctx: an early startup error
	// below (plugins.Init, marketplace.NewCatalogRepository, server.Start's
	// own listen failure) returns before the caller ever cancels ctx, and
	// without this, the background goroutines already started (e.g. enroll's
	// registration loop) would never be told to stop — drainBackgroundServices
	// would then always time out waiting on goroutines nothing signalled.
	// stopBg() is deferred so it (and the drain, and pluginManager.Close) run
	// on every return path, including early-return ones — pluginManager is
	// declared here (not with := at its assignment below) so this closure
	// can reference it before it exists yet; Close is nil-safe on both
	// *Manager and its *WasmRuntime field, so an early return before
	// plugins.Init assigns it is safe (Close is a METHOD with its own nil
	// receiver check, unlike a bare field access — verified by reading
	// Manager.Close/WasmRuntime.Close, not assumed).
	var wg sync.WaitGroup
	var pluginManager *plugins.Manager
	// deps is pages.Init's second return value, declared here (not := at its
	// assignment below) for the same reason as pluginManager above: this
	// closure references it before it exists yet. Init runs late in Run
	// (after enroll/plugins/marketplace setup) — an early return before that
	// point leaves deps nil, so the drain below is guarded rather than
	// unconditionally taking &deps.AsyncWork against a nil *common.Deps.
	var deps *common.Deps
	bgCtx, stopBg := context.WithCancel(ctx)
	defer func() {
		stopBg()
		drainBackgroundServices(&wg, log, backgroundDrainTimeout, "background services")
		if deps != nil {
			drainBackgroundServices(&deps.AsyncWork, log, asyncWorkDrainTimeout, "async print/kitchen/invoice work")
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), wasmCloseTimeout)
		defer cancel()
		pluginManager.Close(closeCtx)
	}()

	// ut-docs#5049: stop the server if the data folder is deleted or replaced
	// under it (an uninstaller, a tester) instead of serving from an unlinked
	// database while the data-dir lock guards nothing. Never fatal to build.
	var (
		fileLostMu  sync.Mutex
		fileLostErr error
	)
	if !strings.Contains(cfg.DBPath, ":memory:") {
		if fw, fwErr := db.NewFileWatch(cfg.DBPath); fwErr != nil {
			log.Warnf("data-folder watchdog not started: %v", fwErr)
		} else {
			wg.Add(1)
			go func() {
				defer logging.RecoverAndLog("app.fileWatch")
				defer wg.Done()
				fw.Run(bgCtx, db.DefaultFileWatchInterval, func(lost error) {
					log.Errorf("%v", lost)
					fileLostMu.Lock()
					fileLostErr = lost
					fileLostMu.Unlock()
					stopBg()
				})
			}()
		}
	}

	netaccess.StartService("cloud enrolment", func() { enroll.Init(bgCtx, cfg, settingsStore, &wg) })

	// ADR-0200 (ut-docs#6559): change events (plugin install/update/remove and
	// software-version changes) are recorded only while the registration
	// guards allow, and the version change is compared once per start. Both
	// are local; nothing here touches the network or blocks the start.
	data.SetChangeEventPolicy(enroll.ReportingPolicy(cfg))
	enroll.PublishNoticePending(ctx, settingsStore)
	if !cfg.Demo {
		noticeread.PublishPending(ctx, settingsStore) // ut-docs#7716: the quiet status-bar item (never in the demo)
		// ADR-0289: a terms change notice this till already holds (pulled
		// earlier, or carried by this build) shows from the first page.
		termsnotice.PublishFrom(func(k string) string { v, _, _ := settingsStore.Get(ctx, k); return v }, enroll.Effective(cfg).Marketplace.StoreID)
	}
	enroll.ReportVersionChange(ctx, cfg, settingsStore, data.NewChangeEventsRepo(database.DB).RecordVersionChangeNow)

	// The one line that makes a field report diagnosable (ut-docs#2720):
	// version, OS, data dir, pos.env used, cloud host, enrolment, role.
	startupInfo := pages.TillStartupInfo(ctx, cfg, settingsStore, envFileUsed)
	logging.RememberStartup(startupInfo)
	log.Infof("%s", startupInfo.Line())

	// Plugin-settings encryption key (ADR-0082, ut-docs#1739): register the
	// process-wide store BEFORE plugins.Init and pagesInit — the repository
	// seals/opens through secrets.Default() on every secret-setting write
	// and read, so it must exist before any plugin host call or settings
	// route can run. One closure for every role: it reads sync.primary_url /
	// sync.bearer at call time (the same setting RoleCheckFromSettings keys
	// on) and declines on a primary/standalone till, which then self-
	// generates; a replica fetches the primary's key once and persists it.
	// paths.Data("secrets", ...) — never cwd-relative (ADR-0003).
	secrets.SetDefault(secrets.NewKeyStore(pages.SecretsKeyFetcher(settingsStore, lantls.NewPeerClient(15*time.Second))))

	// ADR-0194: the App Store build ships the first-party payment plugins inside
	// the app. Register the lock verifier the wasm loader consults, then put
	// the verified bundle on disk (first install disabled) BEFORE plugins.Init
	// loads the rows. Best-effort: a refused bundle is logged, never fatal.
	bundled.Register()
	if _, err := bundled.Sync(ctx, database.DB); err != nil {
		log.Warnf("boot: bundled plugins: %v", err)
	}

	// ut-docs#7238: after an applied backup restore, bring each plugin's own
	// database to the schema its installed code expects (a plugin whose data
	// cannot be migrated is held as broken, data untouched). No marker, no
	// work; never stops the boot.
	plugins.MigrateDataAfterRestore(ctx, database.DB, db.PluginDataMigratePendingPath(cfg.DBPath))

	pluginManager, err = plugins.Init(ctx, cfg, database.DB)
	if err != nil {
		return err
	}

	// A nil catalogRepo also keeps server.Start's marketplace background
	// jobs (telemetry, revocation checks) from starting — so skipping it on
	// a demo till skips both.
	var catalogRepo *marketplace.CatalogRepository
	if cfg.Marketplace.EndpointURL != "" {
		netaccess.StartService("marketplace catalog, revocation and telemetry", func() {
			marketplaceClient := marketplace.NewClient(&cfg.Marketplace)
			catalogRepo, err = marketplace.NewCatalogRepository(marketplaceClient, paths.Plugins("cache"))
		})
		if err != nil {
			return err
		}
		if catalogRepo != nil {
			log.Infof("Marketplace catalog repository initialized (endpoint: %s)", cfg.Marketplace.EndpointURL)
			// ut-docs#7769: drop stale "not compatible" install rows of
			// cloud-hosted listings, from the cached catalogue only (never
			// fetches). Best-effort, never fatal.
			clearCloudHostedStatusAtBoot(ctx, database.DB, catalogRepo, cfg, log)
		}
	} else {
		log.Warnf("Marketplace not configured (UT_MARKETPLACE_ENDPOINT_URL not set)")
	}

	netaccess.StartService("self-update check", func() { updates.Start(bgCtx, &wg) })
	pihealth.Start(bgCtx, &wg) // local power-supply check only, no network
	// ut-docs#3200 (ADR-0131 §3): customers.phone_e164 for caller ID, on
	// every till, in the background; never fatal.
	startCustomerPhoneE164Backfill(bgCtx, &wg, database.DB, log)
	netaccess.StartService("alerts", func() { alerts.Start(bgCtx, cfg, database.DB, &wg) })

	// LAN till discovery (ADR-0033 part 1, ut-docs#264): advertise this
	// till over mDNS while — and only while — it's a primary. The role
	// check duplicates Deps.SyncPrimaryURL's one-line lookup rather than
	// waiting for pages.Init's *common.Deps to exist (Init runs after this
	// and needs mux routes registered before returning); both read the
	// exact same "sync.primary_url" setting. RoleCheckFromSettings (not an
	// inline closure here) so the rule itself has direct test coverage —
	// see internal/discovery's TestRoleCheckFromSettings_* tests.
	//
	// Gated with GateOnFirstBoot (ut-docs#1263): "sync.primary_url unset"
	// is also true of a till that has simply never been set up yet, so
	// without this a freshly wiped/flashed device starts advertising
	// itself as a join target within seconds of boot, before the human has
	// even opened the setup wizard. auth.NewService is cheap (just wraps
	// the db handle, no state) — constructing one here rather than waiting
	// for pages.Init's own copy is the same "don't block this on Init"
	// reasoning as the role check above.
	if err := releaseSeededKiosk(ctx, database.DB); err != nil {
		logging.L().Warnf("window mode: release the installer's kiosk: %v", err)
	}
	discoverySettings := data.NewSettingsRepo(database.DB)
	discoveryAuth := auth.NewService(database.DB)
	discoveryRoleCheck := discovery.GateOnFirstBoot(discovery.RoleCheckFromSettings(discoverySettings), discoveryAuth)
	// ut-docs#5058: a till replaced as main till never advertises again.
	discoveryRoleCheck = discovery.GateOnReplaced(discoveryRoleCheck, func(ctx context.Context) bool {
		_, replaced := enroll.ReplacedState(ctx, discoverySettings)
		return replaced
	})
	// ADR-0228 (ut-docs#7327): an Android till advertises only while its LAN
	// server setting is ON (marker and database value agree); desktop/Pi are
	// unchanged.
	//
	// The embedded Android shell (package mobile) opts in through the
	// environment, like UT_LAN_GATE; nothing else ever sets it, so desktop,
	// Pi and iOS keep exactly their previous behaviour.
	lanandroid.SetEnabled(os.Getenv("UT_ANDROID_LAN_RULES") == "1")
	if lanandroid.Enabled() {
		lanandroid.SetBoundOpen(listenIsAllInterfaces(cfg.ListenAddr))
		discoveryRoleCheck = discovery.GateOnLANServer(discoveryRoleCheck, lanandroid.EffectiveNow)
	}
	discoveryAdvertiser := discovery.NewAdvertiser(discoverySettings, discoveryRoleCheck, listenPort(cfg.ListenAddr))
	netaccess.StartService("mDNS advertising", func() { discoveryAdvertiser.Start(bgCtx, &wg) })

	supervisor := plugins.NewSupervisor(database.DB)
	// Wire the restart-time plugin-stop hook BEFORE pagesInit, not after
	// (ut-docs#1616 review finding): pagesInit starts
	// pages.StartAutoUpdateScheduler, an unattended background goroutine
	// that can call selfupdate.Apply() on its own timer, with no
	// happens-before edge to a SetBeforeRestart call made later — a real
	// (if narrow: 30s ticker vs. this startup window) data race on the
	// package-level beforeRestart var otherwise. Hoisting the wiring above
	// pagesInit means it's always set before anything that could call
	// Restart()/Apply() even exists yet. supervisor only needs database.DB,
	// already available here.
	procrestart.SetBeforeRestart(stopPluginsBeforeRestart(supervisor, log))
	selfupdate.SetBeforeRestart(stopPluginsBeforeRestart(supervisor, log))
	// ut-docs#2759: confirm an in-app update actually took over (clears its
	// pending marker), or raise the "restart pending" Problem if this build
	// is older than the one swapped in on disk.
	selfupdate.ReconcileAtStartup()

	mux, deps := pagesInit(ctx, bgCtx, cfg, pluginManager, database.DB, catalogRepo, &wg)

	// Re-proof on an unknown certificate (ADR-0114 §7, ut-docs#4410): a
	// pinned request that meets another certificate at the main till's
	// address asks the watch to prove it, with no bearer, before failing.
	// Removed before the database closes, like the peer source above.
	if deps != nil && deps.PrimaryWatch != nil {
		defer lantls.SetPeerReproof(deps.PrimaryWatch.Reproof)()
	}

	// Bearer rotation (ut-docs#5198): when the main till marks an answer as
	// due, this till swaps its sync bearer in the background. Removed before
	// the database closes, like the hooks above.
	if deps != nil {
		defer lantls.SetBearerRotate(pages.SyncBearerRotator(deps))()
		// ut-docs#5203: a main till restored from a backup older than the
		// last rotation is reached again with the previous bearer.
		defer lantls.SetBearerFallback(pages.SyncBearerFallback(deps))()
	}

	if err := supervisor.AutoStartPlugins(ctx); err != nil {
		log.Warnf("plugin auto-start failed: %v", err)
	}

	// ADR-0121 §4: ask plugins to take over their legacy core rows
	// (plugin.data.handover.ask), in the background, with retries (ut-docs#3157).
	plugins.StartHandoverRunner(bgCtx, database.DB, pluginManager.Wasm)

	// ut-docs#6653 (ADR-0136 Decision 9): return card payments the last run
	// captured but never turned into a sale, in the background, once the
	// plugin runtime can take a reversal.
	startPaymentLegReconcile(bgCtx, &wg, deps, bootStartedAt, log)

	// A revocation disables rows in the DB; ReloadPlugins makes the WASM
	// runtime drop them in the same pass (ut-docs#5653).
	var onRevoked func(context.Context) error
	if deps != nil {
		onRevoked = deps.ReloadPlugins
	}
	if lanandroid.Enabled() && !buildinfo.OnReaderApp() { // ADR-0235: no LAN role, no lock sync
		// ADR-0228 Decision 4: tell the Kotlin shell Go's LAN answer so it
		// holds (or releases) its locks; on every start, including the
		// in-process restart a flip causes. A missing shell is a no-op.
		lanandroid.SyncLanMode()
		log.Infof("lan access: %s", lanandroid.KeepAwakeDiagnosticsLine())
	}
	startErr := server.Start(bgCtx, cfg, mux, catalogRepo, database.DB, supervisor, onRevoked, &wg)
	fileLostMu.Lock()
	lost := fileLostErr
	fileLostMu.Unlock()
	if lost != nil {
		if startErr != nil {
			return fmt.Errorf("%w (server: %v)", lost, startErr)
		}
		return lost
	}
	return startErr
}

// pluginShutdowner is the minimal internal/plugins.Supervisor surface
// stopPluginsBeforeRestart needs — small enough that a test can fake it
// without a real Supervisor (ut-docs#1616 review finding: nothing tested
// that the wiring at the restart-hook seam was actually Supervisor.Shutdown,
// only that *some* hook fired).
type pluginShutdowner interface {
	Shutdown(ctx context.Context) error
}

// stopPluginsBeforeRestart returns the beforeRestart hook wired into both
// internal/procrestart and internal/selfupdate: a self-restart execs this
// process in place (same PID, fresh image) but does nothing to
// hardware-plugin child processes — they are not reparented, cancelled or
// signalled by an exec of their parent, so left alone they'd keep running
// unmanaged and the freshly restarted image's AutoStartPlugins could then
// spawn a second instance of the same plugin, contending for the same
// physical device (ut-docs#1616). ps.Shutdown already does exactly the
// right thing (stop every process, cancel its context, wait bounded) and is
// already well-tested; this just bounds how long a restart can be blocked
// by a wedged plugin. Note this is a hard stop (SIGKILL via context
// cancellation, same as Shutdown always does on ordinary app shutdown), not
// a graceful SIGTERM-then-wait — consistent with existing behavior, not a
// new failure mode, but a real one worth stating plainly rather than
// leaving implicit.
func stopPluginsBeforeRestart(ps pluginShutdowner, log *logging.Logger) func(context.Context) {
	return func(ctx context.Context) {
		stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := ps.Shutdown(stopCtx); err != nil {
			log.Warnf("stop hardware-plugin processes before restart: %v", err)
		}
	}
}

// backgroundDrainTimeout bounds how long Run waits for background goroutines
// to exit before giving up and closing the database anyway.
const backgroundDrainTimeout = 10 * time.Second

// asyncWorkDrainTimeout bounds how long Run waits for deps.AsyncWork's
// best-effort print/kitchen/invoice goroutines (ut-docs#513) before giving
// up and closing the database anyway. Deliberately its OWN, larger bound
// rather than reusing backgroundDrainTimeout: those goroutines use
// context.Background() internally (print_api.go's printAsyncTimeout, 15s,
// plus a further 5s failure-write context on top — see printReceiptAsync),
// specifically so a slow/unplugged printer's write deadline — not shutdown —
// governs how long a print attempt gets. A 10s drain bound could not even
// cover the printer-write attempt itself, let alone the failure-audit write
// after it, so the exact case this drain exists for (a printer that's slow
// rather than instantly failing) would still lose its audit row on shutdown.
const asyncWorkDrainTimeout = 20 * time.Second

// wasmCloseTimeout bounds pluginManager.Close's wait for the wasm runtime's
// event-channel drainer goroutines (ut-docs#380/#503). Close runs strictly
// AFTER drainBackgroundServices (see the long comment above for why), so
// this is additive on top of backgroundDrainTimeout, not contained inside
// it — a wedged drainer logs its own specific error rather than hanging
// shutdown forever, but does add its own bound's worth of time in that case.
const wasmCloseTimeout = 5 * time.Second

// drainBackgroundServices blocks until every goroutine registered on wg has
// exited, so the caller's subsequent database.Close() never races a
// straggler. Bounded: a service that ignores ctx cancellation must not hang
// shutdown forever — after timeout elapses this logs loudly and returns
// anyway, closing the database regardless (a wedged service is a bug to fix,
// not a reason to never shut down). timeout is a parameter (rather than using
// the backgroundDrainTimeout constant directly) so tests can exercise the
// timeout branch without a real 10-second wait. On timeout the internal
// wg.Wait() goroutine above is intentionally leaked — harmless (it only
// blocks on Wait, touching nothing) — and exits whenever the wedged service
// eventually does.
//
// label identifies which WaitGroup this call is draining in the timeout log
// line — Run.go joins two independent WaitGroups here (the background-
// services wg and Deps.AsyncWork, ut-docs#513), and a bare "background
// services still running" message on the second call would misname exactly
// the thing an operator needs to know when triaging a stuck shutdown.
func drainBackgroundServices(wg *sync.WaitGroup, log *logging.Logger, timeout time.Duration, label string) {
	done := make(chan struct{})
	go func() {
		defer logging.RecoverAndLog("app.drainWait")
		defer close(done)
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		log.Errorf("shutdown: %s still running %s after cancel — closing database anyway", label, timeout)
	}
}

// listenPort extracts the numeric port from cfg.ListenAddr (":8080" or
// "0.0.0.0:8080") for the mDNS advertiser's SRV record — best-effort only,
// falling back to config.Init's own default (8080) on any parse failure.
// Nothing built by ut-docs#264 actually consumes this port yet (selecting a
// discovered primary to join is #185's job); the TXT record's name/id/v
// fields are what matters for this card.
func listenPort(addr string) int {
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return 8080
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 {
		return 8080
	}
	return port
}

// listenIsAllInterfaces reports whether addr binds every IPv4 interface
// (0.0.0.0, or an empty host), as opposed to loopback or one address.
func listenIsAllInterfaces(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	return host == "" || host == "0.0.0.0"
}

// bootstrapPluginDirectories creates required plugin cache directories
// as specified in 009-cloud-marketplace feature (T002)
func bootstrapPluginDirectories() error {
	dirs := []string{
		paths.Plugins("cache"),
		paths.Plugins("tmp"),
	}

	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}

	return nil
}

// bootIdentityLine is the first till.log line of a boot: version, program
// path and data directory (ut-docs#7911). Paths only, no secrets.
func bootIdentityLine(version, exe, dataDir string) string {
	if exe == "" {
		exe = "unknown"
	}
	return fmt.Sprintf("unitill-pos starting: version=%s exe=%s data_dir=%s", version, exe, dataDir)
}
