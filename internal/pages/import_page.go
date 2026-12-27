package pages

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/catimport"
	"github.com/universaltill/universal-till/catimport/catalogrules"
	"github.com/universaltill/universal-till/internal/catalogtypes"
	tillimport "github.com/universaltill/universal-till/internal/catimport"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/diagnostics"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/imaging"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/taxrate"
)

// asciiFoldLower folds only ASCII 'A'-'Z' to lowercase, matching SQLite's
// `COLLATE NOCASE` exactly (NOCASE folds ASCII only, unlike Go's
// Unicode-aware strings.ToLower). Used to build cache keys that must agree
// with a NOCASE DB lookup on which distinct values are "the same" — see
// ensureCategoryCached below.
func asciiFoldLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

// Catalog import (docs: architecture/catalog-import.md, G22a): upload a
// Loyverse/Square/generic CSV export → preview → import. Preview writes
// nothing; import is idempotent (existing barcode/SKU rows are skipped).
func registerImport(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewCatalogRepo(d.Db)
	posRepo := data.NewPOSRepo(d.Db)
	settingsRepo := data.NewSettingsRepo(d.Db)
	registerImportFromSystem(mux, d)
	registerImportFromFile(mux, d)
	registerImportPhotos(mux, d)

	registerJoinSyncPoll(mux, d)

	mux.HandleFunc("GET /import", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "import_export") {
			// ut-docs#2095 (independent review, F3): from inside the /items
			// shell this route is now also reached as an htmx fragment
			// request (the Import dialog's hx-get) -- a same-origin redirect
			// is followed transparently by htmx AND preserves the
			// HX-Request header across the hop, so the old unconditional
			// redirect made a permission-denied cashier's tap resolve to
			// GET /catalog's own fragment response (content + rail OOB
			// swap) swapped straight into #import-modal: the ENTIRE Catalog
			// page, rail button and all, floating inside the dialog,
			// including a second nested #import-modal (measured: 86KB
			// swapped in, duplicate ids throughout, tapping the nested
			// Import button recurses). A real error response here is caught
			// by the button's own event.detail.successful guard
			// (catalog.html) instead. httpx.RenderError, not
			// common.LocalizedError (guard-page-http-error.sh: this IS a
			// page-route GET handler, unlike every other import_export
			// check in this file which guards a POST/API endpoint) --
			// same helper GET /catalog/tax-codes already uses for its own
			// page-route permission check (tax_codes_page.go). The
			// standalone (non-fragment) case is UNCHANGED: direct/bare
			// GET /import still redirects to /catalog, exactly as before
			// this card.
			if httpx.IsFragmentSwap(w, r) {
				httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
				return
			}
			http.Redirect(w, r, "/catalog", http.StatusSeeOther)
			return
		}
		// ut-docs#2095: inside the /items shell this page is a closable
		// dialog (see InItemsShell below).
		inItemsShell := httpx.IsFragmentSwap(w, r)
		// ut-docs#3709: the setup wizard lands here with ?welcome=1 — the
		// three ways to start (import a file, load sample data, skip). Only
		// on the standalone page: the /items Import dialog is reached from a
		// catalog the operator is already working in.
		welcome := r.URL.Query().Get("welcome") == "1" && !inItemsShell
		// ut-docs#5098: a till that joined a shop with products never shows
		// the empty-shop welcome. Products here: the sale screen. Still
		// pulling: the "Syncing your shop" state (never a blocker).
		joinSyncing := false
		if welcome && r.URL.Query().Get("syncing") == "1" {
			switch joinSyncStep(r.Context(), d) {
			case joinSyncHasProducts:
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			case joinSyncWaiting:
				joinSyncing = true
			}
		}
		// The Sample data card (load / already loaded) renders in both
		// modes — inside the /items dialog it is how a shop that skipped
		// the welcome finds sample data later; its result's "Go to catalog"
		// link is a full navigation to /items, which reloads the catalog
		// list behind the dialog. A count read failure just hides the card
		// (logged); the import itself never depends on it.
		sampleCount, sampleLoaded, sampleErr := sampleDataState(r.Context(), d.Db)
		if sampleErr != nil {
			logging.L().Errorf("import page: count sample data: %v", sampleErr)
		}
		// ut-docs#4431: the installed API importers ("From another till
		// system"). A read failure hides the section (logged); the file
		// import never depends on it.
		systemImporters, systemErr := importSystemEntries(r.Context(), d, httpx.RequestLocale(r))
		if systemErr != nil {
			logging.L().Errorf("import page: list API importers: %v", systemErr)
		}
		photosMode := r.URL.Query().Get("mode") == "photos"
		importData := map[string]any{
			"showSystemCard":   systemErr == nil,
			"systemImporters":  systemImporters,
			"canManagePlugins": canPerform(d, r, "plugin_management"),
			"title":            httpx.T(httpx.RequestLocale(r), "page.title.import"),
			"theme":            d.ResolvedTheme(r),
			"menuItems":        d.MenuSnapshot(),
			"welcome":          welcome,
			// ADR-0172 §5: the setup landing shows the automatic tax install.
			"taxAutoInstall": taxAutoInstallWelcomeChip(r, d, welcome),
			// ut-docs#5070: a replacement till restores its backup instead
			// (Settings → Backups → Restore from a file, manager only).
			"canRestoreBackup": canPerform(d, r, "data_management"),
			// ADR-0166 §5: the pair-first wizard lands here with the first
			// pull running; a status chip, never a modal.
			// ut-docs#5098: the join's first pull is still running and the
			// catalogue is empty so far: only the syncing state shows.
			"joinSyncing": joinSyncing,
			// The wizard's pairing did not complete: a visible note, never
			// a claim that the shop is syncing.
			"cloudPairFailed": welcome && r.URL.Query().Get("pairfail") == "1",
			// ut-docs#6527: bulk photo import card (catalog managers, main till).
			// The card lives in its own view (?mode=photos) so the default
			// page keeps exactly one file input (ut-docs#6527).
			"showPhotosCard":  photosMode && canPerform(d, r, "catalog_management"),
			"showPhotosLink":  !photosMode && canPerform(d, r, "catalog_management"),
			"photosOnReplica": d.SyncPrimaryURL(r.Context()) != "",
			"showSampleCard":  sampleErr == nil,
			"sampleItemCount": sampleCount,
			"sampleLoaded":    sampleLoaded,
			// ut-docs#3709 review S2: a satellite till cannot load sample
			// data (POST /api/import/sample-data refuses it) — the card
			// says to use the main till instead of offering the button.
			"sampleOnReplica": d.SyncPrimaryURL(r.Context()) != "",
			// ut-docs#2095: /import is NOT an /items rail section (unlike
			// /catalog, /modifiers, /catalog/option-sets, ut-docs#2090) --
			// Catalog's Import button opens it as a closable dialog overlay
			// (#import-modal) floating above the /items shell instead of
			// swapping #items-panel. InItemsShell here means "am I being
			// rendered inside that dialog", not "am I the shell's own panel
			// content" -- so on an htmx fragment request, render just the
			// content block and do NOT also OOB-swap the rail: the rail
			// sits behind the dialog, unchanged, for the whole time the
			// dialog is open.
			"InItemsShell": inItemsShell,
		}
		if inItemsShell {
			httpx.RenderContentFragment("ui/pages/import.html", importData)(w, r)
			return
		}
		httpx.Render("ui/pages/import.html", importData)(w, r)
	})

	// ut-docs#3709: the import page's "Load sample data" button (it used to
	// be a setup-wizard checkbox). Same import_export gate as the importer
	// itself; idempotent — once the whole sample set exists it reports that
	// and seeds nothing (the seed SQL is INSERT OR IGNORE anyway). The
	// check + seed + audit run under sampleDataMu so two concurrent taps
	// cannot both seed and both audit. Returns an htmx fragment for
	// #sample-data-msg.
	mux.HandleFunc("POST /api/import/sample-data", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "import_export") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		locale := httpx.ResolveLocale(w, r)
		T := httpx.FuncsFor(locale)["T"].(func(string) string)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// ut-docs#3709 review S2: sample items, customers and promotions
		// are shop-wide rows a satellite pulls from the main till
		// (sync_admin_repo.go's adminTables), so loading them here would be
		// reverted by the next admin pull — same gate, same 409 + rendered
		// notice as POST /api/import's commit (text/html, so app.js's
		// force-swap shows it in #sample-data-msg).
		if d.SyncPrimaryURL(r.Context()) != "" {
			w.WriteHeader(http.StatusConflict)
			httpx.RenderNotice(w, locale, "error", "import.error.replica_use_primary")
			return
		}
		sampleDataMu.Lock()
		defer sampleDataMu.Unlock()
		_, loaded, err := sampleDataState(r.Context(), d.Db)
		if err != nil {
			logging.L().Errorf("import sample data: count sample data: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			writeSampleDataError(w, T)
			return
		}
		if sampleDataAfterCountSync != nil {
			sampleDataAfterCountSync()
		}
		if loaded {
			writeSampleDataResult(w, T, "data-sample-already", T("import.sample.already_loaded"))
			return
		}
		if err := loadSampleData(r.Context(), d.Db); err != nil {
			logging.L().Errorf("import sample data: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			writeSampleDataError(w, T)
			return
		}
		after, _ := data.NewDemoSeedRepo(d.Db).SampleItemCount(r.Context())
		if err := posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "demo_data", "-", "sample_data_loaded",
			map[string]any{"items": after}, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
			logging.L().Errorf("import sample data: audit: %v", err)
		}
		writeSampleDataResult(w, T, "data-sample-loaded", fmt.Sprintf(T("import.sample.success"), after))
	})

	mux.HandleFunc("GET /api/catalog/export", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "import_export") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		rows, err := repo.ExportRows(r.Context())
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "import.export_save_failed", "import_export", err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition",
			`attachment; filename="catalog-`+time.Now().UTC().Format("2006-01-02")+`.csv"`)
		writeCatalogCSV(w, rows, httpx.ActiveCurrency().Decimals)
		_ = posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "catalog", "-", "export",
			map[string]any{"rows": len(rows)}, time.Now().UTC().Format(time.RFC3339), "")
	})

	// Save-to-Downloads: the direct download above relies on the browser
	// handling a Content-Disposition attachment, which the desktop WebView does
	// NOT — the link silently did nothing there. This POST writes the CSV into
	// the user's Downloads folder (htmx, works in the app and in a browser).
	//
	// Android does NOT use this endpoint (ut-docs#1258): os.UserHomeDir()
	// resolves to the app's private sandboxed data directory there (if it
	// resolves at all), which is invisible to the user in any file manager —
	// a raw os.Create has nowhere meaningful to write on that OS. catalog.html
	// branches on window.AndroidKiosk (the same presence-check idiom
	// settings.html's exitLockdown() call uses) and instead navigates to the
	// GET /api/catalog/export download above, which the native shell's
	// WebView.DownloadListener (MainActivity.kt) hands to Android's own
	// DownloadManager — the OS-supported way into the shared Downloads
	// collection. This handler stays desktop/Pi-only.
	//
	// Every failure branch below used to collapse into the one generic
	// "import.export_save_failed" notice with no server-side detail at all —
	// undiagnosable from logs alone. Each now logs which step failed before
	// showing the operator the same generic message (ut-docs#1258 AC).
	mux.HandleFunc("POST /api/catalog/export-save", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !canPerform(d, r, "import_export") {
			httpx.RenderNotice(w, locale, "error", "settings.enrol.forbidden")
			return
		}
		rows, err := repo.ExportRows(r.Context())
		if err != nil {
			httpx.RenderNotice(w, locale, "error", "import.export_save_failed")
			return
		}
		home, herr := os.UserHomeDir()
		if herr != nil {
			logging.L().Errorf("catalog export-save: os.UserHomeDir: %v", herr)
			httpx.RenderNotice(w, locale, "error", "import.export_save_failed")
			return
		}
		dstDir := filepath.Join(home, "Downloads")
		if mkErr := os.MkdirAll(dstDir, 0o755); mkErr != nil {
			logging.L().Errorf("catalog export-save: os.MkdirAll(%s): %v", dstDir, mkErr)
			httpx.RenderNotice(w, locale, "error", "import.export_save_failed")
			return
		}
		dst := filepath.Join(dstDir, "catalog-"+time.Now().UTC().Format("2006-01-02")+".csv")
		f, ferr := os.Create(dst)
		if ferr != nil {
			logging.L().Errorf("catalog export-save: os.Create(%s): %v", dst, ferr)
			httpx.RenderNotice(w, locale, "error", "import.export_save_failed")
			return
		}
		writeCatalogCSV(f, rows, httpx.ActiveCurrency().Decimals)
		_ = f.Close()
		_ = posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "catalog", "-", "export",
			map[string]any{"rows": len(rows), "dest": dst}, time.Now().UTC().Format(time.RFC3339), "")
		httpx.RenderNotice(w, locale, "success", "settings.backup.saved_to", "<code>"+dst+"</code>")
	})

	mux.HandleFunc("POST /api/import", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "import_export") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		if err := r.ParseMultipartForm(20 << 20); err != nil {
			common.LocalizedError(w, r, http.StatusBadRequest, "common.error.invalid_upload")
			return
		}
		commit := r.FormValue("commit") == "1"
		// Resolved up front (ut-docs#303, hoisted earlier still by
		// ut-docs#1696 so the replica gate right below can render a real
		// notice instead of a plain-text body): every row status below is
		// a locale key, not English prose, so T needs to be live before
		// the preview loop builds the first one, and before the Parse
		// error below (the first thing an operator sees on a wrong-format
		// file).
		locale := httpx.ResolveLocale(w, r)
		funcs := httpx.FuncsFor(locale)
		T := funcs["T"].(func(string) string)
		// ut-docs#1696: items/item_barcodes are synced shop-wide via
		// sync_admin_repo.go's adminTables (same invariant ut-docs#1590/
		// #1667/#1689 gate elsewhere), so a bulk import committed on a
		// satellite till would have every row it created/attached silently
		// reverted on the next admin pull — hundreds of rows at once,
		// larger blast radius than any single-item edit. Refuse up front,
		// before touching the multipart body/staged upload. Preview
		// (commit=0) writes nothing and stays
		// unblocked, same as every other page's requirePrimary gate only
		// covering mutation routes, not reads.
		//
		// A plain common.LocalizedError (text/plain) would be swallowed
		// here: app.js's htmx:beforeSwap force-swap (ut-docs#916) only
		// force-swaps a text/html body, and this page has no #pos-alert
		// equivalent for htmx:responseError/showAlert to fall back into
		// (that element only exists on the sale screen) — the operator
		// would press Import and see literally nothing happen. Render an
		// HTML notice fragment instead, same shape POST /api/catalog/
		// export-save already uses a few lines up, so app.js's own
		// force-swap picks it up into #import-result.
		if commit && d.SyncPrimaryURL(r.Context()) != "" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusConflict)
			httpx.RenderNotice(w, locale, "error", "import.error.replica_use_primary")
			return
		}
		stagedID := strings.TrimSpace(r.FormValue("staged_id"))

		// Which bytes does this request act on? (ut-docs#601)
		//  - Commit carrying a staged_id: the byte-identical copy staged at
		//    preview time — never a fresh upload. The per-row override
		//    fields refer to row indexes that are only stable against the
		//    exact bytes the operator actually previewed.
		//  - Everything else (preview, or a never-previewed direct commit):
		//    the uploaded file, exactly as before this card.
		var file multipart.File
		var fileSize int64
		usingStaged := false
		// preserveStaged: set while a staged commit is inside the currency-
		// confirm gate (ut-docs#970, below) — EVERY early return in that
		// section (the confirm prompt, a rejected currency code, a re-parse
		// or settings-write failure) must hand the staged copy BACK to the
		// registry instead of consuming it, so a subsequent legitimate
		// resubmit re-reads the same copy and the operator's problem-grid
		// overrides still apply (ut-docs#601 review, F5: originally only the
		// prompt's own return preserved it). Every other way a staged commit
		// finishes — passing the gate and committing, or failing before the
		// gate — consumes the copy; an abandoned preserved copy is reclaimed
		// by the registry's TTL prune.
		preserveStaged := false
		if commit && stagedID != "" {
			path, ok := takeStagedCatalogUpload(stagedID)
			if !ok {
				// Expired/unknown: refuse rather than silently falling back
				// to the re-sent upload — that would commit WITHOUT the
				// operator's corrections while looking like it applied them.
				http.Error(w, T("import.error.stage_expired"), http.StatusBadRequest)
				return
			}
			f, oerr := os.Open(path)
			if oerr != nil {
				log.Printf("[import] open staged upload: %v", oerr)
				_ = os.Remove(path)
				http.Error(w, T("import.error.stage_expired"), http.StatusInternalServerError)
				return
			}
			// This commit consumes the staged copy — success or failure,
			// it is removed once the request finishes (design point 4) —
			// UNLESS it detoured to the currency-confirm prompt, in which
			// case the copy goes back to the registry for the confirmed
			// resubmit (preserveStaged above).
			defer func() {
				_ = f.Close()
				if preserveStaged {
					restageCatalogUpload(stagedID, path)
				} else {
					_ = os.Remove(path)
				}
			}()
			fi, serr := f.Stat()
			if serr != nil {
				log.Printf("[import] stat staged upload: %v", serr)
				http.Error(w, T("import.error.invalid_file"), http.StatusInternalServerError)
				return
			}
			file, fileSize, usingStaged = f, fi.Size(), true
		} else {
			f, header, ferr := r.FormFile("file")
			if ferr != nil {
				http.Error(w, "csv file required", http.StatusBadRequest)
				return
			}
			defer f.Close()
			file, fileSize = f, header.Size
			// ADR-0164 §2 (ut-docs#4526): a fresh upload an installed
			// file-rows entry claims (its extension and header row) is
			// that plugin's to read — unless the operator chose the
			// standard importer. Its preview and commit run through the
			// plugin and catsync (import_file_rows.go); a staged commit
			// (staged_id) is always the standard importer's own copy.
			if !useStandardImporter(r) {
				if entry, ok := claimingFileRowsEntry(r.Context(), d, header.Filename, f, header.Size); ok {
					importPageFileRows(w, r, d, entry, f, header.Filename, header.Size, commit)
					return
				}
			}
		}
		var err error

		// ut-docs#1510: a staged commit is already single-use (the
		// takeStagedCatalogUpload above hands the copy to exactly one
		// caller), but a DIRECT commit — "Import" pressed without ever
		// previewing — has no staged_id for two requests to race over. A
		// double-tap there is two independent requests carrying the same
		// bytes; reserve this exact content before touching the DB, so the
		// second request is rejected instead of both inserting rows an
		// operator would then see duplicated (worst for a row with neither
		// barcode nor SKU, which no UNIQUE constraint catches either).
		if commit {
			hash, herr := hashImportUpload(file)
			if herr != nil {
				log.Printf("[import] hash upload for commit lock: %v", herr)
				http.Error(w, T("import.error.invalid_file"), http.StatusInternalServerError)
				return
			}
			if !reserveImportCommit(hash) {
				http.Error(w, T("import.error.already_in_progress"), http.StatusConflict)
				return
			}
			defer releaseImportCommit(hash)
			if importCommitReserveSync != nil {
				importCommitReserveSync()
			}
		}

		// Format auto-detection (ut-docs#511, extended ut-docs#1837 for
		// .xlsx): sniff the ZIP local-file-header magic first — a speedy
		// kasse / pepperm cashbox .bkp AND an .xlsx workbook are BOTH
		// plain ZIP containers with the identical magic bytes, so a
		// second, content-based check (LooksLikeXLSXZip — does it open as
		// a workbook with at least one sheet) decides between them;
		// anything ZIP-shaped that is neither falls through to ParseBkp
		// below exactly as before this card, which already reports
		// ErrBkpMissingFiles → "bkp_unrecognised" for an unrecognised
		// ZIP. A legacy binary .xls is a different, OLE2-signed container
		// entirely (not a ZIP at all) — sniffed separately so it gets its
		// own specific "save as .xlsx or CSV" message (AC6) instead of
		// silently falling through to the generic invalid_file one. No
		// separate page/route; the operator just uploads any of the four.
		isZip, sniffErr := sniffZipUpload(file)
		if sniffErr != nil {
			log.Printf("[import] sniff upload: %v", sniffErr)
			http.Error(w, T("import.error.invalid_file"), http.StatusBadRequest)
			return
		}
		isBkp, isXLSX := false, false
		if isZip {
			// LooksLikeXLSXZip reads via io.ReaderAt only (excelize needs
			// random access to the ZIP central directory), so it never
			// moves file's own Seek position — still at 0 here from
			// sniffZipUpload's own reset above, exactly what ParseBkp/
			// ParseXLSX below expect to start reading from.
			isXLSX = catimport.LooksLikeXLSXZip(file, fileSize)
			isBkp = !isXLSX
		} else {
			isLegacyXLS, lerr := sniffLegacyXLSUpload(file)
			if lerr != nil {
				log.Printf("[import] sniff upload: %v", lerr)
				http.Error(w, T("import.error.invalid_file"), http.StatusBadRequest)
				return
			}
			if isLegacyXLS {
				http.Error(w, T("import.error.xlsx_legacy_unsupported"), http.StatusBadRequest)
				return
			}
		}

		// Same shared registry matcher AddBarcode/the scan path use (ADR-0059
		// Decision §3, ut-docs#936) — never brick an upload on a settings
		// read failure, same rule as AddBarcode: EnabledBarcodeSymbologies
		// already returns the compatibility-preserving default set alongside
		// any error. Fetched once, above the format branch, so both parsers
		// and every re-parse below (currency switch, barcode opt-in) share
		// the same read.
		enabledIDs, symErr := settingsRepo.EnabledBarcodeSymbologies(r.Context())
		if symErr != nil {
			log.Printf("[import] enabled symbologies unavailable, using defaults: %v", symErr)
		}
		// ut-docs#1224: the operator's per-import opt-in to derive a barcode
		// from each item's own number, offered as an inline checkbox on the
		// preview (see barcodelessCatalog/the preview render below) when the
		// source carries no barcodes of its own. An unchecked checkbox sends
		// no field at all, so "never previewed," "previewed but not shown
		// the checkbox," and "shown but left unticked" all read the same
		// way here: false, same as the field simply not existing before
		// this card — never a gate, never a second round-trip.
		useItemNumbersAsBarcodes := r.FormValue("use_item_numbers_as_barcodes") == "1"
		// ut-docs#1356: on the FIRST render of this checkbox for THIS import
		// — never a re-preview, never a commit — pre-tick it from the shop's
		// own default (CatalogImportBarcodeFromSKUDefaultKey, settings page)
		// instead of always starting unticked. "First render" is judged the
		// same way the rest of this handler already distinguishes a fresh
		// upload from a round-trip: no incoming staged_id at all (a re-
		// preview/currency-confirm resubmit always carries the PREVIOUS
		// preview's hidden staged_id field, forged by stagedFormID below —
		// see its own comment) and not a commit (a direct, never-previewed
		// commit must behave exactly as before this card, matching
		// TestImport_BarcodelessCatalog_DirectCommit_NoGate). This can only ever ADD a tick to what the raw form value already
		// computed above — it never clears one an explicit submission set,
		// and it plays no part at all in a commit that already has its own
		// real field to read (a ticked-and-resubmitted preview, or a bare
		// commit, both read their own r.FormValue untouched by this block).
		if !useItemNumbersAsBarcodes && !commit && stagedID == "" {
			if def, found, derr := settingsRepo.Get(r.Context(), data.CatalogImportBarcodeFromSKUDefaultKey); derr == nil && found && def == "1" {
				useItemNumbersAsBarcodes = true
			}
		}

		var res catimport.Result
		switch {
		case isBkp:
			res, err = tillimport.ParseBkp(file, fileSize, httpx.ActiveCurrency().Decimals, enabledIDs, useItemNumbersAsBarcodes)
		case isXLSX:
			res, err = catimport.ParseXLSX(file, fileSize, httpx.ActiveCurrency().Decimals, enabledIDs, useItemNumbersAsBarcodes)
		default:
			res, err = catimport.Parse(file, httpx.ActiveCurrency().Decimals, enabledIDs, useItemNumbersAsBarcodes)
		}
		if err != nil {
			switch {
			case errors.Is(err, catimport.ErrNoNameColumn):
				http.Error(w, T("import.error.no_name_column"), http.StatusBadRequest)
				return
			case errors.Is(err, catimport.ErrXLSXMergedCells):
				http.Error(w, T("import.error.xlsx_merged_cells"), http.StatusBadRequest)
				return
			case errors.Is(err, catimport.ErrXLSXShopifyUnsupported):
				http.Error(w, T("import.error.xlsx_shopify_unsupported"), http.StatusBadRequest) // core-neutral:allow grandfathered Shopify CSV dialect message (#2850 class a)
				return
			case errors.Is(err, tillimport.ErrBkpMissingFiles), errors.Is(err, tillimport.ErrBkpInvalidMeta), errors.Is(err, tillimport.ErrBkpTooLarge):
				// The upload looked like a ZIP but isn't a recognisable
				// .bkp backup — log the real detail, never raw text on the
				// operator's screen (ut-docs#303's rule, same as below).
				log.Printf("[import] bkp parse: %v", err)
				http.Error(w, T("import.error.bkp_unrecognised"), http.StatusBadRequest)
				return
			case errors.Is(err, tillimport.ErrBkpChecksumMismatch):
				log.Printf("[import] bkp parse: %v", err)
				http.Error(w, T("import.error.bkp_checksum_failed"), http.StatusBadRequest)
				return
			}
			// A rarer, lower-level parse failure (malformed CSV row,
			// unreadable header, corrupt zip entry) — same rule as
			// everywhere else in this handler: log the real detail, never
			// put raw Go/csv/zip error text on the operator's screen
			// (ut-docs#303).
			log.Printf("[import] parse: %v", err)
			http.Error(w, T("import.error.invalid_file"), http.StatusBadRequest)
			return
		}

		// ut-docs#970: a fresh till defaults to GBP with nothing recording
		// whether an operator ever actually chose that — so a catalogue
		// import (e.g. a German backup) can silently price every row under
		// a currency nobody confirmed. Gate the WRITE, not the parse/preview
		// (preview writes nothing, so it's never gated — see the warning
		// line below instead).
		// ut-docs#970 review (F11): defaults to unconfirmed, not confirmed —
		// a Settings.Get error must fail SAFE (prompt) for a money-labelling
		// gate, not silently let the commit through under an unverified
		// currency because the read happened to fail.
		currencyConfirmed := false
		justConfirmedCurrency := false // this request is the one that supplied confirm_currency, for the audit log
		if confirmedVal, _, cerr := d.Settings.Get(r.Context(), common.KeyCurrencyConfirmed); cerr != nil {
			log.Printf("[import] read currency confirmed flag: %v", cerr)
		} else {
			currencyConfirmed = confirmedVal == "true"
		}
		if commit && !currencyConfirmed {
			// EVERY early return inside this gated section — the confirm
			// prompt below, an unknown confirm_currency code, a seek/re-parse
			// failure, a settings write failure — leaves the operator with a
			// legitimate resubmit still ahead of them, so on the staged path
			// ALL of them must hand the staged copy back rather than destroy
			// it with the operator's corrections inside (ut-docs#601 review
			// F5: originally only the first return preserved it). Cleared
			// again only when the gate is actually passed, at the end of this
			// block: from there the commit proceeds and consumes the copy. An
			// abandoned copy is reclaimed by the registry's TTL prune.
			if usingStaged {
				preserveStaged = true
			}
			confirmCode := strings.ToUpper(strings.TrimSpace(r.FormValue("confirm_currency")))
			if confirmCode == "" {
				// First attempt to commit with an unconfirmed currency:
				// write nothing, ask instead. The prompt must re-emit the
				// staged_id and the operator's submitted override fields —
				// the originals lived inside the #import-result div this
				// prompt is about to replace, so without re-emission the
				// confirmed resubmit would silently commit WITHOUT the
				// operator's corrections (ut-docs#601 review).
				renderImportCurrencyConfirm(w, T, stagedID, r.MultipartForm.Value)
				return
			}
			// ut-docs#970 review (F1, blocker): CurrencyByCode(v).Code == v
			// is ALWAYS true for an already-uppercased/trimmed v — it's a
			// permissive lookup with a "fabricate a plausible CurrencyInfo"
			// fallback, not a membership check, so this "validation" never
			// actually rejected anything. Confirmed live: POST'ing
			// confirm_currency=XYZ switched the till to a currency that
			// isn't in the registry at all and marked it confirmed — the
			// exact "money labelled as the wrong currency" class this card
			// exists to fix, reopened through the fix's own confirm step.
			if !httpx.IsKnownCurrency(confirmCode) {
				http.Error(w, T("import.error.invalid_currency"), http.StatusBadRequest)
				return
			}
			chosen := httpx.CurrencyByCode(confirmCode)
			active := httpx.ActiveCurrency()
			if chosen.Code != active.Code {
				// The operator says the file is in a different currency
				// than the till's (unconfirmed) default — switch the till
				// to it AND re-parse the original upload under the new
				// decimal count. Decimals vary per currency (GBP=2, IRT=0,
				// ...); committing the already-parsed rows unchanged would
				// silently keep the WRONG minor-unit amounts even though
				// the currency label was fixed.
				if _, serr := file.Seek(0, io.SeekStart); serr != nil {
					log.Printf("[import] seek upload for re-parse: %v", serr)
					http.Error(w, T("import.error.invalid_file"), http.StatusInternalServerError)
					return
				}
				switch {
				case isBkp:
					res, err = tillimport.ParseBkp(file, fileSize, chosen.Decimals, enabledIDs, useItemNumbersAsBarcodes)
				case isXLSX:
					res, err = catimport.ParseXLSX(file, fileSize, chosen.Decimals, enabledIDs, useItemNumbersAsBarcodes)
				default:
					res, err = catimport.Parse(file, chosen.Decimals, enabledIDs, useItemNumbersAsBarcodes)
				}
				if err != nil {
					log.Printf("[import] re-parse under confirmed currency %s: %v", chosen.Code, err)
					http.Error(w, T("import.error.invalid_file"), http.StatusBadRequest)
					return
				}
				base := d.CurrentState()
				st := base
				fromCurrency := active.Code
				st.Currency = chosen.Code
				// ut-docs#2979: the switch and its confirmation are one
				// write -- one batch through the main till on a till that
				// follows one (unreachable today: the commit is refused on
				// such a till above, ut-docs#1696), nothing local on a
				// refusal. The live state follows only a successful save.
				if serr := saveStateThrough(r.Context(), d, importCurrencyActor(r), base, st,
					map[string]string{common.KeyCurrencyConfirmed: "true"}); serr != nil {
					respondImportCurrencySaveError(w, r, T, serr)
					return
				}
				d.SetState(st)
				// ut-docs#970 review (F4): this is the same destructive-ish
				// switch /api/settings/save's currency card performs — that
				// path audits it (settingsAudit, "setting_upserted");
				// switching from here must too, and must name what it
				// switched FROM (the combined import-commit audit below only
				// ever records the final currency, never the change).
				if aerr := posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "settings", common.KeyCurrency,
					"currency_switched_by_import", map[string]any{"from": fromCurrency, "to": chosen.Code},
					time.Now().UTC().Format(time.RFC3339), ""); aerr != nil {
					log.Printf("[import] audit currency switch: %v", aerr)
				}
				common.InitCurrencyFromState(st)
				markCurrencyChosen(r.Context(), d.Settings, st.Currency)
			}
			// Same currency: only the confirmation is written (through the
			// main till on a till that follows one, as above). On a main
			// till it is also written after a switch, strictly, as before
			// ut-docs#2979 (saveStateThrough writes its extra keys
			// best-effort there).
			if chosen.Code == active.Code || !tillFollowsMain(r.Context(), d) {
				if serr := saveShopSettings(r.Context(), d, importCurrencyActor(r),
					map[string]string{common.KeyCurrencyConfirmed: "true"}); serr != nil {
					respondImportCurrencySaveError(w, r, T, serr)
					return
				}
			}
			currencyConfirmed = true
			justConfirmedCurrency = true
			// Gate passed: this commit now proceeds through the override
			// application and write loop, which consume the staged copy.
			preserveStaged = false
		}

		// ut-docs#601: apply the operator's per-row overrides from the
		// preview's problem grid. ONLY on the staged-commit path — a
		// never-previewed commit must behave exactly as before this card —
		// and ONLY for the allow-listed forceable issue types
		// (forceableImportIssue): the integrity-sensitive skips (duplicate
		// in file, barcode/SKU already in catalog, …) can never be forced
		// through, no matter what the client submits — that's how silent
		// duplicate catalog entries happen. Runs AFTER the currency-confirm
		// block above so a corrected price parses under the decimals the
		// rows will actually commit under. overrideNotes carries the
		// translated reason a ticked row still stayed skipped (blank or
		// unparseable correction) for the row's rendered status.
		overrideNotes := map[int]string{}
		if commit && usingStaged {
			decimals := httpx.ActiveCurrency().Decimals
			// In-file duplicate handling (ut-docs#601 review F1, extended by
			// ut-docs#1234): a forceable issue (missing_name/bad_price) can
			// mask the fact that the row's SKU/PLU also collides with ANOTHER
			// row in this same parse — the .bkp parser's own seen-set only
			// flags a duplicate whose clean twin came EARLIER in the file,
			// and a flagged row never registers its PLU (deliberately, see
			// bkp.go). Same guarantee as the DB-level SKUExists/BarcodeExists
			// checks below, which every un-skipped row (forced or not) still
			// goes through: an in-file duplicate can never silently race the
			// items.sku UNIQUE constraint, whatever the client submits.
			//
			// Two distinct cases, told apart by anchorSKU below:
			//   - A genuinely clean row (Issue == "" at parse time) already
			//     claims this PLU. That row is real proof the PLU names a
			//     real, distinct product — so once this row's own issue is
			//     corrected, it deserves the exact same suffix-dedup bkp.go
			//     already gives a reused PLU between two clean rows, not an
			//     unconditional veto (ut-docs#1234). Every row anchored this
			//     way gets its own synthesized SKU, however many there are.
			//   - No clean row anywhere in the file claims this PLU: the rows
			//     sharing it are all corrections, so there is nothing to
			//     anchor a "these are really the same reused number" reading
			//     to and which of them is the "real" one stays genuinely
			//     ambiguous. Unchanged from before this card: only the first
			//     forced correction may land, every later one stays vetoed.
			//
			// inFileSKU is seeded with every cleanly-importable row's SKU,
			// then each accepted override (anchored or not) claims its own
			// (possibly synthesized) SKU too. anchorSKU is seeded once, from
			// the same clean rows, and never gains an override's SKU — only
			// a genuinely clean row counts as an anchor. allRawSKUs is a
			// snapshot of every row's original SKU, taken before any override
			// mutates one, so a synthesized suffix can never shadow a real,
			// not-yet-processed PLU later in the file (mirrors bkp.go's own
			// allPLUs guard, ut-docs#1222 review). dupSuffix is seeded from
			// any "PLU-N" suffix bkp.go's own dedup already produced for a
			// clean row on this PLU, so it resumes numbering where that left
			// off rather than re-testing suffixes already claimed; two+
			// anchored corrections sharing one PLU still each land under a
			// distinct suffix either way, this just skips the wasted re-tests.
			//
			// dedupeReusedPLU restricts the anchored-dedup case to the format
			// that actually has a reused-PLU concept at all (ut-docs#1234
			// review finding 1): bkp.go's own suffix-dedup is explicitly a
			// .bkp-only convention (see catimport.go's SKUIssueDuplicateInFile
			// doc comment) — CSV's Parse has no in-file SKU-collision detection
			// for clean rows whatsoever, so letting a CSV correction dedupe
			// here would give a corrected row strictly better treatment than a
			// clean row carrying the identical reused-SKU defect. CSV keeps
			// this card's veto-only behavior unchanged; only anchorSKU's
			// bookkeeping is shared.
			dedupeReusedPLU := res.Format == "speedy-kasse"
			inFileSKU := map[string]bool{}
			anchorSKU := map[string]bool{}
			allRawSKUs := map[string]bool{}
			dupSuffix := map[string]int{}
			for i := range res.Items {
				if res.Items[i].SKU != "" {
					allRawSKUs[res.Items[i].SKU] = true
				}
				if res.Items[i].Issue == "" && res.Items[i].SKU != "" {
					inFileSKU[res.Items[i].SKU] = true
					anchorSKU[res.Items[i].SKU] = true
					if plu, n, ok := strings.Cut(res.Items[i].SKU, "-"); ok {
						if num, perr := strconv.Atoi(n); perr == nil && num > dupSuffix[plu] {
							dupSuffix[plu] = num - 1
						}
					}
				}
			}
			for i := range res.Items {
				if r.FormValue(fmt.Sprintf("row_include_%d", i)) != "1" {
					continue
				}
				fields, forceable := forceableImportIssue(res.Items[i].Issue)
				if !forceable {
					continue
				}
				if sku := res.Items[i].SKU; sku != "" && inFileSKU[sku] && !(dedupeReusedPLU && anchorSKU[sku]) {
					// No clean anchor for this PLU (or this format has no
					// reused-PLU dedup concept at all) — checked before the
					// correction itself, since no corrected name/price could
					// ever make this row importable under the
					// still-genuinely-ambiguous case above.
					overrideNotes[i] = T("import.status.duplicate_sku_in_file")
					continue
				}
				// ut-docs#1713: a row can now need BOTH corrections
				// (IssueMissingNameAndBadPrice → fields = ["name","price"]).
				// Every listed field must validate before ANY of them is
				// applied — a name-only correction on a row that ALSO needs
				// a price must never clear Issue and silently ship
				// PriceMinor 0; it stays skipped, with the note naming
				// whichever required field is still missing/invalid.
				newName := res.Items[i].Name
				newPriceMinor := res.Items[i].PriceMinor
				rowFailed := false
				for _, field := range fields {
					switch field {
					case "name":
						name, nerr := data.CheckSingleLineName(r.FormValue(fmt.Sprintf("row_name_%d", i)))
						if nerr != nil {
							// ut-docs#5908: same rule as the file's own cells.
							overrideNotes[i] = T("import.problem_grid.name_invalid_characters")
							rowFailed = true
						} else if name == "" {
							overrideNotes[i] = T("import.problem_grid.name_required")
							rowFailed = true
						} else {
							newName = name
						}
					case "price":
						rawPrice := strings.TrimSpace(r.FormValue(fmt.Sprintf("row_price_%d", i)))
						if rawPrice == "" {
							overrideNotes[i] = T("import.problem_grid.price_required")
							rowFailed = true
						} else if minor, perr := catimport.ParsePrice(rawPrice, decimals); perr != nil {
							// Same parser the file's own price cells go
							// through — one price grammar on this page, not two.
							overrideNotes[i] = fmt.Sprintf(T("import.problem_grid.price_invalid"), rawPrice)
							rowFailed = true
						} else {
							newPriceMinor = minor
						}
					default:
						// Defensive-default, same convention translateImportIssue
						// uses for an unrecognised Issue code: forceableImportIssue
						// is the only source of field names reaching here, so this
						// is unreachable today — but Issue is cleared by NAME below,
						// after this loop, not inside each case. Fail CLOSED (row
						// stays skipped) on any field this switch doesn't know how
						// to apply, rather than silently treating an unhandled
						// field as already-satisfied and importing the row with
						// that correction never actually applied — independent
						// review finding, ut-docs#1713.
						log.Printf("[import] forceable field %q has no correction handler", field)
						rowFailed = true
					}
					if rowFailed {
						break
					}
				}
				if rowFailed {
					continue
				}
				res.Items[i].Name = newName
				res.Items[i].PriceMinor = newPriceMinor
				res.Items[i].Issue, res.Items[i].IssueDetail = "", ""
				// Override accepted (Issue cleared). If a clean row anchors
				// this PLU, this row now becomes just as real and distinct a
				// product as that anchor (ut-docs#1234) — give it its own
				// synthesized SKU the same way bkp.go dedupes two clean rows
				// sharing one PLU, rather than let it collide with the
				// anchor's SKU at commit. Only reachable here (post-switch)
				// when dedupeReusedPLU && anchorSKU[sku] was true, since every
				// other case was already vetoed above before the switch ran.
				if sku := res.Items[i].SKU; res.Items[i].Issue == "" && sku != "" && dedupeReusedPLU && anchorSKU[sku] {
					var candidate string
					for {
						dupSuffix[sku]++
						candidate = fmt.Sprintf("%s-%d", sku, dupSuffix[sku]+1)
						if !inFileSKU[candidate] && !allRawSKUs[candidate] {
							break
						}
					}
					res.Items[i].SKU = candidate
					res.Items[i].SKUIssue, res.Items[i].SKUIssueRaw = catimport.SKUIssueDuplicateInFile, sku
				}
				// The row now claims its (possibly synthesized) SKU, so a
				// later forced row sharing the same PLU is vetoed/deduped
				// correctly above.
				if res.Items[i].Issue == "" && res.Items[i].SKU != "" {
					inFileSKU[res.Items[i].SKU] = true
				}
			}
		}

		// Annotate duplicates (server truth) for both preview and commit.
		type rowView struct {
			catimport.ImportItem
			Status    string   // translated display text
			Skipped   bool     // preview-time issue/duplicate — never entered the commit loop as importable
			Warned    bool     // created (commit) or importable (preview), but with a warning
			Failed    bool     // commit-time failure (category/department/item creation)
			Idx       int      // stable 0-based row index for this parse (ut-docs#601) — field names row_include_<Idx> etc.
			FixFields []string // "name"/"price", in order, when the row's issue is forceable with inline correction field(s), else nil — ut-docs#1713: a row can need both at once
			// GeneratedSKU is the SKU an importable row with no SKU of its
			// own will get, predicted on preview only (ut-docs#3098) and
			// rendered as the editable row_sku_<Idx> field; "" otherwise.
			GeneratedSKU string
		}
		var rows []rowView
		importable := 0
		// ut-docs#3098: predict blank-SKU rows' SKUs on an interactive-capable
		// preview only. Nothing is written between predictions, so
		// skuReserved (this request only — never shared, never persisted)
		// carries each prediction into the next, and is seeded with every
		// code the file itself carries so no row is offered a SKU another
		// row of the same file will claim at commit. Not on commit: the
		// commit reads the operator's row_sku_<i> instead, and predicting
		// there would re-add per-row category lookups the per-run caches
		// exist to avoid (TestImport_CategoryAndTaxCodeLookupsAreCachedPerRun).
		predictSKUs := !commit
		var skuReserved map[string]bool
		if predictSKUs {
			skuReserved = map[string]bool{}
			for _, it := range res.Items {
				if it.SKU != "" {
					skuReserved[it.SKU] = true
				}
				if it.Barcode != "" {
					skuReserved[it.Barcode] = true
				}
			}
		}
		for i, it := range res.Items {
			status := T("import.status.ok")
			skipped := false
			var fixFields []string
			nameReason := importNameRuleReasonFn(T, it)
			switch {
			case nameReason != "":
				// ut-docs#5908: a name/department/category the single-line
				// rule refuses is never importable, whatever else is wrong
				// with the row; first case so no DB lookup runs for it and
				// it offers no "Import anyway" fix.
				status, skipped = nameReason, true
			case overrideNotes[i] != "":
				// Ticked to import but the correction didn't validate —
				// stays skipped, and the status says why.
				status, skipped = overrideNotes[i], true
			case it.Issue != "":
				status, skipped = translateImportIssue(T, it), true
				fixFields, _ = forceableImportIssue(it.Issue)
			case it.Barcode != "":
				if exists, _ := repo.BarcodeExists(r.Context(), it.Barcode); exists {
					status, skipped = T("import.status.barcode_already_in_catalog"), true
				}
			}
			if !skipped && it.SKU != "" {
				if exists, _ := repo.SKUExists(r.Context(), it.SKU); exists {
					status, skipped = T("import.status.sku_already_in_catalog"), true
				}
			}
			// ut-docs#1839: a row with NEITHER a SKU nor a barcode is never
			// reached by either check above, so it always inserted — the
			// normal shape of a café POS export (both columns optional,
			// empty by default), not an edge case. Fall back to a
			// normalised (name, department, category) match, the same
			// identity import.help already claims re-import is safe by.
			if !skipped && it.SKU == "" && it.Barcode == "" {
				if exists, _ := repo.ItemExistsByNameAndCategory(r.Context(), it.Name, it.Department, it.Category); exists {
					status, skipped = T("import.status.name_already_in_catalog"), true
				}
			}
			if !skipped {
				importable++
			}
			// ut-docs#1235, #4520: every non-blocking issue known at parse
			// time (renumbered PLU, dropped barcode, unread tax rate,
			// refused net quantity, unresolved photo) is shown on the
			// Preview too, as a warned row with the commit path's own text
			// — not a plain "ok" the operator only learns about after commit.
			warnedPreview := false
			if !commit && !skipped {
				if ws := parseTimeImportWarnings(T, locale, it); len(ws) > 0 {
					status, warnedPreview = strings.Join(ws, "; "), true
				}
			}
			generatedSKU := ""
			if predictSKUs && !skipped && it.SKU == "" {
				// Same department/category nesting the commit loop
				// resolves below; a failed prediction only loses the
				// field — commit still generates the SKU as before.
				if sku, err := repo.PreviewItemSKU(r.Context(), it.Department, it.Category, skuReserved); err != nil {
					log.Printf("[import] preview sku for row %d: %v", i, err)
				} else {
					generatedSKU = sku
					skuReserved[sku] = true
				}
			}
			rows = append(rows, rowView{ImportItem: it, Status: status, Skipped: skipped, Warned: warnedPreview, Idx: i, FixFields: fixFields, GeneratedSKU: generatedSKU})
		}

		// ut-docs#601: a preview stages the upload so the follow-up commit
		// can re-read the byte-identical file and honour per-row overrides.
		// A staging failure degrades gracefully: the preview still renders,
		// just without the interactive problem grid (today's behavior).
		stagedFormID := ""
		if !commit {
			if stagedID != "" {
				// Re-preview: the previous staged copy's hidden input was
				// still in the form when the operator clicked Preview again
				// — supersede it instead of letting it pile up until TTL.
				discardStagedCatalogUpload(stagedID)
			}
			if sid, serr := stageCatalogUpload(file); serr != nil {
				log.Printf("[import] stage preview upload: %v", serr)
			} else {
				stagedFormID = sid
			}
		}

		created, warned, failed := 0, 0, 0
		taxCodesCreated := 0
		// Genuine (dine-in ≠ takeaway) override pairs discovered during this
		// commit, tax_code_id → takeaway basis points — fed into
		// ut-plugin-tax-de's takeaway_rate_overrides setting after the loop
		// (ut-docs#512), regardless of whether the tax code row itself was
		// created just now or already existed (an existing row's pairing may
		// not be in the plugin's setting yet).
		takeawayOverrides := map[string]int{}
		overridesSet := 0
		overridesFailed := false
		overridesPluginDisabled := false
		// ut-docs#4399: gift voucher rows this commit created, and the
		// setup-seeded voucher item it retired because of them.
		giftVouchersCreated := 0
		seededVoucherRemoved, seededVoucherRemovedID := "", ""
		if commit {
			// Opening stock from the source file lands as a "receive"
			// movement at the location THIS till's register is assigned
			// to (ut-docs#2067; Settings → Registers), falling back to the
			// default Main location when none is, so the migration carries
			// quantities too.
			locID, locErr := pos.ResolveStockLocationID(r.Context(), d.Db, tillRegisterIDBestEffort(r.Context(), d))
			// Local per-run caches (ut-docs#1322, perf audit
			// 2026-08-30-performance-audit.md section F finding #3):
			// EnsureCategoryUnder/FindOrCreateTaxCode are idempotent and
			// parent/pair-scoped, so a distinct (name, parent) or (rate,
			// takeaway) value resolves to the same id for every row that
			// shares it. A 2,000-3,000 row import across ~30 categories
			// was issuing thousands of redundant lookup queries instead of
			// ~30-60 — cache on first miss per distinct value instead of
			// re-querying per row. Scoped to this one commit run, not
			// package-level: rows never span two HTTP requests.
			categoryCache := map[string]string{}
			ensureCategoryCached := func(name, parentID string) (string, error) {
				// Fold ONLY ASCII A-Z, matching EnsureCategoryUnder's own
				// `COLLATE NOCASE` lookup exactly (SQLite's NOCASE folds
				// ASCII only). strings.ToLower is Unicode-aware and would
				// fold e.g. "GETRÄNKE"/"Getränke" onto the same cache key
				// even though NOCASE treats Ä and ä as distinct — that
				// mismatch would divert a row into the wrong existing
				// category the DB itself would never have merged
				// (independent review finding B1, ut-docs#1322).
				key := asciiFoldLower(strings.TrimSpace(name)) + "\x00" + parentID
				if id, ok := categoryCache[key]; ok {
					return id, nil
				}
				id, err := repo.EnsureCategoryUnder(r.Context(), name, parentID)
				if err != nil {
					return "", err
				}
				categoryCache[key] = id
				return id, nil
			}
			taxCodeCache := map[string]string{}
			findOrCreateTaxCodeCached := func(rateBP int, takeawayBP *int) (string, bool, error) {
				key := strconv.Itoa(rateBP) + "\x00"
				if takeawayBP != nil {
					key += strconv.Itoa(*takeawayBP)
				}
				if id, ok := taxCodeCache[key]; ok {
					// Already resolved earlier in this run — never
					// re-report "created" for a cache hit, or a repeated
					// value would inflate taxCodesCreated past the number
					// of rows that actually issued an INSERT.
					return id, false, nil
				}
				id, created, err := repo.FindOrCreateTaxCode(r.Context(), rateBP, takeawayBP)
				if err != nil {
					return "", false, err
				}
				taxCodeCache[key] = id
				return id, created, nil
			}
			// ut-docs#2654: placeholder icons match the shop's languages; one
			// settings read for the whole import, not one per row.
			iconMatcher := common.ShopIconMatcher(r.Context(), d.Settings)
			for i := range rows {
				if rows[i].Skipped {
					continue
				}
				it := rows[i].ImportItem
				// Departments are top-level categories; the item's category
				// nests under its department (docs/arch/enterprise-department-
				// stores.md). With no department the category stays top-level;
				// with a department but no category the item sits directly in
				// the department. Parent-scoped ensure keeps this idempotent.
				var catID *string
				deptID := ""
				if it.Department != "" {
					id, err := ensureCategoryCached(it.Department, "")
					if err != nil {
						// Raw DB error text (table/constraint names) must
						// never reach the operator's screen — log it, show
						// a generic translated reason (ut-docs#303).
						log.Printf("[import] ensure department %q: %v", it.Department, err)
						rows[i].Status = T("import.status.department_failed")
						if errors.Is(err, data.ErrNameInvalidCharacters) {
							rows[i].Status = T("import.status.department_invalid_characters")
						}
						rows[i].Failed = true
						failed++
						continue
					}
					deptID = id
				}
				if it.Category != "" {
					id, err := ensureCategoryCached(it.Category, deptID)
					if err != nil {
						log.Printf("[import] ensure category %q: %v", it.Category, err)
						rows[i].Status = T("import.status.category_failed")
						if errors.Is(err, data.ErrNameInvalidCharacters) {
							rows[i].Status = T("import.status.category_invalid_characters")
						}
						rows[i].Failed = true
						failed++
						continue
					}
					catID = &id
				} else if deptID != "" {
					catID = &deptID
				}
				// Tax pairing (ut-docs#512): resolve the row's (dine-in,
				// takeaway) pair onto a tax code — same idempotent,
				// outside-the-item-tx placement as EnsureCategoryUnder
				// above. An explicit equal pair (19,19) and an absent
				// takeaway cell both mean "no override needed", so both
				// normalise to a nil takeaway — they share tax-code space
				// with any plain flat import at the same rate, and only a
				// genuinely different takeaway rate fragments into its own
				// override-carrying code.
				var taxCodeID *string
				// Candidate override for this row — merged into
				// takeawayOverrides only once tx.Commit() below actually
				// lands the item (ut-docs#535), same promote-after-commit
				// pattern as stockWarning/stockRecorded further down: a row
				// whose tax pairing resolves fine but whose item insert then
				// fails must not leave an inert entry for a tax code nothing
				// ends up using.
				var pendingOverrideBP *int
				if it.HasTax {
					var takeawayBP *int
					if it.HasTakeaway && it.TakeawayRateBP != it.TaxRateBP {
						bp := it.TakeawayRateBP
						takeawayBP = &bp
					}
					id, taxCreated, err := findOrCreateTaxCodeCached(it.TaxRateBP, takeawayBP)
					if err != nil {
						log.Printf("[import] find/create tax code (%d,%v) for %q: %v", it.TaxRateBP, takeawayBP, it.Name, err)
						rows[i].Status = T("import.status.tax_code_failed")
						rows[i].Failed = true
						failed++
						continue
					}
					if taxCreated {
						taxCodesCreated++
					}
					taxCodeID = &id
					pendingOverrideBP = takeawayBP
				}
				// A parseable takeaway rate with no dine-in rate can't
				// resolve a (dine-in, takeaway) pair — the item lands on
				// the till's default rate, same as any other no-tax-column
				// row, but silently so is the exact class of VAT loss this
				// card exists to prevent, just via an odd column
				// combination (review finding N1, ut-docs#512, 2026-08-09).
				// Folded into the warnings slice below, not set here — this
				// runs before BeginTx, before that slice exists.
				takeawayOnlyNoDineIn := taxCodeID == nil && it.HasTakeaway
				// The item, its inventory row, and its opening-stock movement
				// land together in one transaction (ut-docs#310): the only
				// new failure path this introduces is tx.Commit() itself
				// erroring below — a genuine unexpected DB-level failure —
				// which rolls the whole row back instead of leaving a
				// partially-built item, exactly like a mid-row crash always
				// implicitly would have. Barcode attach deliberately stays
				// OUTSIDE this transaction, attempted only after it commits:
				// AddBarcode runs in its own transaction on a separate pooled
				// connection (BEGIN IMMEDIATE via the DSN-wide
				// _txlock=immediate, ut-docs#311; #304's race protection),
				// which can't see this transaction's writes until they're
				// committed, and folding it in would mean re-implementing
				// that protection here (see the card's own discussion of why
				// that's out of scope).
				// ut-docs#3098: a row with no SKU of its own was shown a
				// generated one in the preview's row_sku_<i> field. Kept or
				// edited → it is this row's explicit SKU (a clash is the
				// usual "already in catalog" skip below); cleared → it.SKU
				// stays blank and the insert generates one, as before.
				// Staged commits only, same as the row_include_<i>
				// corrections: only they map row indexes back reliably.
				usedPreviewSKU := false
				if usingStaged && it.SKU == "" {
					if sku := strings.TrimSpace(r.FormValue(fmt.Sprintf("row_sku_%d", i))); sku != "" {
						it.SKU = sku
						usedPreviewSKU = true
					}
				}
				tx, err := d.Db.BeginTx(r.Context(), nil)
				if err != nil {
					log.Printf("[import] begin transaction for item %q: %v", it.Name, err)
					rows[i].Status = T("import.status.item_failed")
					rows[i].Failed = true
					failed++
					continue
				}
				itemID, err := repo.CreateItemTx(r.Context(), tx, pos.ItemInput{
					Name: it.Name, SKU: it.SKU, BasePrice: it.PriceMinor,
					Description: it.Description, CategoryID: catID,
					TaxCodeID: taxCodeID,
					Unit:      "each", IsWeighed: it.IsWeighed, IsActive: true,
					// ut-docs#1850: the source's own "Track inventory? No"
					// answer persists onto the created item, not just onto
					// this row's one-time stock-recording decision below.
					StockUntracked: (it.HasTracksStock && !it.TracksStock) || it.ItemType == catalogtypes.ItemTypeGiftVoucher,

					// ut-docs#3403: catimport only ever sets this pair after
					// catalogtypes.ValidNetQuantity accepted it (an invalid
					// one is left nil and warned about via NetQuantityIssue
					// below), so it can't trip CreateItemTx's own check.
					NetQuantityValue: it.NetQuantityValue,
					NetQuantityUnit:  it.NetQuantityUnit,
					AgeRestricted:    it.AgeRestricted,
					// ut-docs#4214: a gift voucher item is never stock-tracked.
					ItemType: it.ItemType,
				})
				if err != nil {
					_ = tx.Rollback()
					// ut-docs#1510: a genuine race on this row's SKU (two
					// concurrent commits importing the same source, or a
					// plain re-import that landed between this request's own
					// preview-time check and its commit) now surfaces as the
					// same clean "already in catalog" skip the preview-time
					// SKUExists check already gives a sequential re-import —
					// not a raw item_failed that names nothing.
					if errors.Is(err, data.ErrSKUExists) {
						rows[i].Status = T("import.status.sku_already_in_catalog")
						rows[i].Skipped = true
						continue
					}
					log.Printf("[import] create item %q: %v", it.Name, err)
					rows[i].Status = T("import.status.item_failed")
					if errors.Is(err, data.ErrNameInvalidCharacters) {
						rows[i].Status = T("import.status.name_invalid_characters")
					}
					rows[i].Failed = true
					failed++
					continue
				}
				// ut-docs#2084: the file's reorder level is an item column, so
				// it is written in this same transaction and a failure fails
				// the row exactly like CreateItemTx (never a half-made item).
				// Not carried by ItemInput: updateItemExec would then reset it
				// on every item edit.
				if it.HasReorderLevel && it.ItemType != catalogtypes.ItemTypeGiftVoucher {
					if err := repo.SetItemReorderLevelTx(r.Context(), tx, itemID, it.ReorderLevel); err != nil {
						_ = tx.Rollback()
						log.Printf("[import] set reorder level for %q: %v", it.Name, err)
						rows[i].Status = T("import.status.item_failed")
						rows[i].Failed = true
						failed++
						continue
					}
				}
				// Item tags (ut-docs#7870): the file's "tags" cell, added in
				// this same transaction. A tag that does not fit (the
				// shop's vocabulary is full) is left out and warned about
				// below; a database failure fails the row like any other
				// item column.
				var tagsSkipped []*data.TagError
				if len(it.Tags) > 0 {
					tagsSkipped, err = repo.AddItemTagsTx(r.Context(), tx, itemID, it.Tags)
					if err != nil {
						_ = tx.Rollback()
						log.Printf("[import] add tags for %q: %v", it.Name, err)
						rows[i].Status = T("import.status.item_failed")
						rows[i].Failed = true
						failed++
						continue
					}
				}
				// stockWarning/stockRecorded are decided now (inside the
				// transaction) but only turned into row status / a published
				// event once tx.Commit() below actually lands them — same
				// warn-and-continue outcome as before this card for every
				// case already covered by TestImport_LocationLookupFailure-
				// WarnsStockNotCarried, TestImport_NegativeStockQuantityWarns
				// and TestImport_StockRecordingFailureWarnsAndDoesNotPublish:
				// a stock-recording failure — DB-level or not — still just
				// warns on an otherwise-committed row, never fails it.
				var stockWarning string
				stockRecorded := false
				switch {
				case it.HasTracksStock && !it.TracksStock && it.HasStock && it.Stock > 0:
					// ut-docs#1843: the source system answered "Track
					// inventory? No" for this item, so its Quantity column is
					// not a stock level — it is a placeholder the source
					// itself does not believe. Recording it would invent an
					// on-hand figure nobody stated. Warned rather than
					// dropped silently, exactly like the negative-quantity
					// case below: the operator should know a number in their
					// file did not become stock.
					stockWarning = fmt.Sprintf(T("import.status.stock_not_tracked"), it.Stock)
				case it.HasStock && it.Stock < 0:
					// catimport parses a negative quantity happily and it is
					// then dropped by the `> 0` test below with no trace —
					// warn instead of discarding it in silence.
					stockWarning = fmt.Sprintf(T("import.status.stock_negative_quantity"), it.Stock)
				case it.HasStock && it.Stock > 0 && locErr != nil:
					// EnsureStockLocation ran once, outside the loop; when it
					// failed, every row with stock would otherwise lose it
					// silently while still reading "created" — the exact bug
					// this card fixes, one branch over.
					log.Printf("[import] ensure stock location: %v", locErr)
					stockWarning = T("import.status.stock_location_failed")
				case it.HasStock && it.Stock > 0:
					// Savepoint-scoped, not the plain tx-accepting
					// RecordStockMovement: a failure on any of its four
					// statements must only discard the stock movement
					// itself, never the item + inventory row already
					// written earlier in this same transaction (a stock-
					// recording failure is warn-and-continue here, same as
					// every other case in this switch — see
					// TestImport_StockRecordingFailureWarnsAndDoesNotPublish
					// — not a reason to fail the whole row).
					if _, err := posRepo.RecordStockMovementSavepoint(r.Context(), tx, pos.StockMovementInput{
						ItemID: itemID, LocationID: locID, Type: "receive",
						Quantity: it.Stock, Reason: "catalog import",
						ActorID: getSessionUserID(r),
					}); err != nil {
						log.Printf("[import] record stock movement for item %s: %v", itemID, err)
						stockWarning = T("import.status.stock_movement_failed")
					} else {
						stockRecorded = true
					}
				}
				if err := tx.Commit(); err != nil {
					log.Printf("[import] commit item %q: %v", it.Name, err)
					rows[i].Status = T("import.status.item_failed")
					rows[i].Failed = true
					failed++
					continue
				}
				// The row's item is now durably committed — only now does
				// its tax-override candidate (if any) get promoted into the
				// set that actually gets merged into ut-plugin-tax-de's
				// setting after the loop (ut-docs#535).
				if pendingOverrideBP != nil {
					takeawayOverrides[*taxCodeID] = *pendingOverrideBP
				}
				// Row-level warnings accumulate rather than short-circuit —
				// a barcode attach failure must not also skip the
				// stock-import outcome below it (ut-docs#293) — both the
				// reason and the stock outcome need to survive into the
				// row's status, so neither branch clobbers the other's
				// message.
				var warnings []string
				// Product photo (ut-docs#1223): a real image ParseBkp
				// resolved from the .bkp archive's documents.zip is
				// decoded/re-encoded and written exactly the way a manual
				// upload does (POST /api/catalog/item/image), then recorded
				// with SetItemPhoto — this genuinely is "a real photo": it
				// overwrites the thumbnail and keeps the icon (ut-docs#3601;
				// see SetItemThumbnail's doc comment for why that's the right
				// kind of write, not
				// EnsureDefaultThumbnail). Falls back to the ut-docs#1189
				// placeholder icon whenever there's no image, or it fails to
				// decode — same best-effort, never-fail-the-row spirit as
				// that existing path.
				imageSet := false
				if len(it.ImageData) > 0 {
					if img, derr := imaging.Decode(it.ImageData); derr != nil {
						log.Printf("[import] decode image for item %q: %v", it.Name, derr)
						// ut-docs#1623: a real, decodable photo over
						// imaging.MaxPixels is a distinct case from a
						// genuinely corrupt/unsupported file — same
						// errors.Is branch the manual-upload handlers
						// already use (internal/pages/catalog/handlers.go)
						// to tell the two apart.
						if errors.Is(derr, imaging.ErrTooManyPixels) {
							warnings = append(warnings, T("import.status.image_too_many_pixels"))
						} else {
							warnings = append(warnings, T("import.status.image_undecodable"))
						}
					} else {
						img = imaging.DownscaleMaxEdge(img, imaging.MaxThumbEdge)
						dir := paths.Data("public", "assets", "items", itemID)
						thumbPath := filepath.Join(dir, "thumb.png")
						writeErr := func() error {
							if err := os.MkdirAll(dir, 0o755); err != nil {
								return fmt.Errorf("create image dir: %w", err)
							}
							out, err := os.Create(thumbPath)
							if err != nil {
								return fmt.Errorf("create thumbnail file: %w", err)
							}
							encErr := png.Encode(out, img)
							closeErr := out.Close()
							if encErr != nil || closeErr != nil {
								// A partial/corrupt file must never linger
								// (independent review, ut-docs#1223):
								// self_order_shop.go's ImageURL resolves
								// thumb.png by path CONVENTION, not via
								// item_images, so a truncated file here
								// would render broken on the self-order
								// kiosk even though item_images correctly
								// still points at the placeholder set
								// below. Best-effort — the row's own
								// outcome never depends on this succeeding.
								if rmErr := os.Remove(thumbPath); rmErr != nil && !os.IsNotExist(rmErr) {
									log.Printf("[import] remove partial thumbnail for item %q: %v", it.Name, rmErr)
								}
								if encErr != nil {
									return fmt.Errorf("encode thumbnail: %w", encErr)
								}
								return fmt.Errorf("close thumbnail file: %w", closeErr)
							}
							return repo.SetItemPhoto(r.Context(), itemID, "/public/assets/items/"+itemID+"/thumb.png")
						}()
						if writeErr != nil {
							// A resolvable photo that then failed to save
							// must not fail silently (independent review,
							// ut-docs#1223) — same "never silently drop a
							// reference" reasoning as ImageIssue below,
							// just for a failure that happens after
							// resolution rather than during it.
							log.Printf("[import] save real photo for item %q: %v", it.Name, writeErr)
							warnings = append(warnings, T("import.status.image_save_failed"))
						} else {
							imageSet = true
						}
					}
				}
				if !imageSet {
					if err := repo.EnsureDefaultThumbnail(r.Context(), itemID, iconMatcher.IconPath(it.Name, it.Category)); err != nil {
						log.Printf("[import] set placeholder thumbnail for item %q: %v", it.Name, err)
					}
				}
				if it.Barcode != "" {
					// Pass the symbology catimport already decoded as an
					// explicit BarcodeType so AddBarcode does NOT re-run
					// registry inference on it.Barcode (which is the decoded
					// LookupKey, not the raw code — re-matching it can pick a
					// different, wrong symbology, or fail under a narrowed
					// enabled set) — decode once, in catimport (ut-docs#936
					// review finding F1).
					if err := pos.AddBarcode(r.Context(), d.Db, pos.BarcodeInput{
						Barcode: it.Barcode, BarcodeType: it.BarcodeType, ItemID: itemID, IsPrimary: true,
					}); err != nil {
						// Names the conflicting item/variant instead of its
						// raw ID; logs the ID either way (ut-docs#303).
						warnings = append(warnings, common.FriendlyBarcodeConflict(r.Context(), repo, locale, err))
					}
				}
				// The parse-time issues — the same composer the Preview
				// uses, so the two can't drift (ut-docs#4520).
				warnings = append(warnings, parseTimeImportWarnings(T, locale, it)...)
				for _, sk := range tagsSkipped {
					warnings = append(warnings, tagSkippedWarning(T, locale, sk.Label, sk.Code))
				}
				if takeawayOnlyNoDineIn {
					warnings = append(warnings, T("import.status.tax_takeaway_only"))
				}
				if stockWarning != "" {
					warnings = append(warnings, stockWarning)
				}
				if stockRecorded {
					// Mirror imported stock to inventory connectors
					// (best-effort, non-blocking) — only once the movement
					// actually committed, not merely once it was attempted.
					publishStockAdjusted(r.Context(), d, plugins.StockAdjustedEvent{
						ItemID:   itemID,
						SKU:      it.SKU,
						DeltaQty: it.Stock,
						Reason:   "received",
						Location: locID,
					})
				}
				createdStatus := T("import.status.created")
				if usedPreviewSKU {
					// AC3 (ut-docs#3098): name the SKU the row actually got.
					createdStatus = fmt.Sprintf(T("import.status.created_generated_sku"), it.SKU)
				}
				if it.ItemType == catalogtypes.ItemTypeGiftVoucher {
					// ut-docs#4225: say the row became a gift voucher, not a €0 product.
					createdStatus += " (" + T("catalog.item_type.gift_voucher") + ")"
				}
				if len(warnings) > 0 {
					rows[i].Status = createdStatus + "; " + strings.Join(warnings, "; ")
					rows[i].Warned = true
					warned++
				} else {
					rows[i].Status = createdStatus
				}
				created++
				if it.ItemType == catalogtypes.ItemTypeGiftVoucher {
					giftVouchersCreated++
				}
			}
			// Populate ut-plugin-tax-de's takeaway_rate_overrides once, after
			// the loop, so the merchant never hand-writes that JSON
			// (ut-docs#512). Best-effort by design: the rows above are real,
			// committed inventory — a plugin-setting hiccup must never fail
			// them — but a failure IS surfaced in the summary line below so
			// someone knows to check the plugin's settings. With the plugin
			// not installed this is silently skipped: core has still done its
			// whole job (correct-rate tax codes), a valid outcome, not an
			// error. Merge-not-clobber: a key already present in the setting
			// (a merchant's hand-set override) is never overwritten.
			if len(takeawayOverrides) > 0 {
				if _, active, found, err := takeawayRateOwner(r.Context(), d.Db); err != nil {
					log.Printf("[import] resolve the %s owner: %v", taxRateAskEvent, err)
					overridesFailed = true
				} else if found && active {
					overridesSet, overridesFailed = mergeTakeawayOverrides(r.Context(), d.Db, takeawayOverrides)
				} else if found {
					// Installed but disabled (ut-docs#531): distinguish this
					// from "not installed at all" — a merchant importing
					// before enabling the plugin gets correct tax codes but
					// silently no takeaway overrides, and re-enabling later
					// won't retroactively fix this import's rows.
					overridesPluginDisabled = true
				}
				// found == false (not installed at all): stays silent, per
				// #512's original design — a shop with no German tax plugin
				// genuinely has nothing to configure.
			}
			if giftVouchersCreated > 0 {
				seededVoucherRemovedID, seededVoucherRemoved = retireSeededGiftVoucherItem(r.Context(), d)
			}
			_ = posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "catalog", "-", "import",
				map[string]any{"format": res.Format, "created": created, "warned": warned, "failed": failed, "rows": len(rows),
					"tax_codes_created": taxCodesCreated, "takeaway_overrides_set": overridesSet,
					"seeded_gift_voucher_item_removed":   seededVoucherRemoved != "",
					"seeded_gift_voucher_item_id":        seededVoucherRemovedID,
					"takeaway_overrides_plugin_disabled": overridesPluginDisabled,
					// ut-docs#970: record what currency these rows were
					// actually priced under, alongside whether this request
					// is the one that just confirmed it (vs. an already-
					// confirmed till committing as normal).
					"currency": httpx.ActiveCurrency().Code, "currency_confirmed_this_import": justConfirmedCurrency},
				time.Now().UTC().Format(time.RFC3339), "")
			// Every row insert above nudged admin through its trigger, but
			// the photos written beside them are files: one more nudge once
			// the last file is on disk, so a pull that ran mid-import
			// catches the rest (ADR-0114 §2). Opening stock rows are not
			// trigger-covered either.
			d.NudgeLink(fleetlink.ScopeAdmin, fleetlink.ScopeStock)
		}

		var b strings.Builder
		if !currencyConfirmed {
			// Preview is never gated (it writes nothing) — but must still
			// tell the operator the currency shown is only the unconfirmed
			// default, not something anyone chose.
			fmt.Fprintf(&b, `<p class="notice-block-warn"><span class="row-warn-icon" aria-hidden="true">⚠</span>%s</p>`,
				fmt.Sprintf(htmlEscape(T("import.warning.currency_unconfirmed")), htmlEscape(httpx.ActiveCurrency().Code)))
		}
		if res.SheetName != "" {
			// ut-docs#1837 AC2: only the FIRST worksheet is ever read — this
			// tells the operator which one that was, on both preview and
			// commit, so a multi-sheet workbook never silently reads a
			// sheet other than the one they expected.
			fmt.Fprintf(&b, `<p>%s</p>`, fmt.Sprintf(htmlEscape(T("import.xlsx_sheet_used")), htmlEscape(res.SheetName)))
		}
		if commit {
			// ut-docs#1171: the product owner, importing a real 217-item .bkp
			// on the Pi till, couldn't tell the commit had actually happened
			// — the result looked like just another preview. A distinct
			// block (vs. the preview's plain <p>/amber warning) plus a big
			// "Imported N ✓" headline and a View catalog button make the
			// post-commit state unmistakable at a glance.
			// ut-docs#1171 review: an unconditional green .notice-block-
			// success would read as unambiguous success even when rows hit
			// a real, non-duplicate failure (item/category/tax-code
			// creation errors, tallied in `failed`, as opposed to an
			// expected "already in catalog" skip) — false confidence in
			// exactly the state this card exists to make trustworthy. Stay
			// amber (the same treatment a partial preview issue already
			// gets) whenever any row actually failed.
			successClass := "notice-block-success"
			if failed > 0 {
				successClass = "notice-block-warn"
			}
			// data-import-committed: a stable, locale-independent, markup-
			// independent marker that this IS the real commit summary (not
			// the ut-docs#970 currency-confirm gate's own .notice-block-warn
			// div, renderImportCurrencyConfirm below -- the two classes
			// already overlap on failed>0). Present whichever "View
			// catalog" control (link or dialog-close button,
			// in_items_shell) the block renders (ut-docs#2112 review, F2).
			fmt.Fprintf(&b, `<div class="%s" data-import-committed="1">`, successClass)
			fmt.Fprintf(&b, `<p><strong>%s</strong></p>`, fmt.Sprintf(htmlEscape(T("import.commit_success")), created))
			fmt.Fprintf(&b, `<p>%s: %d — %s: %d — %s: %d`,
				T("import.created"), created, T("import.warned"), warned,
				T("import.skipped"), len(rows)-created)
			if overridesFailed {
				fmt.Fprintf(&b, ` — <span class="row-warn-icon" aria-hidden="true">⚠</span>%s`,
					T("import.status.tax_overrides_not_saved"))
			} else if overridesPluginDisabled {
				fmt.Fprintf(&b, ` — <span class="row-warn-icon" aria-hidden="true">⚠</span>%s`,
					T("import.status.tax_overrides_plugin_disabled"))
			}
			b.WriteString(`</p>`)
			if seededVoucherRemoved != "" {
				// Both halves escaped; the key carries exactly one %s.
				fmt.Fprintf(&b, `<p data-seeded-voucher-removed="1">%s</p>`,
					fmt.Sprintf(htmlEscape(T("import.status.seeded_gift_voucher_removed")), htmlEscape(seededVoucherRemoved)))
			}
			// ut-docs#2112: from inside the /items shell's Import dialog, a
			// plain navigation to bare /catalog is exactly the railless
			// standalone destination #2090 moved every other in-shell exit
			// away from. The POST has no header to tell dialog from
			// standalone by itself (see the in_items_shell field's own
			// comment in import.html) -- it's carried through the form
			// instead. Standalone /import (in_items_shell="0", or absent on
			// any older cached form) keeps the unchanged plain link.
			if r.FormValue("in_items_shell") == "1" {
				// Closing alone (this file's own back-link idiom, and
				// tax_codes.html's) isn't enough here -- review finding F1
				// (2026-09-12): the /items shell's Catalog panel behind the
				// dialog was rendered BEFORE this commit and is never
				// otherwise touched, so an operator who just imported real
				// rows would tap this and see the exact stale list that
				// made ut-docs#1171 add this button in the first place. So,
				// unlike the plain back-link, this ALSO refetches
				// #items-panel -- but only from THIS button's own click, not
				// from a generic dialog 'close' listener: a listener bound
				// to every close (including the back-link's plain cancel)
				// was tried and reverted, because it also fired on a cancel
				// that changed nothing, wiping the operator's live search/
				// filter state on the panel behind it for no reason (review
				// finding F1 follow-up). Scoping the refetch to this one
				// control's click keeps the cancel path exactly as it was.
				// No hx-push-url: unlike Modifiers/Option-sets' own
				// back-link (#2090), this never left /catalog in the first
				// place -- the URL stays /items throughout (import.html's
				// own "no URL push" note) -- so pushing one here would be
				// wrong, not just redundant.
				// ut-docs#3325: inline-actions.js steps, not an inline
				// onclick (CSP script-src-attr) — htmx.ajax GET /catalog
				// into #items-panel, then close this dialog.
				fmt.Fprintf(&b, `<button type="button" class="btn primary" data-action="ajax-get:/catalog,#items-panel close-closest">%s</button>`,
					htmlEscape(T("import.view_catalog")))
			} else {
				fmt.Fprintf(&b, `<a class="btn primary" href="/catalog">%s</a>`, htmlEscape(T("import.view_catalog")))
			}
			b.WriteString(`</div>`)
		} else {
			fmt.Fprintf(&b, `<p><strong>%s: %s · %d %s, %d %s</strong></p>`,
				T("import.detected"), res.Format, importable, T("import.ready"), len(rows)-importable, T("import.with_issues"))
			if stagedFormID != "" {
				// form="import-form": this input lives in the swapped
				// #import-result div, outside <form id="import-form">, so it
				// must be form-associated explicitly to ride along on the
				// Import submit (same reason the currency-confirm select
				// carries the attribute).
				fmt.Fprintf(&b, `<input type="hidden" name="staged_id" value="%s" form="import-form">`, stagedFormID)
			}
			// ut-docs#1224: offered only when the source carries no barcodes
			// of its own (barcodelessCatalog) — an inline, unchecked-by-
			// default checkbox rather than a separate blocking prompt/round-
			// trip: the "Confirm & Import" submit below is a real HTML form
			// submit (type="submit" form="import-form"), so a checkbox left
			// unticked simply never sends use_item_numbers_as_barcodes at
			// all, reading identically to "never asked" — genuinely
			// per-import, genuinely default off, with no extra request.
			//
			// Two review-found gaps (2026-08-30), one fix each condition
			// below closes:
			//  - Sticky across a re-preview (`|| useItemNumbersAsBarcodes`,
			//    `checked` when it's on): barcodelessCatalog(res) is judged
			//    against THIS parse's result, and a re-preview with the box
			//    already ticked parses WITH derived barcodes filled in — so
			//    without this, the box that produced the very rows the
			//    operator is looking at would silently vanish, and the next
			//    Import would commit with none of it. Confirmed empirically
			//    in review: a barcode-less file, ticked, previewed a SECOND
			//    time, showed the derived codes in the table with no
			//    checkbox left to submit them.
			//  - Gated on stagedFormID != "" (matches the interactive
			//    problem-grid controls just above, ut-docs#601's own
			//    `interactive` gate): stageCatalogUpload can fail
			//    (disk/TMPDIR — a documented graceful-degradation path), in
			//    which case renderImportCurrencyConfirm's re-emission
			//    (confirmCarriedOverrideField) never runs at all — it's
			//    scoped to `stagedID != ""` — so a checkbox rendered anyway
			//    would tick, then silently lose its value on a currency-
			//    gate detour with nothing to carry it forward. Never
			//    offering the choice in that rare failure is the safe
			//    degradation; the import itself still proceeds, barcode-
			//    less, exactly as before this card.
			if stagedFormID != "" && (barcodelessCatalog(res) || useItemNumbersAsBarcodes) {
				checkedAttr := ""
				if useItemNumbersAsBarcodes {
					checkedAttr = " checked"
				}
				fmt.Fprintf(&b, `<p><label><input type="checkbox" name="use_item_numbers_as_barcodes" value="1" form="import-form"%s> %s</label></p>`,
					checkedAttr, htmlEscape(T("import.barcode_opt_in.label")))
			}
		}
		b.WriteString(`<table class="table"><thead><tr><th>` + T("catalog.col.name") + `</th><th>` +
			T("catalog.col.price") + `</th><th>` + T("catalog.barcode") + `</th><th>` +
			T("catalog.category") + `</th><th>` + T("import.status") + `</th></tr></thead><tbody>`)
		// Warned rows must survive the 200-row display cap — an operator who
		// only gets to see the first 200 of a large import must not lose the
		// rows that actually need their attention (ut-docs#293 review).
		// Partition warned rows to the front, unconditionally rendered, and
		// apply the cap only to the remaining (non-warned) rows so the
		// "… N more" count stays accurate for what's actually still hidden.
		var warnedRows, plainRows []rowView
		for _, row := range rows {
			if row.Warned {
				warnedRows = append(warnedRows, row)
			} else {
				plainRows = append(plainRows, row)
			}
		}
		// Problem-row controls render only on an interactive preview — a
		// preview whose upload actually staged (ut-docs#601). Never on a
		// commit response: the grid's whole point is deciding what the NEXT
		// commit does.
		interactive := !commit && stagedFormID != ""
		writeRow := func(row rowView) {
			// A warned row must be visually distinct from BOTH a clean row
			// and a failed/skipped one — a status pill/icon, not just the
			// row's own text, so it doesn't rely on the operator reading
			// every status cell to notice it (ut-docs#303 review: 3
			// warnings sat unnoticed among 209 rows that all rendered
			// identically). Colour is never the only signal (icon too),
			// and both are CSS vars so it stays legible across themes.
			// statusAttr: at the phone tier (table-cards.js) the status is
			// the fifth labelled cell, which waits behind More — so a warned,
			// skipped or failed row keeps it on the collapsed card instead of
			// leaving the tint as the only sign (ut-docs#4583). A clean "ok"
			// stays behind More.
			cls, statusAttr, statusHTML := "", "", htmlEscape(row.Status)
			switch {
			case row.Warned:
				cls = ` class="row-warn"`
				statusAttr = ` data-card-keep`
				statusHTML = `<span class="row-warn-icon" aria-hidden="true">⚠</span>` + statusHTML
			case row.Skipped || row.Failed:
				cls = ` class="muted"`
				statusAttr = ` data-card-keep`
			}
			if interactive && row.Skipped && len(row.FixFields) > 0 {
				// Include/skip checkbox plus inline correction input(s) —
				// ONLY for the forceable issue types (missing_name/
				// bad_price/missing_name_and_bad_price, forceableImportIssue).
				// Any other skipped row keeps its passive status text with no
				// controls at all: the server would ignore a ticked include
				// on it anyway, and an inert checkbox with no feedback
				// misleads the operator into thinking something can be done
				// (ut-docs#601 review F3). Required-if-ticked is wired up by
				// the page's own script via data-fix-target, one input id
				// per listed field (space-separated — ut-docs#1713: a row
				// needing both name and price now renders both inputs under
				// one checkbox, so the target list is no longer always
				// exactly one id). All controls are form-associated
				// (form="import-form") — they live outside the <form>, in
				// the swapped #import-result div. Logical properties only
				// (margin-block-*): fa/ar render RTL.
				targetIDs := make([]string, len(row.FixFields))
				for fi, field := range row.FixFields {
					targetIDs[fi] = fmt.Sprintf("row-fix-%s-%d", field, row.Idx)
				}
				statusHTML += fmt.Sprintf(
					`<label class="import-fix-include" style="display:block;margin-block-start:.3rem"><input type="checkbox" name="row_include_%d" value="1" form="import-form" data-fix-target="%s"> %s</label>`,
					row.Idx, htmlEscape(strings.Join(targetIDs, " ")), htmlEscape(T("import.problem_grid.include_label")))
				for _, field := range row.FixFields {
					switch field {
					case "name":
						statusHTML += fmt.Sprintf(
							`<input type="text" id="row-fix-name-%d" name="row_name_%d" form="import-form" placeholder="%s" aria-label="%s" style="display:block;margin-block-start:.3rem;max-width:14rem">`,
							row.Idx, row.Idx, htmlEscape(T("import.problem_grid.corrected_name")), htmlEscape(T("import.problem_grid.corrected_name")))
					case "price":
						statusHTML += fmt.Sprintf(
							`<input type="text" id="row-fix-price-%d" name="row_price_%d" form="import-form" inputmode="decimal" placeholder="%s" aria-label="%s" style="display:block;margin-block-start:.3rem;max-width:8rem">`,
							row.Idx, row.Idx, htmlEscape(T("import.problem_grid.corrected_price")), htmlEscape(T("import.problem_grid.corrected_price")))
					}
				}
			}
			if interactive && !row.Skipped && row.GeneratedSKU != "" {
				// ut-docs#3098: the SKU this row will get, editable before
				// commit. Same shape as the row_name_/row_price_ inputs:
				// form-associated, logical properties only (RTL).
				label := T("import.preview.sku_generated")
				statusHTML += fmt.Sprintf(
					`<label for="row-sku-%d" style="display:block;margin-block-start:.3rem">%s</label><input type="text" id="row-sku-%d" name="row_sku_%d" form="import-form" value="%s" aria-label="%s" autocomplete="off" spellcheck="false" style="display:block;max-width:12rem">`,
					row.Idx, htmlEscape(label), row.Idx, row.Idx, htmlEscape(row.GeneratedSKU), htmlEscape(label))
			}
			// ut-docs#4262: a gift voucher row (€0.00, no barcode) looks like
			// a plain free product in the Preview, so tag its type right
			// after the name. Preview only — the commit result already
			// appends " (Gift voucher)" to the status. A skipped voucher row
			// keeps its chip on purpose: its type is still true.
			nameHTML := htmlEscape(row.Name)
			if !commit && row.ItemType == catalogtypes.ItemTypeGiftVoucher {
				nameHTML += ` <span class="tag import-item-type">` + htmlEscape(T("catalog.item_type.gift_voucher")) + `</span>`
			}
			fmt.Fprintf(&b, `<tr%s><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td%s>%s</td></tr>`,
				cls, nameHTML, httpx.FormatMoney(row.PriceMinor, locale),
				htmlEscape(row.Barcode), htmlEscape(row.Category), statusAttr, statusHTML)
		}
		for _, row := range warnedRows {
			writeRow(row)
		}
		plainShown := 0
		for _, row := range plainRows {
			if plainShown >= 200 {
				break
			}
			writeRow(row)
			plainShown++
		}
		if plainShown < len(plainRows) {
			fmt.Fprintf(&b, `<tr><td colspan="5" class="muted">… %d more</td></tr>`, len(plainRows)-plainShown)
		}
		b.WriteString(`</tbody></table>`)
		if !commit {
			// ut-docs#1171: a long preview (the product owner's real
			// 217-item .bkp ran to 209+ rows plus this "… N more"
			// truncation) otherwise strands the operator at the bottom
			// with the only Import control back up at the top of the
			// page. Repeat it here, touch-target sized. type="submit"
			// form="import-form": this button lives outside <form
			// id="import-form"> (rendered into the swapped #import-result
			// div), but form-associating it makes clicking it a genuine
			// submit of that form — same htmx hx-post/multipart encoding
			// the top Import button already triggers, no hx-include/
			// hx-encoding duplication needed. hx-disabled-elt="this" of its
			// own (ut-docs#1510 independent review): the outer form's own
			// hx-disabled-elt="find button[type=submit]" resolves relative
			// to the FORM element (form.querySelector), so it does NOT
			// reach a button living outside it like this one — only
			// hx-indicator's plain (document-wide) selector does. Without
			// this, the button most likely to be double-tapped (the one
			// right after a long preview) would show the busy indicator
			// but stay clickable. data-action (inline-actions.js) marks it a
			// commit — no inline onclick, CSP script-src-attr (ut-docs#3325).
			fmt.Fprintf(&b, `<div style="margin-block-start:.8rem"><button class="btn primary" type="submit" form="import-form" hx-disabled-elt="this" data-action="set-value:import-commit,1">%s</button></div>`,
				htmlEscape(T("import.import")))
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(b.String()))
	})
}

// renderImportCurrencyConfirm is ut-docs#970's commit-time gate response: a
// fresh till defaults to GBP, and nothing distinguishes "the operator chose
// GBP" from "nobody has ever looked" — so committing a catalogue import
// while the till's currency has never been explicitly confirmed
// (common.KeyCurrencyConfirmed) must stop and ask, not silently price every
// row under whatever the (possibly wrong) default happens to be. The
// operator either confirms the shown default is correct or picks the
// currency the file's prices are actually in; either way the request round-
// trips back through POST /api/import with confirm_currency set (handled at
// the top of that handler, above), never through a second route.
//
// When the gated commit was a STAGED one (ut-docs#601), stagedID is the
// preserved staged copy's id and form is the request's parsed multipart
// fields: this prompt fully replaces the #import-result div that held the
// original staged_id hidden input and every problem-grid override control,
// so both must be re-emitted here as hidden form-associated inputs (same
// form="import-form" pattern the preview render uses) or the "Confirm &
// Import" resubmit falls back to the non-staged path and silently discards
// the operator's corrections. Only the allow-listed row_* field names are
// ever reflected back (confirmCarriedOverrideField) — nothing else from the
// request reaches the response HTML. stagedID == "" (a plain never-previewed
// commit) emits none of this, keeping the pre-#601 flow byte-identical.
func renderImportCurrencyConfirm(w http.ResponseWriter, T func(string) string, stagedID string, form map[string][]string) {
	active := httpx.ActiveCurrency()
	var b strings.Builder
	// ut-docs#970 review (F6): a block-level class that's actually styled —
	// .row-warn on its own only has a `tr.row-warn td` rule, so this block
	// previously rendered with no warning treatment at all.
	b.WriteString(`<div class="notice-block-warn">`)
	fmt.Fprintf(&b, `<p><strong>%s</strong></p><p>%s</p>`,
		htmlEscape(T("import.currency_confirm.title")), htmlEscape(T("import.currency_confirm.help")))
	// ut-docs#970 review (F4): picking a different currency here switches
	// the till's live currency, same as the Settings currency card — same
	// warning that card already carries (no new locale key needed), because
	// the till isn't necessarily empty (loaded sample data, or a prior confirmed-currency import, may already hold priced items).
	fmt.Fprintf(&b, `<p>%s</p>`, htmlEscape(T("settings.currency.warning")))
	b.WriteString(`<label>` + htmlEscape(T("settings.currency.title")) + ` <select name="confirm_currency" id="import-confirm-currency" form="import-form">`)
	for _, c := range httpx.Currencies() {
		selected := ""
		if c.Code == active.Code {
			selected = " selected"
		}
		fmt.Fprintf(&b, `<option value="%s"%s>%s</option>`, htmlEscape(c.Code), selected, htmlEscape(c.Name))
	}
	b.WriteString(`</select></label> `)
	if stagedID != "" {
		// form="import-form": these live in the swapped #import-result div,
		// outside <form id="import-form">, so they must be form-associated
		// explicitly to ride along on the confirm resubmit — the exact
		// pattern the preview's own staged_id hidden input uses.
		fmt.Fprintf(&b, `<input type="hidden" name="staged_id" value="%s" form="import-form">`, htmlEscape(stagedID))
		for name, vals := range form {
			if !confirmCarriedOverrideField.MatchString(name) {
				continue
			}
			for _, v := range vals {
				fmt.Fprintf(&b, `<input type="hidden" name="%s" value="%s" form="import-form">`, htmlEscape(name), htmlEscape(v))
			}
		}
	}
	// hx-encoding is required here, not optional: this button lives outside
	// <form id="import-form"> (it's rendered into the swapped #import-result
	// div), so without an explicit multipart encoding htmx falls back to
	// urlencoded and the included file input serializes as the literal
	// string "[object File]" instead of the actual upload — confirmed by
	// driving this in a real browser while testing (ut-docs#970).
	fmt.Fprintf(&b, `<button class="btn primary" type="button" hx-post="/api/import" hx-target="#import-result" hx-swap="innerHTML" hx-encoding="multipart/form-data" hx-include="#import-form, #import-confirm-currency" hx-vals=%s>%s</button>`,
		`'{"commit":"1"}'`, htmlEscape(T("import.currency_confirm.button")))
	b.WriteString(`</div>`)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}

// barcodelessCatalog reports whether res is worth offering the
// use_item_numbers_as_barcodes checkbox for (ut-docs#1224): at least one row
// that would actually import (Issue == "") carries an item number but no
// barcode of its own. Works uniformly for both formats with no per-format
// branching — the .bkp path never populates Barcode at all (see bkp.go),
// and a CSV with no barcode column or only empty cells leaves it empty too.
// A catalog that already carries real barcodes never matches this, so the
// checkbox never adds friction to the common case.
func barcodelessCatalog(res catimport.Result) bool {
	for _, it := range res.Items {
		if it.Issue == "" && it.SKU != "" && it.Barcode == "" {
			return true
		}
	}
	return false
}

// confirmCarriedOverrideField matches exactly the per-row problem-grid
// field names the commit handler reads (row_include_<i>, row_name_<i>,
// row_price_<i>, row_sku_<i> — ut-docs#3098) plus the barcode opt-in checkbox (use_item_numbers_as_barcodes,
// ut-docs#1224) — the only request fields renderImportCurrencyConfirm ever
// reflects back into the prompt's HTML. An allow-list on purpose, same
// stance as forceableImportIssue: any other submitted field name never
// round-trips through the response.
//
// The checkbox needs this for exactly the same reason row_* does (ut-docs#601):
// a staged commit that also needs the currency-confirm gate has that gate's
// response fully REPLACE #import-result — including the checkbox itself, an
// input outside <form id="import-form"> that only exists there because the
// preview render put it there — so without re-emitting it as a hidden input
// here, an operator who ticked it, then hit the (unrelated) currency gate,
// silently loses their choice on the "Confirm & Import" resubmit: confirmed
// live, driving this exact sequence in a real browser (ut-docs#1224 tester
// note) — the item imported with no barcode despite the box being ticked,
// before this fix.
var confirmCarriedOverrideField = regexp.MustCompile(`^(row_(include|name|price|sku)_[0-9]+|use_item_numbers_as_barcodes)$`)

// writeCatalogCSV is G22b's catalog export writer. The CSV round-trips
// with our own importer (column names come from its synonym table), so
// "export → import on a fresh till" is a supported migration path, not an
// accident — which is exactly why the free-typed columns below go through
// csvSafe rather than being left raw: Name/SKU/Barcode/Category/
// Description are reachable by an attacker via an uploaded catalog CSV
// (POST /api/import) and would otherwise detonate as a live formula for
// whoever next opens an export in Excel/LibreOffice (ut-docs#321, same
// defect class as ut-docs#195's invoice/audit fix). Price/stock/weighed/
// active are system-formatted, not free text, so they're left untouched —
// blanket-sanitizing every column corrupted a legitimate negative amount
// last time this was tried (see #195's review). csvSafe's defusing "'" is
// stripped back off by catimport's StripCSVDefuse on re-import, so the
// round trip stays lossless — see that function's doc comment.
func writeCatalogCSV(out io.Writer, rows []data.ExportRow, decimals int) {
	cw := csv.NewWriter(out)
	// "Tax rate"/"Takeaway tax" match catimport's own column synonyms
	// exactly, so the tax pairing round-trips through export → import
	// (ut-docs#512). Blank cells when the item has no tax code / no
	// takeaway rate — system-formatted percent strings, so no csvSafe.
	// "Net quantity"/"Net quantity unit" do the same for a pre-packed
	// item's net content (ut-docs#3403): a whole number and its g/ml/ea
	// unit, both blank when the item has none — system-formatted (the
	// unit is CHECK-constrained by migration 060), so no csvSafe either.
	// "Tags" (ut-docs#7870): the item's tags in one cell joined by "|",
	// which no tag can contain, so the cell reads back as the same tags.
	// Owner-typed text, so csvSafe.
	_ = cw.Write([]string{"Name", "SKU", "Barcode", "Price", "Category",
		"Description", "Sold by weight", "In stock", "Active", "Tax rate", "Takeaway tax",
		"Net quantity", "Net quantity unit", "Age restricted", "Item type",
		"Reorder level", "Tags"})
	yn := func(b bool) string {
		if b {
			return "Y"
		}
		return "N"
	}
	for _, e := range rows {
		tax, takeaway := "", ""
		if e.HasTax {
			tax = taxrate.FormatPercent(e.TaxRateBP)
			if e.HasTakeaway {
				takeaway = taxrate.FormatPercent(e.TakeawayRateBP)
			}
		}
		nqValue, nqUnit := "", ""
		if e.NetQuantityValue != nil && e.NetQuantityUnit != nil {
			nqValue, nqUnit = strconv.FormatInt(*e.NetQuantityValue, 10), *e.NetQuantityUnit
		}
		// "Reorder level" (ut-docs#2084): blank when 0 (= unset).
		reorder := ""
		if e.ReorderLevel > 0 {
			reorder = strconv.Itoa(e.ReorderLevel)
		}
		_ = cw.Write([]string{
			csvSafe(e.Name), csvSafe(e.SKU), csvSafe(e.Barcode), minorToDecimal(e.PriceMinor, decimals),
			csvSafe(e.Category), csvSafe(e.Description), yn(e.IsWeighed),
			strconv.FormatFloat(e.Stock, 'f', -1, 64), yn(e.IsActive),
			tax, takeaway, nqValue, nqUnit, yn(e.AgeRestricted), exportItemType(e.ItemType),
			reorder, csvSafe(strings.Join(e.Tags, catalogrules.TagSeparator)),
		})
	}
	cw.Flush()
}

// exportItemType is the "Item type" cell (ut-docs#4214): the stored
// type, "standard" for a row that predates the column — a fixed vocabulary,
// so no csvSafe.
func exportItemType(t string) string {
	if t == "" {
		return catalogtypes.ItemTypeStandard
	}
	return t
}

// takeawayRateOwner resolves the plugin that owns the order-type rate switch
// — the holder of the tax.rate.ask hook (ADR-0129 §2, ut-docs#7473), found
// by hook, never by a plugin id or a country. Its takeaway_rate_overrides
// setting is what the import populates (Germany's §12 UStG switch,
// ut-docs#512); other jurisdictions' plugins have their own setting shapes.
// An enabled holder wins over a disabled one. found=false: no installed
// plugin holds the hook (nothing to configure); active=false: installed but
// disabled (ut-docs#531).
func takeawayRateOwner(ctx context.Context, db *sql.DB) (id string, active, found bool, err error) {
	return data.NewPluginRepo(db).HookOwnerAnyState(ctx, taxRateAskEvent)
}

// mergeTakeawayOverrides folds the override pairs discovered by one import
// commit into ut-plugin-tax-de's takeaway_rate_overrides setting (a JSON
// object, tax_code_id → takeaway basis points). Add-only: a key already
// present — a merchant's hand-set override — is never overwritten, and an
// existing value that doesn't parse as JSON is left completely untouched
// (clobbering a hand-edit would be worse than skipping). The read-modify-
// write itself runs atomically inside the repo (ut-docs#532) — two imports
// committing close together can no longer race and silently drop one
// other's entry. Returns how many entries were added and whether the step
// failed; failure is the caller's summary-line warning, never a row failure.
func mergeTakeawayOverrides(ctx context.Context, db *sql.DB, discovered map[string]int) (added int, failed bool) {
	// ut-docs#1351: a plugin-settings write changes what the tax plugin
	// answers for a payload that hasn't changed, and pluginTaxRateAsker
	// (tax_hook.go) memoizes answers per bus generation — a "no opinion"
	// cached from a takeaway sale rung BEFORE the import configured the
	// override kept being served (19% instead of the merged 7%) until an
	// unrelated reload happened to bump. The bump is now attached to the
	// repo itself (ut-docs#1941): MergeAdditiveJSONMapSetting fires it after
	// its commit exactly when added > 0, so this path can't forget it again.
	repo := data.NewPluginRepo(db).OnSettingsChanged(func() { plugins.SharedBus(db).BumpGeneration() })
	// Diagnostic-mode provenance (ADR-0092 §2, ut-docs#2169): a key this
	// merge ADDS moves that tax code from catalog_suggestion (pinned on the
	// tax code, no override yet) to active_override. Read the before-set
	// only while a session is active — an ordinary till never pays it.
	ownerID, _, found, err := takeawayRateOwner(ctx, db)
	if err != nil {
		log.Printf("[import] resolve the %s owner: %v", taxRateAskEvent, err)
		return 0, true
	}
	if !found {
		// No plugin owns the switch (uninstalled since the caller looked):
		// a hiccup the summary line surfaces, never a panic.
		log.Printf("[import] merge takeaway_rate_overrides: no plugin holds %s", taxRateAskEvent)
		return 0, true
	}
	var before map[string]int
	if diagnostics.Active() {
		before = currentTakeawayOverrides(ctx, repo, ownerID)
	}
	added, err = repo.MergeAdditiveJSONMapSetting(ctx, ownerID, "takeaway_rate_overrides", discovered)
	if err != nil {
		log.Printf("[import] merge takeaway_rate_overrides: %v", err)
		return 0, true
	}
	if added > 0 && before != nil {
		for id := range discovered {
			if _, had := before[id]; !had {
				diagnostics.Emit(diagnostics.TaxProvenance{TaxCodeID: id, From: diagnostics.ProvenanceCatalogSuggestion, To: diagnostics.ProvenanceActiveOverride})
			}
		}
	}
	return added, false
}

// currentTakeawayOverrides reads the rate-switch owner's takeaway_rate_overrides
// map as it stands (nil/empty on any failure) — only for the provenance
// diff above, never for a decision about the rates themselves.
func currentTakeawayOverrides(ctx context.Context, repo *data.PluginRepo, ownerID string) map[string]int {
	out := map[string]int{}
	raw, ok, err := repo.GetPluginSetting(ctx, ownerID, "takeaway_rate_overrides")
	if err != nil || !ok {
		return out
	}
	_ = json.Unmarshal([]byte(data.DecodeMapSettingValue(raw)), &out)
	return out
}

// reconcileTaxDeTakeawayOverridesOnActivate mirrors mergeTakeawayOverrides
// for the OTHER direction of ut-docs#512/#1370: a catalog import can
// happen BEFORE the German tax plugin is installed (tax codes created,
// overrides silently skipped — the ut-docs#531 branch), and nothing
// re-visits those tax codes once the plugin activates later. Reconciles
// from every ACTIVE tax code's pinned takeaway rate (not just the rows one
// import just touched), covering "the plugin was installed/re-enabled
// after the catalog already existed" the way mergeTakeawayOverrides covers
// "the catalog was imported after the plugin already existed". Add-only
// via the same MergeAdditiveJSONMapSetting — a manual override is never
// touched. Safe to call after every activation (install, enable, upgrade)
// of the rate-switch owner: idempotent, a shop with nothing new to reconcile is a
// clean no-op (no write, no generation bump).
//
// Product decision (2026-09-01, ut-docs#1370): a successful country-plugin
// install/enable IS the consent boundary — the applicable default legal
// values become ACTIVE overrides immediately, not a placeholder-only
// suggestion the settings screen renders as if it were configured.
func reconcileTaxDeTakeawayOverridesOnActivate(ctx context.Context, db *sql.DB) (added int, failed bool) {
	taxCodes, err := data.NewCatalogRepo(db).ListTaxCodes(ctx)
	if err != nil {
		log.Printf("[plugins] list tax codes for takeaway_rate_overrides reconcile: %v", err)
		return 0, true
	}
	discovered := map[string]int{}
	for _, tc := range taxCodes {
		// > 0: the real plugin treats rate<=0 as "no opinion" (ut-docs#1351),
		// so a zero-pinned entry would be a dead write.
		if tc.TakeawayRateBP != nil && *tc.TakeawayRateBP > 0 {
			discovered[tc.ID] = int(*tc.TakeawayRateBP)
		}
	}
	if len(discovered) == 0 {
		return 0, false
	}
	return mergeTakeawayOverrides(ctx, db, discovered)
}

// reconcileTaxDeTakeawayOverridesIfActivated calls
// reconcileTaxDeTakeawayOverridesOnActivate exactly when pluginID is the
// German tax plugin, logging (never failing the caller) on error. Every
// plugin-activation call site in this package should call this right
// before its own ReloadPlugins — ut-docs#1370's second review round found
// two operator-facing activation paths (import-from-file, Plugin Store
// install) that had been missed because the guard was duplicated per call
// site instead of centralized; a future new activation path now only
// needs to call this one function to be covered.
func reconcileTaxDeTakeawayOverridesIfActivated(ctx context.Context, db *sql.DB, pluginID string) {
	ownerID, _, found, err := takeawayRateOwner(ctx, db)
	if err != nil {
		log.Printf("[plugins] resolve the %s owner for takeaway_rate_overrides reconcile: %v", taxRateAskEvent, err)
		return
	}
	if !found || pluginID != ownerID {
		return
	}
	if _, failed := reconcileTaxDeTakeawayOverridesOnActivate(ctx, db); failed {
		log.Printf("[plugins] reconcile takeaway_rate_overrides on activation of %s: failed, see prior log line", pluginID)
	}
}

// loadSampleData seeds the sample catalogue plus the sample customers and
// promo codes (every row is_sample_data = 1, removable from Settings → Data).
// After a successful catalogue seed it re-runs the German tax plugin's
// takeaway reconcile (ut-docs#167): the café items' dine-in/takeaway tax code
// lands long after the setup wizard's installBasePluginsForSetup may already
// have activated — and reconciled — that plugin. Both seeds are idempotent
// (INSERT OR IGNORE); the first error is returned after both were tried.
func loadSampleData(ctx context.Context, db *sql.DB) error {
	seedRepo := data.NewDemoSeedRepo(db)
	catErr := seedRepo.SeedDemoCatalogue(ctx)
	if catErr == nil {
		// ADR-0275: the sample café code and the sample items' links are
		// seeded for the UK; make them the shop's country's (even on a till
		// that has sold: they are sample data) BEFORE the add-only takeaway
		// reconcile below. An override entry an earlier load left at the
		// old rate is moved with the code (followStarterTakeawayOverrides).
		if country, rates, ok := starterTaxRatesFromSettings(ctx, db); ok {
			applyStarterTaxCodesAtSetup(ctx, db, common.RuntimeState{Country: country, TaxRateBP: rates.StandardBP}, "sample_data")
		}
		reconcileTaxDeTakeawayOverridesIfActive(ctx, db)
	}
	cpErr := seedRepo.SeedDemoCustomersPromos(ctx)
	if catErr != nil {
		return fmt.Errorf("seed sample catalogue: %w", catErr)
	}
	if cpErr != nil {
		return fmt.Errorf("seed sample customers/promos: %w", cpErr)
	}
	return nil
}

// sampleDataState reports the sample items present and whether the sample
// set counts as loaded. Loaded means sample items AND sample customers/
// promotions exist (ut-docs#3709 review S3): loadSampleData's seed steps
// are separate transactions, so a load that seeded the catalogue but failed
// on customers/promotions must be retryable instead of reading "already
// loaded" forever. Every step is INSERT OR IGNORE, so the retry re-runs all
// of them safely.
func sampleDataState(ctx context.Context, db *sql.DB) (items int, loaded bool, err error) {
	seedRepo := data.NewDemoSeedRepo(db)
	items, err = seedRepo.SampleItemCount(ctx)
	if err != nil {
		return 0, false, err
	}
	if items == 0 {
		return 0, false, nil
	}
	custPromo, err := seedRepo.SampleCustomerPromoCount(ctx)
	if err != nil {
		return items, false, err
	}
	return items, custPromo > 0, nil
}

// writeSampleDataResult renders POST /api/import/sample-data's outcome:
// the message plus the two next steps (catalog, sell screen). marker is a
// stable data- attribute (data-sample-loaded / data-sample-already) tests
// and e2e key on instead of translated text.
func writeSampleDataResult(w io.Writer, T func(string) string, marker, msg string) {
	fmt.Fprintf(w, `<div class="notice-block-success" role="status" %s="1"><p>%s</p><div class="import-sample-actions">`+
		`<a class="btn primary" href="/items">%s</a><a class="btn secondary" href="/">%s</a></div></div>`,
		marker, htmlEscape(msg), htmlEscape(T("import.sample.go_catalog")), htmlEscape(T("import.sample.start_selling")))
}

// writeSampleDataError tells the operator the load failed and what to do
// next, and puts the button back so they can try again.
func writeSampleDataError(w io.Writer, T func(string) string) {
	fmt.Fprintf(w, `<div class="notice-block-warn" role="alert"><p>%s</p></div>`+
		`<button type="button" class="btn primary" hx-post="/api/import/sample-data" hx-target="#sample-data-msg" hx-swap="innerHTML" hx-disabled-elt="this" data-testid="sample-data-load">%s</button>`,
		htmlEscape(T("import.sample.error")), htmlEscape(T("import.sample.load_btn")))
}

// reconcileTaxDeTakeawayOverridesIfActive runs the same add-only reconcile
// for a path that pins takeaway rates on tax codes while the German tax
// plugin may ALREADY be active — loading sample data (ut-docs#167,
// loadSampleData): the setup wizard installs the country's base plugins
// long before the shop loads sample data from /import, so a synchronous
// tax-de install has already reconciled without the demo café code. Installed-but-disabled or not installed: nothing to do now — the
// activation reconcile covers the code when the plugin is enabled or
// installed later. Best-effort: logs, never fails the caller.
func reconcileTaxDeTakeawayOverridesIfActive(ctx context.Context, db *sql.DB) {
	ownerID, active, found, err := takeawayRateOwner(ctx, db)
	if err != nil {
		log.Printf("[plugins] resolve the %s owner for takeaway_rate_overrides reconcile: %v", taxRateAskEvent, err)
		return
	}
	if !found || !active {
		return
	}
	if _, failed := reconcileTaxDeTakeawayOverridesOnActivate(ctx, db); failed {
		log.Printf("[plugins] reconcile takeaway_rate_overrides for %s: failed, see prior log line", ownerID)
	}
}

// zipMagic is the local-file-header signature every non-empty ZIP (a .bkp
// backup included) starts with; zipEmptyMagic is the end-of-central-
// directory signature an entirely empty ZIP starts with instead — sniffed
// so /api/import can auto-detect a .bkp upload alongside the existing CSV
// path with no separate route (ut-docs#511).
var zipMagic = []byte{'P', 'K', 0x03, 0x04}
var zipEmptyMagic = []byte{'P', 'K', 0x05, 0x06}

// sniffZipUpload peeks at the upload's first bytes to decide whether it
// looks like a ZIP (→ ParseBkp) or not (→ Parse, the CSV path), then seeks
// back to the start so the chosen parser reads the whole file from byte 0.
// multipart.File already implements io.Seeker (see catimport.ParseBkp's own
// doc comment), so this never needs to buffer the upload itself.
func sniffZipUpload(file multipart.File) (bool, error) {
	var buf [4]byte
	n, err := io.ReadFull(file, buf[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read upload header: %w", err)
	}
	if _, serr := file.Seek(0, io.SeekStart); serr != nil {
		return false, fmt.Errorf("reset upload after sniff: %w", serr)
	}
	if n < 4 {
		return false, nil
	}
	return bytes.Equal(buf[:], zipMagic) || bytes.Equal(buf[:], zipEmptyMagic), nil
}

// sniffLegacyXLSUpload mirrors sniffZipUpload's shape (read the header
// bytes, reset, never leave the upload's Seek position disturbed) but for
// the OLE2/CFBF signature a legacy binary .xls carries (ut-docs#1837 AC6)
// — only called once sniffZipUpload has already said "not a ZIP", so this
// never runs on an actual .xlsx/.bkp upload.
func sniffLegacyXLSUpload(file multipart.File) (bool, error) {
	var buf [8]byte
	n, err := io.ReadFull(file, buf[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read upload header: %w", err)
	}
	if _, serr := file.Seek(0, io.SeekStart); serr != nil {
		return false, fmt.Errorf("reset upload after sniff: %w", serr)
	}
	if n < 8 {
		return false, nil
	}
	return catimport.LooksLikeLegacyXLS(buf[:]), nil
}

// importNameRuleReasonFn is a seam so a test can reach the commit's own
// defence-in-depth mapping with the preview gate bypassed.
var importNameRuleReasonFn = importNameRuleReason

// importNameRuleReason applies the shared single-line name rule (the one
// every other entry point uses) to a row's item name, department and
// category, and returns the translated, field-specific reason for the first
// refusal, or "" when all pass. A blank value passes: blank name stays
// missing_name, blank department/category still means "none" (ut-docs#5908).
func importNameRuleReason(T func(string) string, it catimport.ImportItem) string {
	if _, err := data.CheckSingleLineName(it.Name); err != nil {
		return T("import.status.name_invalid_characters")
	}
	if _, err := data.CheckSingleLineName(it.Department); err != nil {
		return T("import.status.department_invalid_characters")
	}
	if _, err := data.CheckSingleLineName(it.Category); err != nil {
		return T("import.status.category_invalid_characters")
	}
	return ""
}

// translateImportIssue turns a catimport row-level Issue reason code into
// an operator-facing, translated message — catimport itself has no locale
// to translate into (ut-docs#303), so this is where the reason code plus
// its dynamic detail (e.g. the raw price string) becomes prose.
func translateImportIssue(T func(string) string, it catimport.ImportItem) string {
	switch it.Issue {
	case catimport.IssueMissingName:
		return T("import.status.missing_name")
	case catimport.IssueBadPrice:
		return fmt.Sprintf(T("import.status.bad_price"), it.IssueDetail)
	case catimport.IssueMissingNameAndBadPrice:
		return fmt.Sprintf(T("import.status.missing_name_and_bad_price"), it.IssueDetail)
	case catimport.IssueSourceDeleted:
		return T("import.status.source_deleted")
	case catimport.IssueNotSellable:
		return T("import.status.not_sellable")
	case catimport.IssueDuplicateSKUInFile:
		return T("import.status.duplicate_sku_in_file")
	default:
		// A reason code with no case here (catimport grew one this
		// switch doesn't know about yet) must never put machine text on
		// the operator's screen — the exact regression this card exists
		// to prevent (ut-docs#303 review).
		log.Printf("[import] unrecognised Issue reason code %q", it.Issue)
		return T("import.status.unknown_issue")
	}
}

// parseTimeImportWarnings composes the non-blocking warnings catimport
// already knows at parse time, in display order. The Preview and the
// commit loop both use it, so an operator sees on the Preview exactly what
// the commit will report (ut-docs#4520); commit-only warnings (photo
// decode/save, barcode attach conflict, stock) stay in the commit loop.
// Each one is warned, never silent — the same defect class as the
// dropped-barcode fix (ut-docs#293).
func parseTimeImportWarnings(T func(string) string, locale string, it catimport.ImportItem) []string {
	var warnings []string
	// The source referenced an image that never turned into usable bytes
	// (dangling path, no documents.zip, oversized entry) — the row still
	// imports with the placeholder icon (ut-docs#1223).
	if it.ImageIssue != "" {
		warnings = append(warnings, translateImageIssue(T, it.ImageIssue, it.ImageIssueRaw))
	}
	// The file carried a barcode value that matched none of the shop's
	// enabled symbologies (ADR-0059 Decision §3, ut-docs#936) — only
	// reachable once a shop has disabled the permissive catch-alls
	// (CODE128/INTERNAL_PLU). A barcode that did parse never reports one.
	if it.Barcode == "" && it.BarcodeIssue != "" {
		warnings = append(warnings, translateBarcodeIssue(T, it))
	}
	// A present-but-unparseable tax cell imports the row at the till's
	// default rate — compliance-sensitive (ut-docs#512).
	if it.TaxIssue != "" {
		warnings = append(warnings, translateTaxIssue(T, it.TaxIssue, it.TaxIssueRaw))
	}
	if it.TakeawayTaxIssue != "" {
		warnings = append(warnings, translateTaxIssue(T, it.TakeawayTaxIssue, it.TakeawayTaxIssueRaw))
	}
	// A reused source product number is de-duplicated with a suffix, not
	// dropped (ut-docs#1222, #1235) — the operator sees why it got "-2".
	if it.SKUIssue != "" {
		warnings = append(warnings, translateSKUIssue(T, it.SKUIssue, it.SKUIssueRaw, it.SKU))
	}
	// A present-but-invalid net quantity imports the item with none
	// (ut-docs#3403), which also drops the shelf label's unit price
	// (ut-docs#3391).
	if it.NetQuantityIssue != "" {
		warnings = append(warnings, translateNetQuantityIssue(T, it.NetQuantityIssue, it.NetQuantityIssueRaw))
	}
	// A present-but-invalid reorder level imports the item with none
	// (ut-docs#2084). A gift voucher never stores the field (the commit
	// skips it), so its invalid cell is noise (ut-docs#5959).
	if it.ReorderLevelIssue != "" && it.ItemType != catalogtypes.ItemTypeGiftVoucher {
		warnings = append(warnings, translateReorderLevelIssue(T, locale, it.ReorderLevelIssue, it.ReorderLevelIssueRaw))
	}
	// A tag the shared rules refuse is left out; the row and its other
	// tags still import (ut-docs#7870).
	for _, ti := range it.TagIssues {
		warnings = append(warnings, tagSkippedWarning(T, locale, ti.Label, data.TagErrorCode(ti.Err)))
	}
	return warnings
}

// translateBarcodeIssue is translateImportIssue's counterpart for the
// (non-blocking) BarcodeIssue reason code.
func translateBarcodeIssue(T func(string) string, it catimport.ImportItem) string {
	switch it.BarcodeIssue {
	case catimport.BarcodeIssueNoSymbologyMatch:
		return fmt.Sprintf(T("import.status.barcode_no_symbology_match"), it.BarcodeIssueRaw)
	case catimport.BarcodeIssueDuplicateItemNumber:
		return fmt.Sprintf(T("import.status.barcode_duplicate_item_number"), it.BarcodeIssueRaw)
	default:
		log.Printf("[import] unrecognised BarcodeIssue reason code %q", it.BarcodeIssue)
		return T("import.status.unknown_issue")
	}
}

// translateTaxIssue is translateBarcodeIssue's counterpart for the
// (non-blocking) tax-cell reason codes — one function serves both the
// dine-in and takeaway columns, since the message shape is the same.
func translateTaxIssue(T func(string) string, code, raw string) string {
	switch code {
	case catimport.TaxIssueUnparseable:
		return fmt.Sprintf(T("import.status.tax_unparseable"), raw)
	default:
		log.Printf("[import] unrecognised tax issue reason code %q", code)
		return T("import.status.unknown_issue")
	}
}

// translateSKUIssue is translateBarcodeIssue's counterpart for the
// (non-blocking) SKUIssue reason code (ut-docs#1222).
// sku is the number the row was renumbered to, named in the message so the
// operator can find the item later (ut-docs#1235).
func translateSKUIssue(T func(string) string, code, raw, sku string) string {
	switch code {
	case catimport.SKUIssueDuplicateInFile:
		return fmt.Sprintf(T("import.status.sku_reused_renumbered"), raw, sku)
	default:
		log.Printf("[import] unrecognised SKU issue reason code %q", code)
		return T("import.status.unknown_issue")
	}
}

// translateImageIssue is translateBarcodeIssue's counterpart for the
// (non-blocking) ImageIssue reason codes (ut-docs#1223).
func translateImageIssue(T func(string) string, code, raw string) string {
	switch code {
	case catimport.ImageIssueUnresolved:
		return fmt.Sprintf(T("import.status.image_unresolved"), raw)
	case catimport.ImageIssueTooLarge:
		return fmt.Sprintf(T("import.status.image_too_large"), raw)
	default:
		log.Printf("[import] unrecognised image issue reason code %q", code)
		return T("import.status.unknown_issue")
	}
}

// translateNetQuantityIssue is translateBarcodeIssue's counterpart for the
// (non-blocking) NetQuantityIssue reason code (ut-docs#3403). Composed from
// the catalog form's own translated "Net quantity" label plus the generic
// import-issue word, so every locale already has the text; raw is the
// file's own value and unit cells, so the operator sees exactly what was
// refused.
func translateNetQuantityIssue(T func(string) string, code, raw string) string {
	switch code {
	case catimport.NetQuantityIssueInvalid:
		return fmt.Sprintf("%s — %s: %s", T("import.status.unknown_issue"), T("catalog.net_quantity"), raw)
	default:
		log.Printf("[import] unrecognised net quantity issue reason code %q", code)
		return T("import.status.unknown_issue")
	}
}

// translateReorderLevelIssue is translateNetQuantityIssue's counterpart for
// ReorderLevelIssue (ut-docs#2084, #5959): a dedicated message saying the
// item was imported without the level, quoting the file's raw cell and the
// allowed range (from catalogrules). Both bounds are printed in the
// locale's digits but ungrouped: the message tells the operator to write
// the number without thousands separators, so it must not show any.
func translateReorderLevelIssue(T func(string) string, locale, code, raw string) string {
	switch code {
	case catimport.ReorderLevelIssueInvalid:
		return fmt.Sprintf(T("import.issue.reorder_level_invalid"), raw,
			httpx.LocalizeDigits("0", locale),
			httpx.LocalizeDigits(strconv.Itoa(catalogrules.MaxReorderLevel), locale))
	default:
		log.Printf("[import] unrecognised reorder level issue reason code %q", code)
		return T("import.status.unknown_issue")
	}
}

// minorToDecimal renders minor units as a plain decimal ("1.20") — the
// exact shape the importer's price parser reads back.
func minorToDecimal(minor int64, decimals int) string {
	if decimals <= 0 {
		return strconv.FormatInt(minor, 10)
	}
	div := int64(1)
	for range decimals {
		div *= 10
	}
	sign := ""
	if minor < 0 {
		sign, minor = "-", -minor
	}
	return fmt.Sprintf("%s%d.%0*d", sign, minor/div, decimals, minor%div)
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

// importCurrencyActor is the write-through actor of the import's currency
// confirmation (ut-docs#2979): the handler's flat import_export gate is its
// whole authorization, so the session user travels as an allowed actor.
func importCurrencyActor(r *http.Request) elevationCheck {
	return elevationCheck{Outcome: allowed, ActorID: getSessionUserID(r)}
}

// respondImportCurrencySaveError answers a failed currency switch or
// confirmation in the import handler's plain-text error shape: the
// write-through's own message and status when the main till refused or was
// away, otherwise the handler's generic 500.
func respondImportCurrencySaveError(w http.ResponseWriter, r *http.Request, T func(string) string, err error) {
	var ref *currencyRefusal
	if errors.As(err, &ref) {
		http.Error(w, ref.text(httpx.ResolveLocale(w, r)), http.StatusConflict)
		return
	}
	if errors.Is(err, common.ErrStateStale) {
		w.Header().Set("Retry-After", settingsRefreshingRetryAfter)
		http.Error(w, T(settingsRefreshingKey), http.StatusServiceUnavailable)
		return
	}
	if se, ok := settingsSyncFailure(err); ok {
		http.Error(w, settingsSyncMessage(r, w, se), settingsSyncStatus(se))
		return
	}
	log.Printf("[import] save currency confirmation: %v", err)
	http.Error(w, T("import.error.invalid_file"), http.StatusInternalServerError)
}

// retireSeededGiftVoucherItem (ut-docs#4399) removes the gift voucher item
// setup seeded once an import has created the shop's own, and returns its
// id and name, or "" when nothing was removed. The repository deletes it only if
// nothing has used it; the live cashier and kiosk baskets are memory-only,
// so they are checked here first, as for the delete_item directive. An
// item in a live basket is kept for now and retried by the next import.
// Best-effort: the imported rows are committed, so a failure is logged and
// the shop keeps both items.
func retireSeededGiftVoucherItem(ctx context.Context, d *common.Deps) (id, name string) {
	seededID, ok, err := data.NewCatalogRepo(d.Db).SeededGiftVoucherItemID(ctx)
	if err != nil {
		log.Printf("[import] seeded gift voucher item: %v", err)
		return "", ""
	}
	if !ok {
		return "", ""
	}
	if inBasket, err := itemInLiveBasket(ctx, d, seededID); err != nil || inBasket {
		if err != nil {
			log.Printf("[import] seeded gift voucher item: basket check: %v", err)
		}
		return "", ""
	}
	res, err := data.NewPOSRepo(d.Db).RetireSeededGiftVoucherItem(ctx)
	if err != nil {
		log.Printf("[import] seeded gift voucher item: %v", err)
		return "", ""
	}
	if !res.Removed {
		return "", ""
	}
	return res.ID, res.Name
}

// taxAutoInstallWelcomeChip is the chip on the welcome page the setup wizard
// lands on: only there, and only for a viewer who may open Settings.
func taxAutoInstallWelcomeChip(r *http.Request, d *common.Deps, welcome bool) *taxChipView {
	if !welcome || !canPerform(d, r, "settings") {
		return nil
	}
	return taxAutoInstallChipView(r.Context(), d, httpx.RequestLocale(r))
}

// tagSkippedWarning is the row warning for one tag an import left out
// (ut-docs#7870): the tag as the file wrote it, made safe to show, and why.
// code is a data.TagCode*. The reason is the item form's own sentence, so
// the import and the form never say different things about one rule.
func tagSkippedWarning(T func(string) string, locale, label, code string) string {
	var reason string
	switch code {
	case data.TagCodeTooMany:
		reason = fmt.Sprintf(T("catalog.tags.limit_items"), httpx.LocalizeDigits(strconv.Itoa(catalogrules.MaxTagsPerItem), locale))
	case data.TagCodeTooLong:
		reason = T("catalog.tags.too_long")
	case data.TagCodeReserved:
		reason = T("catalog.tags.reserved")
	case data.TagCodeVocabFull:
		reason = T("catalog.tags.vocab_full")
	default:
		reason = T("catalog.tags.bad_char")
	}
	return fmt.Sprintf(T("import.status.tag_skipped"), catalogrules.TagLabelForDisplay(label), reason)
}
