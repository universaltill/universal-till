package plugins

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

type MarketplaceInstaller struct {
	client         *marketplace.Client
	db             *sql.DB
	pluginBaseDir  string
	downloadTmpDir string
	verifier       *ManifestVerifier
	reporter       *MarketplaceReporter
}

type MarketplaceInstallRequest struct {
	ListingID  string
	Version    string
	TrustTier  string
	MerchantID string
	StoreID    string
	DeviceID   string
	DeviceArch string
	// IntentID, when set, is the marketplace install-intent this install is
	// fulfilling; each state transition is reported back to it (story 1-1).
	IntentID      string
	OnStateChange func(InstallLifecycleState)
	// CanonicalType is the listing's catalog type. On a channel that forbids
	// code plugins (App Store, ADR-0194) only an asset-only type is fetched at
	// all; an empty type is refused (fail closed) before any request is made.
	CanonicalType string
	// PreInstall, when set, runs on the VERIFIED manifest and the extracted
	// bundle directory, after Ed25519 verification, compatibility and the
	// executable check and BEFORE the live directory is touched or anything is
	// persisted or activated; an error aborts the install with nothing left
	// behind. It adds a gate to the one install path, it never replaces a
	// check (ADR-0172 §2.4, §3: the auto-installed tax plugin's eligibility
	// and first-load check).
	PreInstall PreInstallCheck
	// InstallInactive lands the plugin switched off inside the persist
	// transaction (InstallOptions.InstallInactive): the replica plugin sync
	// installing a listing its main till has off (ut-docs#6930). Same download,
	// same verification; only the persisted active state differs.
	InstallInactive bool
	// SkipActiveOwnerChecks: see InstallOptions.SkipActiveOwnerChecks; only
	// honoured with InstallInactive (replica plugin sync, ut-docs#6930).
	SkipActiveOwnerChecks bool
	// AdoptPaymentKeys: see InstallOptions.AdoptPaymentKeys (replica plugin
	// sync only, ut-docs#6928).
	AdoptPaymentKeys []string
	// ConsentedPermissions are the permissions a manager approved for an
	// UPDATE (ut-docs#8631). An update that would newly grant a permission
	// the installed version did not declare fails with
	// *PermissionConsentError, before anything is touched, unless every one
	// of them is listed here. Ignored on a fresh install.
	ConsentedPermissions []string
	// PermissionsPreApproved: the additional-till plugin sync follows the main
	// till, where a manager already approved the added permissions; the
	// additional till cannot ask. Set by that sync only, whether the plugin
	// lands switched on or off (independent of InstallInactive); audited
	// with source "main_till".
	PermissionsPreApproved bool
}

// PreInstallCheck is a caller's extra gate on a verified bundle: manifest is
// the signature-verified manifest, dir the extracted bundle (not yet in its
// final place).
type PreInstallCheck func(ctx context.Context, manifest *Manifest, dir string) error

type MarketplaceInstallResult struct {
	PluginID string
	Name     string
	Version  string
	// AlreadyInstalled: this very version was in place and nothing was done.
	AlreadyInstalled bool
}

func NewMarketplaceInstaller(cfg *config.Config, client *marketplace.Client, db *sql.DB) (*MarketplaceInstaller, error) {
	if cfg == nil {
		return nil, fmt.Errorf("marketplace config is required")
	}
	verifier, err := NewManifestVerifier(cfg.Marketplace.PublicKey)
	if err != nil {
		return nil, err
	}
	return &MarketplaceInstaller{
		client:         client,
		db:             db,
		pluginBaseDir:  paths.Plugins(),
		downloadTmpDir: paths.Plugins("tmp"),
		verifier:       verifier,
		reporter:       NewMarketplaceReporter(cfg.Marketplace.EndpointURL, cfg.Marketplace.UploadToken),
	}, nil
}

// emitState notifies the caller's OnStateChange callback and reports the state
// to the marketplace install-intent (when IntentID is set).
func (i *MarketplaceInstaller) emitState(ctx context.Context, req MarketplaceInstallRequest, state InstallLifecycleState, errDetail string) {
	if req.OnStateChange != nil {
		req.OnStateChange(state)
	}
	i.reporter.Report(ctx, req.IntentID, state, errDetail)
}

// ackDownload best-effort reports a download's outcome back to the
// marketplace (ut-docs#2381) so ut-cloud's per-download accounting/metrics
// populate and the single-use token gets consumed instead of just expiring.
// downloadErr is the error DownloadManager.Download itself returned (nil on
// success). Callers invoke this via `go i.ackDownload(...)` — fire-and-
// forget, never awaited: a hung/blackholed ack endpoint must not add
// latency to an install/download call that would otherwise return in
// milliseconds (independent review on ut-docs#2381 measured a synchronous
// call here — even reusing the terminal-report defer's own precedented
// context.Background()-with-timeout shape below — blocking
// DownloadToStore's own HTTP handler for up to 15s despite that handler's
// r.Context() already having been cancelled). Being async also means this
// can never change the caller's own download/install result even in
// principle — an ack failure is logged and swallowed, nothing more.
func (i *MarketplaceInstaller) ackDownload(listingID, version, token string, downloadErr error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req := &marketplace.AckDownloadRequest{
		PluginID:      listingID,
		Version:       version,
		Token:         token,
		Success:       downloadErr == nil,
		FailureReason: ackFailureReason(downloadErr),
	}
	if err := i.client.AckDownload(ctx, req); err != nil {
		logging.L().Warnf("[MarketplaceInstaller] ack download for %s: %v", listingID, err)
	}
}

// ackFailureReason maps a download error to a coarse, safe-to-transmit
// reason string for AckDownload's FailureReason — never the raw error
// text. DownloadManager.Download wraps the underlying HTTP client error,
// which stringifies the FULL request URL: the marketplace-issued
// pre-signed bundle URL, complete with its signature/SAS query parameters
// (independent review finding on ut-docs#2381) — that string must not
// travel verbatim into an ack request body sent to a third party.
func ackFailureReason(downloadErr error) string {
	switch {
	case downloadErr == nil:
		return ""
	case errors.Is(downloadErr, errChecksumMismatch):
		return "checksum_mismatch"
	case errors.Is(downloadErr, context.Canceled):
		return "download_canceled"
	case errors.Is(downloadErr, context.DeadlineExceeded):
		return "download_timeout"
	default:
		// ut-docs#7996: an *ArtifactHTTPError stays download_failed on
		// purpose — ut-cloud's knownAckFailureReasons would bucket new
		// values as "other"; a code-based reason is a ut-cloud follow-up.
		return "download_failed"
	}
}

func (i *MarketplaceInstaller) Install(ctx context.Context, req MarketplaceInstallRequest) (result *MarketplaceInstallResult, err error) {
	if i == nil || i.client == nil || i.db == nil {
		return nil, fmt.Errorf("marketplace installer not configured")
	}
	// Before anything else, so not even the intent report leaves the till: a
	// code listing is never fetched on appstore (ADR-0194).
	if err := RefuseCodeCanonicalType(req.CanonicalType); err != nil {
		return nil, err
	}
	// Report the terminal state to the marketplace intent: active on success,
	// failed (with the error) otherwise. i is non-nil past the guard above.
	defer func() {
		// Best-effort terminal report on a FRESH context: the install ctx may be
		// cancelled precisely when we most want the failed report to land (F1).
		// Report only to the marketplace here (not emitState) — the caller's
		// OnStateChange for terminal states is handled after Install returns with
		// complete data, so calling it here would double-write partial data (F2).
		rCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err != nil {
			i.reporter.Report(rCtx, req.IntentID, InstallStateFailed, err.Error())
		} else {
			i.reporter.Report(rCtx, req.IntentID, InstallStateActive, "")
		}
	}()
	if !i.verifier.HasPublicKey() {
		return nil, fmt.Errorf("marketplace public key not configured")
	}
	if strings.TrimSpace(req.ListingID) == "" {
		return nil, fmt.Errorf("listing_id is required")
	}
	if strings.TrimSpace(req.MerchantID) == "" {
		return nil, fmt.Errorf("merchant_id is required")
	}
	if strings.TrimSpace(req.StoreID) == "" {
		return nil, fmt.Errorf("store_id is required")
	}
	if strings.TrimSpace(req.DeviceID) == "" {
		return nil, fmt.Errorf("device_id is required")
	}
	if strings.TrimSpace(req.DeviceArch) == "" {
		req.DeviceArch = runtime.GOOS + "/" + runtime.GOARCH
	}
	// One install per listing at a time, download through install. A cloud
	// directive and a manual install of the same listing used to share
	// tmp/<listing>.part and delete each other's file (ut-docs#6975). Taken
	// before the first state report; the second caller waits, then (same
	// version, still installed) returns the first one's result.
	unlock, lerr := lockListing(ctx, i.downloadTmpDir, req.ListingID)
	if lerr != nil {
		return nil, lerr
	}
	defer unlock()

	i.emitState(ctx, req, InstallStateDownloading, "")

	tokenResp, err := i.client.IssueDownloadToken(ctx, &marketplace.IssueDownloadTokenRequest{
		PluginID:   req.ListingID,
		Version:    req.Version,
		MerchantID: req.MerchantID,
		StoreID:    req.StoreID,
		DeviceID:   req.DeviceID,
		DeviceArch: req.DeviceArch,
	})
	if err != nil {
		return nil, tokenRefusal(err)
	}
	if strings.TrimSpace(tokenResp.BundleURL) == "" || strings.TrimSpace(tokenResp.ChecksumSHA256) == "" || strings.TrimSpace(tokenResp.Signature) == "" || strings.TrimSpace(tokenResp.Token) == "" {
		return nil, fmt.Errorf("marketplace download metadata is incomplete")
	}

	bundleURL, err := i.client.ResolveURL(tokenResp.BundleURL)
	if err != nil {
		return nil, err
	}

	if prev, ok := i.alreadyInstalled(ctx, req, tokenResp.Version); ok {
		logging.L().Infof("[MarketplaceInstaller] listing %s already installed at %s: nothing to do", req.ListingID, prev.Version)
		prev.AlreadyInstalled = true
		return prev, nil
	}

	downloadMgr := NewDownloadManager(i.downloadTmpDir)
	downloadResult, err := downloadMgr.Download(ctx, &DownloadRequest{
		URL:              bundleURL,
		PluginID:         req.ListingID,
		ExpectedChecksum: tokenResp.ChecksumSHA256,
		MaxSizeBytes:     200 * 1024 * 1024,
	})
	go func(listingID, version, token string, downloadErr error) {
		defer logging.RecoverAndLog("plugins.ackDownload")
		i.ackDownload(listingID, version, token, downloadErr)
	}(req.ListingID, tokenResp.Version, tokenResp.Token, err)
	if err != nil {
		_ = downloadMgr.CleanupPartFile(req.ListingID)
		return nil, err
	}
	defer downloadMgr.CleanupPartFile(req.ListingID)

	i.emitState(ctx, req, InstallStateInstalling, "")

	res, err := i.installBundleFile(ctx, bundleInstallSpec{
		BundlePath:            downloadResult.FilePath,
		ListingID:             req.ListingID,
		Checksum:              tokenResp.ChecksumSHA256,
		Signature:             tokenResp.Signature,
		SourceURL:             tokenResp.BundleURL,
		TrustTier:             req.TrustTier,
		DeviceArch:            req.DeviceArch,
		PreInstall:            req.PreInstall,
		InstallInactive:       req.InstallInactive,
		SkipActiveOwnerChecks: req.SkipActiveOwnerChecks,
		AdoptPaymentKeys:      req.AdoptPaymentKeys,
		NeverBack:             strings.TrimSpace(req.Version) == "",

		ConsentedPermissions:   req.ConsentedPermissions,
		PermissionsPreApproved: req.PermissionsPreApproved,
	})
	if err != nil {
		return nil, err
	}
	rememberInstalled(i.downloadTmpDir, req.ListingID, res)
	return res, nil
}

// installedListings remembers, per tmp dir + listing, the last successful
// install of this process so a second request for the same version (cloud
// directive racing a manual install, or a redelivered directive) is a no-op.
// Verified against the DB before use, so a stale entry can never mask an
// uninstall. One small entry per listing ever installed: bounded.
var installedListings sync.Map // string -> MarketplaceInstallResult

// listingLocks serialises Install/DownloadToStore/InstallFromStore per
// listing (ut-docs#6975). Entries are never removed: one mutex per listing.
var listingLocks sync.Map // string -> chan struct{} (capacity 1)

func listingKey(tmpDir, listingID string) string {
	return filepath.Clean(tmpDir) + "\x00" + listingID
}

// lockListing takes the per-listing lock and returns its unlock. Waiting
// honours ctx: a cancelled caller stops queueing behind a long download.
// Not reentrant: never call another function that locks the same listing.
func lockListing(ctx context.Context, tmpDir, listingID string) (func(), error) {
	v, _ := listingLocks.LoadOrStore(listingKey(tmpDir, listingID), make(chan struct{}, 1))
	ch := v.(chan struct{})
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func rememberInstalled(tmpDir, listingID string, res *MarketplaceInstallResult) {
	if res != nil {
		installedListings.Store(listingKey(tmpDir, listingID), *res)
	}
}

// alreadyInstalled reports a prior successful install of this listing at
// exactly `version` that is still present (and active, unless this request
// installs inactive). Requests with a pre-install gate or payment-key
// adoption always run in full.
func (i *MarketplaceInstaller) alreadyInstalled(ctx context.Context, req MarketplaceInstallRequest, version string) (*MarketplaceInstallResult, bool) {
	if version == "" || req.PreInstall != nil || len(req.AdoptPaymentKeys) > 0 {
		return nil, false
	}
	v, ok := installedListings.Load(listingKey(i.downloadTmpDir, req.ListingID))
	if !ok {
		return nil, false
	}
	prev := v.(MarketplaceInstallResult)
	if prev.Version != version {
		return nil, false
	}
	repo := data.NewPluginRepo(i.db)
	cur, found, err := repo.GetInstalledPluginVersion(ctx, prev.PluginID)
	if err != nil || !found || cur != version {
		return nil, false
	}
	// A release revoked since install must still be refused by the full
	// path (ut-docs#5658), never waved through as "already installed".
	if CheckNotRevoked(ctx, repo, nil, prev.PluginID, version) != nil {
		return nil, false
	}
	if !req.InstallInactive {
		if _, active, err := repo.GetActivePluginVersion(ctx, prev.PluginID); err != nil || !active {
			return nil, false
		}
	}
	return &prev, true
}

// bundleInstallSpec describes a verified-download bundle to install.
type bundleInstallSpec struct {
	BundlePath string // local .tar.gz path (checksum already verified)
	ListingID  string
	Checksum   string // marketplace-issued sha256 (hex)
	Signature  string // marketplace-issued manifest signature (hex)
	SourceURL  string
	TrustTier  string
	DeviceArch string
	PreInstall PreInstallCheck
	// InstallInactive: see MarketplaceInstallRequest.InstallInactive.
	InstallInactive bool
	// SkipActiveOwnerChecks: see MarketplaceInstallRequest.SkipActiveOwnerChecks.
	SkipActiveOwnerChecks bool
	// AdoptPaymentKeys: see InstallOptions.AdoptPaymentKeys (replica plugin
	// sync only, ut-docs#6928).
	AdoptPaymentKeys []string
	// ConsentedPermissions, PermissionsPreApproved: see
	// MarketplaceInstallRequest (ut-docs#8631).
	ConsentedPermissions   []string
	PermissionsPreApproved bool
	// NeverBack: nobody asked for this exact version, so it must not replace
	// a newer installed one (ut-docs#8865).
	NeverBack bool
}

// installBundleFile extracts, verifies (signature, compatibility, executable)
// and installs a plugin bundle that was downloaded from the marketplace. It is
// shared by the direct install path and the store download->install flow.
func (i *MarketplaceInstaller) installBundleFile(ctx context.Context, spec bundleInstallSpec) (*MarketplaceInstallResult, error) {
	// Re-verify the bundle file's actual on-disk bytes against the
	// marketplace-issued checksum before extracting anything. Cheap and
	// redundant for the direct-download path (DownloadManager.Download
	// already streamed-checksummed it moments earlier) but load-bearing for
	// the staged path (DownloadToStore -> GetStoreDownload ->
	// InstallFromStore), where the file may have sat on disk since download
	// with only an os.Stat re-check — this is what actually closes the
	// swapped-staged-file window (ut-docs#2241).
	if err := i.verifier.VerifyArtifact(spec.BundlePath, spec.Checksum); err != nil {
		return nil, fmt.Errorf("verify bundle file: %w", err)
	}

	extractDir := filepath.Join(i.downloadTmpDir, "extract-"+sanitizePathSegment(spec.ListingID))
	if err := os.RemoveAll(extractDir); err != nil {
		return nil, fmt.Errorf("cleanup extract dir: %w", err)
	}
	defer os.RemoveAll(extractDir)

	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return nil, fmt.Errorf("create extract dir: %w", err)
	}
	if err := extractMarketplaceTarGz(spec.BundlePath, extractDir); err != nil {
		return nil, fmt.Errorf("extract plugin bundle: %w", err)
	}

	manifestPath := filepath.Join(extractDir, "manifest.json")
	verification, err := i.verifier.VerifyManifest(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("verify manifest: %w", err)
	}
	manifest := verification.Manifest
	if manifest == nil {
		return nil, fmt.Errorf("verify manifest: manifest missing")
	}
	// ADR-0169: a cloud-hosted plugin (type `channel`) runs in the ut-cloud
	// channel host, never on a till. Refused before anything is installed.
	if err := manifest.RefuseOnTill(); err != nil {
		return nil, err
	}
	// App Store channel (ADR-0194): backstop on the verified manifest's own
	// runtime, before the live dir is touched.
	if err := RefuseCodeRuntime(manifest.Runtime); err != nil {
		return nil, err
	}
	// ADR-0280: a report plugin needs Local Plus (the cloud refuses the
	// download too; this is the till's own check, offline included).
	if err := i.refuseReportBelowPlan(ctx, manifest); err != nil {
		return nil, err
	}
	if manifest.Signature != spec.Signature {
		return nil, fmt.Errorf("signature mismatch between marketplace metadata and manifest")
	}
	if manifest.ArtifactHash != "" && normalizeMarketplaceChecksum(manifest.ArtifactHash) != spec.Checksum {
		return nil, fmt.Errorf("manifest artifact hash does not match marketplace checksum")
	}
	if err := i.verifier.VerifyCompatibility(manifest, spec.DeviceArch); err != nil {
		return nil, err
	}
	if err := refuseOnOlderTill(manifest, buildinfo.Version); err != nil {
		return nil, err
	}
	executable := manifest.Executable
	if executable == "" {
		executable = strings.TrimPrefix(manifest.Entrypoint, "./")
	}
	if manifest.Entrypoint == "" && executable != "" {
		manifest.Entrypoint = "./" + strings.TrimPrefix(executable, "./")
	}
	// Asset-only plugins (runtime "none", e.g. themes) ship no executable.
	// WASM modules must exist but are not native executables (no +x bit).
	switch manifest.Runtime {
	case "none":
	case "wasm":
		if _, err := os.Stat(filepath.Join(extractDir, executable)); err != nil {
			return nil, fmt.Errorf("wasm module not found: %s", executable)
		}
	default:
		if err := i.verifier.VerifyExecutable(extractDir, executable); err != nil {
			return nil, err
		}
	}

	if err := refuseMissingFunctions(manifest, extractDir); err != nil {
		return nil, err
	}

	// The caller's extra gate (ADR-0172 §2.4/§3), still before the live
	// directory is touched: a refusal leaves nothing behind.
	if spec.PreInstall != nil {
		if err := spec.PreInstall(ctx, manifest, extractDir); err != nil {
			return nil, err
		}
	}

	// id and version become directory names; VerifyManifest already checks
	// both, re-checked here right at the join (ut-docs#2891).
	if err := validatePluginID(manifest.ID); err != nil {
		return nil, err
	}
	if err := validatePluginVersion(manifest.Version); err != nil {
		return nil, err
	}
	// Held until return, like Rollback: the live dir replace below and its
	// PersistManifest must not interleave with a Rollback, StoreVersion or
	// uninstall of the same plugin (ut-docs#3273). No caller holds it here.
	defer lockPluginTree(i.pluginBaseDir, manifest.ID)()

	// Refuse a revoked release before the live dir is touched, so a refused
	// re-install of an installed version keeps its files (ut-docs#5658).
	// PersistManifest re-checks as the backstop.
	if err := CheckNotRevoked(ctx, data.NewPluginRepo(i.db), nil, manifest.ID, manifest.Version); err != nil {
		return nil, fmt.Errorf("persist plugin manifest: %w", err)
	}
	if spec.NeverBack {
		if err := i.refuseGoingBack(ctx, manifest); err != nil {
			return nil, err
		}
	}

	// The permission names declared before this install (an update), read
	// before PersistManifest adds the new ones: installGrantsPermission
	// grants a permission only on its first declaration, so an update keeps
	// the operator's grant/revoke state (ut-docs#4145, ADR-0153 Decision 5).
	// Unreadable → treat everything as already declared, so nothing is
	// granted (fail closed; the operator grants on the settings page).
	previousPerms, prevErr := ListPluginPermissions(ctx, i.db, manifest.ID)
	if prevErr != nil {
		logging.L().Warnf("[MarketplaceInstaller] read existing permissions of %s: %v", manifest.ID, prevErr)
	}
	previouslyDeclared := make(map[string]bool, len(previousPerms))
	for _, p := range previousPerms {
		previouslyDeclared[p.Name] = true
	}
	// A fresh install that fails after PersistManifest is undone, or its
	// ungranted rows would make the retry treat every permission as already
	// declared and grant nothing (ut-docs#4145 review M1). Unreadable →
	// assume installed, so a failure never deletes an existing plugin.
	_, installedBefore, err := data.NewPluginRepo(i.db).GetInstalledPluginVersion(ctx, manifest.ID)
	if err != nil {
		installedBefore = true
	}
	undoFreshInstall := func() {
		if installedBefore {
			return
		}
		if err := UninstallPlugin(context.WithoutCancel(ctx), i.db, manifest.ID); err != nil {
			logging.L().Warnf("[MarketplaceInstaller] undo failed install of %s: %v", manifest.ID, err)
		}
	}
	// ut-docs#8631: an update must not widen the plugin's access silently.
	// The permissions it would newly grant need a manager's approval; without
	// it the update stops here, before the live directory, the database or
	// the grants are touched, so the old version and its grants stay.
	addedPerms := permissionsNeedingConsent(manifest, previouslyDeclared, prevErr, installedBefore)
	if len(addedPerms) > 0 && !spec.PermissionsPreApproved && !consentCovers(addedPerms, spec.ConsentedPermissions) {
		return nil, &PermissionConsentError{PluginID: manifest.ID, Version: manifest.Version, Added: addedPerms}
	}

	// Own-database migrations (ADR-0121 4) run from the verified extract tree
	// (its archive digest was checked above) before the live dir is touched:
	// a failure leaves the old version and its DB exactly as they were.
	fromVersion, _, fvErr := data.NewPluginRepo(i.db).GetInstalledPluginVersion(ctx, manifest.ID)
	if fvErr != nil {
		fromVersion = ""
	}
	dataUpgrade, err := migrateDataForInstall(ctx, manifest, extractDir, fromVersion)
	if err != nil {
		return nil, err
	}
	installOK := false
	defer func() {
		if !installOK {
			undoDataMigration(dataUpgrade, manifest.ID)
		}
	}()

	finalDir := filepath.Join(i.pluginBaseDir, manifest.ID, manifest.Version)
	if err := os.RemoveAll(finalDir); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("clean existing plugin dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(finalDir), 0o755); err != nil {
		return nil, fmt.Errorf("create plugin parent dir: %w", err)
	}
	if err := os.Rename(extractDir, finalDir); err != nil {
		return nil, fmt.Errorf("move verified plugin into place: %w", err)
	}

	// PersistManifest runs first (and validates — ADR-0031's payment key/name
	// checks among others) before any catalog row is written: it own an
	// EnsureCatalogEntry step covering the plugins(id,version) FK, so a
	// rejected manifest never leaves a catalog row behind (ut-docs#16 — the
	// prior order left an orphan plugin_catalog row on a rejected install,
	// since EnsureCatalogEntry's ON CONFLICT DO NOTHING is a no-op once
	// upsertCatalogEntry had already written the row).
	if err := PersistManifest(ctx, i.db, manifest, InstallOptions{
		InstalledFromURL:      spec.SourceURL,
		SHA256:                spec.Checksum,
		TrustLevel:            marketplaceTrustTier(spec.TrustTier),
		Uploader:              "marketplace",
		InstallInactive:       spec.InstallInactive,
		SkipActiveOwnerChecks: spec.SkipActiveOwnerChecks,
		AdoptPaymentKeys:      spec.AdoptPaymentKeys,
	}); err != nil {
		_ = os.RemoveAll(finalDir)
		return nil, fmt.Errorf("persist plugin manifest: %w", err)
	}

	if err := i.upsertCatalogEntry(ctx, manifest, spec.SourceURL, spec.Checksum, spec.Signature); err != nil {
		_ = os.RemoveAll(finalDir)
		undoFreshInstall()
		return nil, fmt.Errorf("persist plugin catalog entry: %w", err)
	}

	// Marketplace installs are Ed25519-verified and their manifest (including
	// the permission set) passed marketplace review, so grant the declared
	// permissions. Menu entries and capabilities gate on granted permissions;
	// without this, installed pages never surface in the menu. Manual imports
	// stay ungranted for the operator to approve. What an update grants
	// follows installGrantsPermission (ut-docs#4145, ADR-0153 Decision 5).
	GrantDeclaredPermissions(ctx, i.db, manifest, previouslyDeclared, prevErr)
	if len(addedPerms) > 0 {
		auditPermissionConsent(ctx, i.db, manifest.ID, fromVersion, manifest.Version, addedPerms, spec.PermissionsPreApproved)
	}

	installOK = true
	return &MarketplaceInstallResult{
		PluginID: manifest.ID,
		Name:     manifest.Name,
		Version:  manifest.Version,
	}, nil
}

func extractMarketplaceTarGz(archivePath, destDir string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()

	gzReader, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer gzReader.Close()

	tarReader := tar.NewReader(gzReader)
	// Same decompression-bomb cap as the manual importer: bundle files are
	// size-capped at download time, but decompressed output was unbounded.
	budget := &extractBudget{remaining: maxExtractedPluginBytes}
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}

		target, isRoot, err := archiveEntryTarget(destDir, header.Name, header.Typeflag == tar.TypeDir)
		if err != nil {
			return err
		}
		if isRoot {
			continue
		}

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			outFile, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_RDWR, os.FileMode(header.Mode))
			if err != nil {
				return err
			}
			if err := budget.copy(outFile, tarReader); err != nil {
				outFile.Close()
				return err
			}
			if err := outFile.Close(); err != nil {
				return err
			}
		}
	}
}

func normalizeMarketplaceChecksum(value string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(value)), "sha256:")
}

func sanitizePathSegment(value string) string {
	replacer := strings.NewReplacer("/", "-", "\\", "-", ":", "-")
	return replacer.Replace(value)
}

// marketplaceTrustTier maps the catalogue's trust tier to the local
// plugins.trust_level label (ut-docs#6549). Official listings are signed by
// the same marketplace key after first-party approval, so official, verified,
// trusted and approved are all "trusted"; anything else (unverified, empty,
// unknown) is "untrusted". Never "system": that is reserved for layouts built
// into the till. The label is display-only; permissions are granted separately.
func marketplaceTrustTier(tier string) string {
	return MarketplaceTrustLevel(tier)
}

// MarketplaceTrustLevel is the installer's tier → plugins.trust_level mapping
// (marketplaceTrustTier), for a reader that labels an installed plugin from
// the catalogue the same way an install would record it.
func MarketplaceTrustLevel(tier string) string {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "official", "verified", "trusted", "approved":
		return "trusted"
	}
	return "untrusted"
}

func (i *MarketplaceInstaller) upsertCatalogEntry(ctx context.Context, manifest *Manifest, bundleURL, checksum, signature string) error {
	return data.NewPluginRepo(i.db).UpsertCatalogEntry(ctx, data.CatalogUpsertRow{
		ID:            manifest.ID,
		Version:       manifest.Version,
		Name:          manifest.Name,
		Description:   manifest.Description,
		Author:        manifest.Author,
		Website:       manifest.Website,
		Runtime:       manifest.Runtime,
		Entrypoint:    manifest.Entrypoint,
		PackageURL:    bundleURL,
		SHA256:        checksum,
		Signature:     signature,
		MinPOSVersion: manifest.MinPOSVersion,
		PublishedAt:   time.Now().UTC().Format(time.RFC3339),
	})
}

// installGrantsPermission is the marketplace install-grant rule for an
// install or update. A permission the plugin already declared keeps its
// stored state, so an operator's revoke (or a grant they made by hand)
// survives every update and same-version reinstall (ut-docs#4145). Only a
// first declaration is granted, except ADR-0153 Decision 5's ungranted set
// (amends ADR-0006): ai.tools.write:*, ai.tool.provide,
// ai.tool.provide.write, and ai.send.* on a plugin that does not declare
// ai.agent (a tool plugin) — the admin grants those on the plugin's
// settings page — device:tap_to_pay (ADR-0198 3.1), which a manager grants in
// Settings > Tap to Pay, and net:payment_broker on a plugin with no payment
// entry (ADR-0198 amendment, owner 2026-12-23). "First declaration" is per permission row: a version that
// drops a permission prunes its row, and a later version that declares it
// again counts as a first declaration (accepted: the re-declaring manifest
// passed marketplace review again). An uninstall drops the rows, so a
// fresh install grants again. A plugin first imported manually (rows
// stored ungranted) and later installed from the marketplace keeps those
// rows ungranted too: the operator grants them on the settings page.
func installGrantsPermission(m *Manifest, perm string, previouslyDeclared bool) bool {
	switch {
	case previouslyDeclared:
		return false
	case perm == AIToolProvidePermission, perm == AIToolProvideWritePermission,
		strings.HasPrefix(perm, AIToolsWritePermissionPrefix):
		return false
	case strings.HasPrefix(perm, AISendPermissionPrefix):
		return slices.Contains(m.Permissions, AIAgentPermission)
	case perm == CloudRecordsPermission:
		// ADR-0270 §2: only a release signed by the first-party publisher key.
		// Nobody else gets it on install; a manager cannot grant it by hand
		// to another plugin either (the upload gate re-checks at use).
		return IsFirstPartyRelease(m)
	case perm == TapDevicePermission:
		// ADR-0198 3.1 (ut-docs#6458): inserted ungranted; a manager grants
		// it explicitly (audited) on Settings > Tap to Pay.
		return false
	case perm == BrokerNetPermission:
		// ADR-0198 amendment (owner 2026-12-23): granted at install to a
		// plugin that declares a payment entry (a card machine or provider
		// plugin); the install screen names it in plain words and the
		// install is the audited approval. Any other plugin keeps it
		// ungranted. A row that is already there (an older install, a
		// manual import, a revoked grant) is never granted here: a manager
		// allows it with the "Allow" card on Settings > Payments > Card
		// readers (internal/pages/payment_connect_allow.go). That holds
		// while the row exists: a version that drops the permission prunes
		// the row, and a later version that declares it again is a first
		// declaration (see above) and is granted. THE ONE PLACE
		// this rule lives, pinned by
		// TestInstallGrantsPermission_BrokerGrantedOnlyWithAPaymentEntry.
		return m != nil && m.declaresPaymentEntry()
	}
	return true
}

// declaresPaymentEntry: the manifest has an entry of type payment.
func (m *Manifest) declaresPaymentEntry() bool {
	for _, e := range m.Entries {
		if e.Type == "payment" {
			return true
		}
	}
	return false
}

// refuseReportBelowPlan refuses a declarative report plugin on a plan below Local Plus,
// read from the till's cached entitlement (offline grace included).
func (i *MarketplaceInstaller) refuseReportBelowPlan(ctx context.Context, manifest *Manifest) error {
	if !manifest.IsDeclarativeReport() {
		return nil
	}
	plan := entitlement.EffectivePlan(ctx, data.NewSettingsRepo(i.db), time.Now())
	if !entitlement.PlanAtLeast(plan, entitlement.Plan(ReportPlanFloor)) {
		return ErrReportNeedsPlan
	}
	return nil
}
