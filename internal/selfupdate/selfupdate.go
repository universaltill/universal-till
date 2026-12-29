// Package selfupdate applies an in-place update for any install whose tree is
// writable by the running user: it downloads the latest release for this
// OS/arch, verifies its SHA-256 against the release checksums, swaps the
// binary + web/ assets (keeping a backup for rollback), and re-execs. A
// Windows installer install instead runs the release's signed installer
// through a detached helper (wininstaller.go, ut-docs#160). It refuses to run
// for a non-writable install — e.g. a .deb install whose postinstall left the
// tree root-owned — or a portable Windows zip, where a reinstall is the right
// path instead. A .deb install IS self-updatable once its tree is
// service-user-owned (ut-docs#151's `chown -R pos:pos /opt/unitill`).
//
// Data lives in the stable data dir (internal/paths), separate from the install
// dir, so a swap never touches the shop's database.
package selfupdate

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/releasesig"
	"github.com/universaltill/universal-till/internal/releasesource"
	"github.com/universaltill/universal-till/internal/updates"
)

// applyMu serializes Apply: the swap sequence below (rename exe→.bak, remove
// any stale .bak, move the new binary into place) has no atomicity across
// steps, so two concurrent callers — the manual "Update now" button and the
// unattended scheduler (ut-docs#79) now both call Apply — could interleave
// and delete each other's only backup mid-rename, leaving the install with no
// binary at all (ut-docs#79 review finding). A second caller fails fast
// instead of queuing, since queuing would just download+verify+swap again
// moments later for no benefit.
var applyMu sync.Mutex

// releaseSource is where this build downloads updates from: the build-time
// buildinfo.ReleasesBaseURL (ut-docs#4080), never UT_UPDATE_RELEASES_URL. It
// is a var purely as a test seam: tests point it at a local httptest server so
// no test ever talks to the real GitHub API.
var releaseSource = releasesource.Build

// Test seams. Production code never changes these; tests do, so that the full
// Apply flow can run hermetically against a temp-dir "install" without ever
// touching the real running binary or re-exec'ing the test process (a real
// syscall.Exec would replace the test binary mid-run).
var (
	osExecutable = os.Executable
	reexecFn     = reexec
	reexecDelay  = 1500 * time.Millisecond
	// goarch is a test seam for runtime.GOARCH, shared between Supported()
	// (gates whether "Update now" ever appears) and applyMacApp
	// (macapp_darwin.go, the click-time Intel refusal) so both use one
	// source of truth for "is this an Intel Mac" instead of two vars that
	// could drift apart. Declared here (not macapp_darwin.go) because
	// Supported() needs it on every platform's build, not just darwin's.
	goarch = runtime.GOARCH
	// hostGOOS is a test seam for runtime.GOOS in the install-shape
	// decisions (Supported, and which Apply path runs), so the Windows
	// installer flow is tested on every OS (ut-docs#160).
	hostGOOS = runtime.GOOS
)

// beforeRestart runs concurrently with Apply's flush-delay sleep — started
// as soon as Apply schedules its re-exec, not after the delay — and is
// always fully complete before the re-exec itself, giving the caller a
// chance to cleanly stop anything an exec of THIS process alone won't reach
// — specifically hardware-plugin child processes (internal/plugins.Supervisor),
// which are not reparented, cancelled or signalled by an exec of their
// parent (ut-docs#1616). No-op by default: a caller with nothing to clean up
// (e.g. every test in this package) never needs to set it.
var beforeRestart = func(context.Context) {}

// SetBeforeRestart registers the hook above. Call once at startup — from
// internal/app.Run, the only place that holds the plugin Supervisor —
// before any HTTP handler can reach Apply(). A nil fn resets to the no-op
// default.
func SetBeforeRestart(fn func(context.Context)) {
	if fn == nil {
		fn = func(context.Context) {}
	}
	beforeRestart = fn
}

// ErrApplyInProgress means another update is already being applied (ut-docs#5274).
var ErrApplyInProgress = errors.New("an update is already being applied")

// ErrUnsupported means this install type updates via a native mechanism.
var ErrUnsupported = errors.New("in-app update isn't available for this install; run the installer (a portable Windows zip) or reinstall (this install's directory isn't self-update-writable)")

// ErrFileMissing means the release exists, but not (yet) with the file this
// till would install (ut-docs#8981).
var ErrFileMissing = errors.New("this till's file is not in the release")

func init() { updates.SetReleaseFiles(ownReleaseFiles) }

// ownReleaseFiles names the release files this install could take for a
// version (any one is enough), so internal/updates offers a release only when
// one of them is in it (ut-docs#8981). The names are the ones the install
// paths below look for; an install that cannot update itself gets the file
// its owner would install by hand. nil: not known, or a store updates it, and
// the version is shown as before. Empty: releases have no file for this system
// (an Intel Mac, 32-bit Linux on ARM), and the till says so.
func ownReleaseFiles(version string) []string {
	switch hostGOOS {
	case "windows":
		return []string{windowsSetupName(version)}
	case "ios":
		return nil
	case "android":
		// The names SelfUpdateActivity downloads (android/app/build.gradle.kts).
		switch goarch {
		case "arm64":
			return []string{"unitill-pos-android-arm64-latest.apk"}
		case "arm":
			return []string{"unitill-pos-android-armv7-latest.apk"}
		}
		return []string{"unitill-pos-android-latest.apk"}
	}
	// What .goreleaser.yaml and release.yml build besides the above.
	switch hostGOOS + "/" + goarch {
	case "darwin/arm64", "linux/amd64", "linux/arm64":
	default:
		return []string{}
	}
	exe, err := osExecutable()
	if err != nil {
		return nil
	}
	if hostGOOS == "darwin" && appBundlePath(exe) != "" {
		return []string{macDmgName(version)}
	}
	if hostGOOS == "linux" && strings.HasPrefix(exe, "/usr/") {
		return []string{fmt.Sprintf("unitill-pos_%s_linux_%s.deb", version, goarch)}
	}
	return []string{archiveFileName(version, hostGOOS, goarch)}
}

func macDmgName(version string) string {
	return fmt.Sprintf("unitill-pos-%s-macOS-arm64.dmg", version)
}

func archiveFileName(version, goos, arch string) string {
	return fmt.Sprintf("unitill-pos_%s_%s_%s.tar.gz", version, goos, arch)
}

// Supported reports whether Apply can run for this build/install.
func Supported() bool {
	exe, err := osExecutable()
	if err != nil {
		return false
	}
	if !supportedFor(exe, hostGOOS) {
		return false
	}
	// Windows: the signed installer does the update, so the install must be
	// one it made (ut-docs#160).
	if hostGOOS == "windows" {
		return windowsInstallerInstall(exe)
	}
	// A macOS .app updates the whole bundle via the .dmg (applyMacApp handles
	// its own privilege/relaunch path), so it isn't gated on plain
	// dir-writability. A *portable* darwin binary outside a bundle still does
	// the tar.gz swap below, so it needs a writable dir just like linux.
	if hostGOOS == "darwin" && appBundlePath(exe) != "" {
		return macAppBundleSupported(goarch)
	}
	// The real precondition for a portable unix install: Apply's swaps are
	// renames within (a) the binary's directory — for the binary + its .bak —
	// and (b) the server's working directory — for the on-disk web/ override,
	// which the server resolves cwd-relative, NOT next to the binary (the Pi
	// kiosk runs /opt/unitill/bin/unitill-pos with cwd=/opt/unitill and web at
	// /opt/unitill/web). Both must be writable by the service user, or Apply
	// would fail — or worse, half-complete — mid-swap. Checking this directly,
	// instead of guessing from the path, is what lets a service-writable
	// /opt/unitill kiosk install self-update while a root-owned one honestly
	// reports "no in-app update" rather than the old kiosk dead-end
	// (board ut-docs#147).
	if !dirWritable(filepath.Dir(exe)) {
		return false
	}
	if cwd, err := os.Getwd(); err == nil && cwd != filepath.Dir(exe) && !dirWritable(cwd) {
		return false
	}
	return true
}

// LinuxInstallUnwritable reports whether this is a linux install whose shape
// could self-update (not apt's /usr prefix, a locatable binary) but whose
// binary directory or working directory the till can't write — the one case
// "reinstall the .deb" fixes, since its postinstall restores the ownership
// (ut-docs#2733, #151). Every other reason Supported() says no gets the
// generic message instead. Probes the disk like Supported() does.
func LinuxInstallUnwritable() bool {
	if hostGOOS != "linux" {
		return false
	}
	exe, err := osExecutable()
	if err != nil || !supportedFor(exe, hostGOOS) {
		return false
	}
	if !dirWritable(filepath.Dir(exe)) {
		return true
	}
	cwd, err := os.Getwd()
	return err == nil && cwd != filepath.Dir(exe) && !dirWritable(cwd)
}

// DownloadLinkActionable reports whether a user on this OS can get the new
// version themselves by clicking a website download link — the single
// source of truth shared by the Settings-page fallback
// (internal/pages/update_api.go's updateUnavailableHTML) and the
// status-bar chip (web/ui/layouts/base.html) so the two never drift into
// separately-maintained copies of the same check (ut-docs#159). Windows and
// macOS are windowed desktop OSes with a browser — actionable. A unix kiosk
// is fullscreen with no browser chrome, so a website link there is a dead
// end (ut-docs#147/#159): false.
func DownloadLinkActionable(goos string) bool {
	return goos == "windows" || goos == "darwin"
}

// DownloadLinkActionableNow is DownloadLinkActionable for the running
// process's own GOOS — the zero-arg form template funcs need (mirrors
// Supported()'s own zero-arg-wrapping-runtime.GOOS pattern below).
func DownloadLinkActionableNow() bool {
	return DownloadLinkActionable(runtime.GOOS)
}

// InstallBridgeAvailable reports whether the native shell around this build
// can drive the OS package installer on the operator's behalf. Today that is
// Android only: the Go core ships as a native library inside the APK and only
// the package installer may replace an app's own code, so Supported() is
// false there by design — but MainActivity.KioskBridge.installUpdate() can
// hand a downloaded APK to that installer, which is a real update path and
// not the dead end an unsupported unix kiosk has.
//
// One owner for the predicate, deliberately (ut-docs#1534 review): both the
// updateinstallbridge template func (via httpx.UpdateInstallBridge) and
// internal/pages/update_api.go's updateUnavailableHTML branch on it, and
// keeping the two "in step" by comment alone is exactly how the Settings page
// and the status chip drifted apart in the first place.
func InstallBridgeAvailable(goos string) bool {
	return goos == "android"
}

// InstallBridgeAvailableNow is InstallBridgeAvailable for the running
// process's own GOOS — the zero-arg form template funcs need, same shape as
// DownloadLinkActionableNow above.
func InstallBridgeAvailableNow() bool {
	return InstallBridgeAvailable(runtime.GOOS)
}

// supportedFor is the OS/location POLICY gate (pure, no filesystem access):
// which install shapes can *ever* self-update. The final writability
// precondition is applied by Supported(), not here.
func supportedFor(exe, goos string) bool {
	switch goos {
	case "windows":
		// The release's signed installer, run by a detached helper once this
		// process has stopped (wininstaller.go, ut-docs#160). Supported()
		// adds the precondition: an installer install, not a portable zip.
		return true
	case "android", "ios":
		// Neither has a real self-update mechanism. Apply() only ever fetches
		// a unitill-pos_<version>_<goos>_<arch>.tar.gz archive (or, on darwin,
		// a .dmg via applyMacApp); no such archive is published for
		// android/ios (their release job attaches an .apk, nothing a self-swap
		// can use), so "Update now" here would fail with a confusing "no
		// release archive" error. False makes the status bar fall back to the
		// plain download link instead (same as Windows). A real mobile
		// updater (fetch the .apk, launch the package-install intent) is a
		// feature to build later.
		return false
	case "darwin":
		// A macOS .app updates via the .dmg (whole-bundle replace + relaunch),
		// handled by applyMacApp — always location-eligible.
		return true
	}
	// apt/dpkg owns the /usr system prefix — never self-swap there (its
	// domain). /opt/unitill is NOT blocklisted: the Pi kiosk installs there as
	// the service user and self-updates fine; the old blanket /opt block was
	// the bug behind the kiosk dead-end (ut-docs#147). Whether this particular
	// install can actually be swapped is decided by dirWritable in Supported().
	if strings.HasPrefix(exe, "/usr/") {
		return false
	}
	return true
}

// dirWritable reports whether dir can be written by the current process — the
// precondition for the rename-based binary swap in Apply. It probes by
// creating and removing a temp file, which honours ownership, ACLs and
// read-only mounts more reliably than inspecting the mode bits. A non-existent
// or non-writable directory returns false.
func dirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".unitill-uptest-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// macAppBundleSupported reports whether a macOS .app-bundle install can
// self-update via the .dmg whole-bundle replace (applyMacApp). Only arm64
// dmgs are ever published (.goreleaser.yaml + the macos-app release job both
// build arm64 only) — an Intel Mac must never see the "Update now" button,
// only the plain download-page chip (the same treatment a portable Windows zip
// gets, ut-docs#152), since clicking it would only ever fail at
// applyMacApp's own Intel refusal (macapp_darwin.go) with a confusing
// "no macOS .dmg" style error.
func macAppBundleSupported(arch string) bool {
	return arch == "arm64"
}

// appBundlePath returns the path of the enclosing macOS .app bundle when the
// executable runs inside one (…/Something.app/Contents/MacOS/binary), else "".
func appBundlePath(exe string) string {
	const marker = ".app/Contents/MacOS/"
	if i := strings.Index(exe, marker); i != -1 {
		return exe[:i+len(".app")]
	}
	return ""
}

type ghAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

type ghRelease struct {
	TagName string    `json:"tag_name"`
	Assets  []ghAsset `json:"assets"`

	// src is the release source the metadata was fetched from; its trusted
	// asset host gates every download (requireTrusted).
	src releasesource.Source
}

// requireTrusted refuses any listed asset URL off the build's trusted
// release host (ut-docs#4080). "" is skipped: the callers' existing
// fail-closed "no checksums.txt" checks handle a missing one.
func (r *ghRelease) requireTrusted(urls ...string) error {
	for _, u := range urls {
		if u != "" && !r.src.AssetTrusted(u) {
			return fmt.Errorf("%w: %s", releasesource.ErrUntrustedAsset, u)
		}
	}
	return nil
}

// integrityAssetURLs are the listed URLs verifiedChecksums will fetch
// (checksums.txt and its signature); they are host-checked like the artifact.
func (r *ghRelease) integrityAssetURLs() []string {
	var out []string
	for _, a := range r.Assets {
		if a.Name == "checksums.txt" || a.Name == releasesig.SigAsset {
			out = append(out, a.URL)
		}
	}
	return out
}

// requireTrustedRelease refuses the artifact and the integrity assets when any
// is off the trusted release host, before anything is downloaded (ut-docs#4080).
func (r *ghRelease) requireTrustedRelease(artifactURL string) error {
	return r.requireTrusted(append([]string{artifactURL}, r.integrityAssetURLs()...)...)
}

// Apply downloads the latest release, verifies it, swaps the binary + web/, and
// schedules a re-exec of the new binary. It returns after the swap is staged;
// the process re-execs a moment later so the caller's HTTP response can flush.
func Apply(ctx context.Context) error { return ApplyVersion(ctx, "") }

// releaseVersionRe is what ApplyVersion accepts: a dotted release number,
// optionally v-prefixed — nothing that could steer the tag URL elsewhere.
var releaseVersionRe = regexp.MustCompile(`^v?[0-9]+(\.[0-9]+){1,3}$`)

// ApplyVersion is Apply for one exact release (ut-docs#2738): an additional
// till installs its main till's version, never "latest", which could run it
// ahead of its main till. It is fetched from GitHub's /releases/tags/v<version>
// — never from the main till — with the same checksum, backup and rollback.
// A version that is not newer than this build is refused before any network
// call: never a downgrade. "" means the latest release (Apply).
func ApplyVersion(ctx context.Context, version string) error {
	return applyVersion(ctx, version, nil)
}

// ApplyVersionWhenIdle is ApplyVersion for an unattended caller (the replica
// follow and the nightly update, ut-docs#2738 review): it downloads and
// verifies exactly as ApplyVersion, then blocks until idle() reports that no
// sale is open before swapping anything, and re-checks before the restart.
// The check before the download is not enough — a sale can start while the
// release downloads, and the restart would destroy its in-memory basket.
func ApplyVersionWhenIdle(ctx context.Context, version string, idle func() bool) error {
	return applyVersion(ctx, version, idle)
}

// restartIdlePoll is how often a held restart re-checks idle (a test seam).
var restartIdlePoll = 2 * time.Second

// waitIdle blocks until idle() is true (nil: at once) or ctx ends.
func waitIdle(ctx context.Context, idle func() bool) error {
	for idle != nil && !idle() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(restartIdlePoll):
		}
	}
	return nil
}

func applyVersion(ctx context.Context, version string, idle func() bool) error {
	version = strings.TrimSpace(version)
	if version != "" {
		if !releaseVersionRe.MatchString(version) {
			return fmt.Errorf("not a release version: %q", version)
		}
		version = strings.TrimPrefix(version, "v")
		if !updates.Newer(version, buildinfo.Version) {
			return fmt.Errorf("v%s is not newer than this build (v%s)", version, buildinfo.Version)
		}
		// ut-docs#6958: before applyMu and any download.
		if !updates.SchemaSafe(version, buildinfo.Version) {
			return fmt.Errorf("v%s: %w (running build v%s is a pre-release)", version, updates.ErrNewerData, buildinfo.Version)
		}
	}
	// windowsHandover: a Windows update already handed to the installer
	// helper outlives applyMu (wininstaller.go).
	if windowsHandover.Load() || !applyMu.TryLock() {
		return ErrApplyInProgress
	}
	defer applyMu.Unlock()
	defer stopStaging()()
	progressBegin()
	return runApplyLocked(ctx, version, idle)
}

// applyLockedFn is a test seam (nil-free in production) for applyLocked.
var applyLockedFn = applyLocked

// runApplyLocked runs the apply and always ends the progress record, also on
// a panic (recorded as a generic failure, then re-raised unchanged).
func runApplyLocked(ctx context.Context, version string, idle func() bool) (err error) {
	done := false
	defer func() {
		if !done {
			progressEnd(errors.New("update failed unexpectedly"))
			return
		}
		progressEnd(err)
	}()
	err = applyLockedFn(ctx, version, idle)
	done = true
	return err
}

// PrepareApply is the manual caller's two-step Apply (ut-docs#7799): it
// refuses at once with ErrApplyInProgress, else takes the apply lock and
// resets the progress record before returning, so the first status poll
// sees "checking", not an old failure. run performs the apply and releases
// the lock; call it exactly once. idle is ApplyVersionWhenIdle's (nil: at
// once): nothing is swapped and nothing restarts until it is true.
func PrepareApply(ctx context.Context, idle func() bool) (run func() error, err error) {
	if windowsHandover.Load() || !applyMu.TryLock() {
		return nil, ErrApplyInProgress
	}
	release := stopStaging()
	progressBegin()
	return func() error {
		defer applyMu.Unlock()
		defer release()
		return runApplyLocked(ctx, "", idle)
	}, nil
}

// applyLocked is the apply proper; the caller holds applyMu.
func applyLocked(ctx context.Context, version string, idle func() bool) error {
	if !Supported() {
		return ErrUnsupported
	}
	exe, err := osExecutable()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}

	// macOS .app: replace the whole bundle from the .dmg and relaunch, instead
	// of swapping the inner (signed) binary with an unsigned archive one.
	if hostGOOS == "windows" {
		return applyWindowsInstaller(ctx, exe, version, idle)
	}
	if hostGOOS == "darwin" {
		if app := appBundlePath(exe); app != "" {
			return applyMacApp(ctx, app, version, idle)
		}
	}
	installDir := filepath.Dir(exe)
	// The server resolves its on-disk web/ override relative to its working
	// directory (registerStatic → filepath.Join("web","public")), which is NOT
	// necessarily the binary's directory: the Pi kiosk runs
	// /opt/unitill/bin/unitill-pos with WorkingDirectory=/opt/unitill and web
	// at /opt/unitill/web. Swap web/ where the server actually reads it, or a
	// self-update silently serves stale /public assets over the freshly-swapped
	// binary's newer embedded ones (ut-docs#148). For a flat portable install
	// cwd == installDir, so this is unchanged there.
	webBase := webBaseDir(installDir)

	rel, err := fetchRelease(ctx, version)
	if err != nil {
		return err
	}
	version = strings.TrimPrefix(rel.TagName, "v")

	archiveName := archiveFileName(version, runtime.GOOS, runtime.GOARCH)
	archiveURL := ""
	for _, a := range rel.Assets {
		if a.Name == archiveName {
			archiveURL = a.URL
		}
	}
	if archiveURL == "" {
		return fmt.Errorf("no release archive for %s/%s (%s): %w", runtime.GOOS, runtime.GOARCH, archiveName, ErrFileMissing)
	}
	// Trusted release host first (ut-docs#4080), then the integrity root (ADR-0178): the signed checksums, before any download.
	if err := rel.requireTrustedRelease(archiveURL); err != nil {
		return err
	}
	checksums, err := verifiedChecksums(ctx, rel)
	if err != nil {
		return err
	}

	// Download + verify the archive.
	tmp, err := os.MkdirTemp("", "ut-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	// The expected hash comes from the verified checksums: look it up before
	// the download, so a missing entry fails closed without any transfer.
	want, err := checksums.lookup(archiveName)
	if err != nil {
		return err
	}
	archivePath := filepath.Join(tmp, archiveName)
	if err := downloadVerified(ctx, archiveURL, archivePath, want); err != nil {
		return wrapDownload("download", err)
	}

	return installArchive(ctx, exe, webBase, archivePath, tmp, version, idle)
}

// installArchive swaps in an already verified release archive: the second
// half of applyLocked, shared with InstallStagedWhenIdle (ut-docs#8493).
func installArchive(ctx context.Context, exe, webBase, archivePath, tmp, version string, idle func() bool) error {
	log := logging.L()
	installDir := filepath.Dir(exe)
	// Extract to a staging dir (contains the new binary + web/).
	stage := filepath.Join(tmp, "stage")
	if err := extractTarGz(archivePath, stage); err != nil {
		return installErr(fmt.Errorf("extract: %w", err))
	}
	newBin := filepath.Join(stage, filepath.Base(exe))
	newWeb := filepath.Join(stage, "web")
	if _, err := os.Stat(newBin); err != nil {
		return installErr(fmt.Errorf("update archive missing %s", filepath.Base(exe)))
	}

	// An unattended caller (ApplyVersionWhenIdle) waits here, verified and
	// staged but with nothing swapped, until no sale is open: the old process
	// must never serve the new web/ assets to an open sale, nor restart under
	// it (ut-docs#2738 review). applyMu stays held, so a second target can't
	// re-swap meanwhile; a shutdown cancels ctx and leaves the install as is.
	if err := waitIdle(ctx, idle); err != nil {
		return fmt.Errorf("waiting for no open sale: %w", err)
	}
	// waitIdle does not look at ctx on an idle till: never swap while the
	// app is stopping.
	if err := ctx.Err(); err != nil {
		return err
	}

	// Swap the binary (rename = atomic on the same fs; keep a .bak for rollback).
	bak := exe + ".bak"
	_ = os.Remove(bak)
	if err := os.Rename(exe, bak); err != nil {
		return installErr(fmt.Errorf("back up current binary: %w", err))
	}
	if err := moveFile(newBin, exe); err != nil {
		_ = os.Rename(bak, exe) // rollback
		return installErr(fmt.Errorf("install new binary: %w", err))
	}
	_ = os.Chmod(exe, 0o755)

	// Swap web/ if the archive shipped it (keep a backup, best-effort).
	swappedWeb := ""
	if _, err := os.Stat(newWeb); err == nil {
		curWeb := filepath.Join(webBase, "web")
		swappedWeb = curWeb
		webBak := curWeb + ".bak"
		_ = os.RemoveAll(webBak)
		if _, err := os.Stat(curWeb); err == nil {
			_ = os.Rename(curWeb, webBak)
		}
		if err := moveDir(newWeb, curWeb); err != nil {
			// Roll web back; the binary is new but web mismatched — restore old.
			_ = os.RemoveAll(curWeb)
			_ = os.Rename(webBak, curWeb)
			_ = os.Remove(exe)
			_ = os.Rename(bak, exe)
			return installErr(fmt.Errorf("install new web assets: %w", err))
		}
	}

	// Prove the new binary can start on this machine before anything
	// restarts into it (ut-docs#2759): a wrong-arch, corrupt or unrunnable
	// build would otherwise take the till offline (exec fails → systemd
	// respawns a binary that cannot start). Put the old one back instead.
	if serr := smokeRunFn(exe, version); serr != nil {
		if rerr := rollbackSwap(exe, swappedWeb); rerr != nil {
			log.Errorf("[selfupdate] restoring the previous version failed: %v", rerr)
		}
		msg := cannotStartMsg(version, buildinfo.Version, serr)
		log.WarnProblemf(ProblemKeyUpdateFailed, "%s", msg)
		return installErr(fmt.Errorf("update v%s could not start on this till; kept version v%s: %w", version, buildinfo.Version, serr))
	}

	// Record what was swapped in, so the new image can confirm it is running
	// and the old one can report "restart pending" (ut-docs#2759). Best
	// effort: a failed write only loses that reporting, never the update.
	if err := writePending(installDir, version, time.Now()); err != nil {
		log.Warnf("[selfupdate] could not record the pending restart: %v", err)
	}

	log.Infof("[selfupdate] updated to v%s — restarting", version)
	// Re-exec the new binary shortly, so the HTTP response can flush first.
	// beforeRestart runs CONCURRENTLY with this delay, not after it
	// (ut-docs#1616 review finding, same fix as internal/procrestart):
	// stopping hardware plugins can itself take real time, and running it
	// sequentially after reexecDelay would push the re-exec later than
	// callers assume. Apply() is unreachable on an unsupported platform (the
	// !Supported() check above already returned). restartInto falls back to
	// the service manager when exec fails, and the watchdog raises a Problem
	// if this process is somehow still alive afterwards (ut-docs#2759).
	plan := newRestartPlan(exe, version, swappedWeb)
	plan.idle = idle
	go func(p restartPlan) {
		defer logging.RecoverAndLog("selfupdate.restartInto")
		restartInto(p)
	}(plan)
	go func(p restartPlan) {
		defer logging.RecoverAndLog("selfupdate.restartWatchdog")
		restartWatchdog(p)
	}(plan)
	return nil
}

// webBaseDir is where the server reads web/: its working directory.
func webBaseDir(installDir string) string {
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return installDir
}

// LatestVersionURL and related helpers -------------------------------------

// fetchRelease reads one release's metadata: /releases/tags/v<version>, or
// /releases/latest when version is "" (ut-docs#2738).
func fetchRelease(ctx context.Context, version string) (*ghRelease, error) {
	src, err := releaseSource()
	if err != nil {
		return nil, fmt.Errorf("self-update: %w", err)
	}
	url := src.LatestURL()
	if version != "" {
		url = src.TagURL(version)
	}
	body, err := fetchSmall(ctx, StepRelease, url, "application/vnd.github+json", 1<<20)
	if err != nil {
		// Keep the text followErrorCode classifies by ("releases API" prefix).
		var se *StepError
		var hs *httpStatusError
		if errors.As(err, &se) && errors.As(se.Err, &hs) {
			se.Err = fmt.Errorf("releases API: HTTP %d", hs.code)
		}
		return nil, err
	}
	var rel ghRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, err
	}
	// On "latest", never move to an older release (a rolled-back or
	// replayed "latest" must not downgrade a till; ADR-0178 section 8).
	if version == "" {
		tag := strings.TrimPrefix(rel.TagName, "v")
		if tag == buildinfo.Version {
			return nil, errors.New("already on the latest version")
		}
		if !updates.Newer(tag, buildinfo.Version) {
			return nil, fmt.Errorf("v%s is not newer than this build (v%s)", tag, buildinfo.Version)
		}
		if !updates.SchemaSafe(tag, buildinfo.Version) {
			return nil, fmt.Errorf("v%s: %w (running build v%s is a pre-release)", tag, updates.ErrNewerData, buildinfo.Version)
		}
	} else {
		// The asset names and checksum lines are all derived from the
		// response's tag, so it must be the one asked for (ADR-0178 s1).
		// Classified "release" by followErrorCode (the "releases API" prefix).
		if rel.TagName != "v"+version {
			return nil, fmt.Errorf("releases API answered tag %q for v%s", rel.TagName, version)
		}
		if version == buildinfo.Version {
			return nil, errors.New("already on the latest version")
		}
	}
	rel.src = src
	return &rel, nil
}

func verifySHA256(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		return &checksumMismatchError{got: got, want: want}
	}
	return nil
}

// checksumMismatchError is a finished file whose SHA-256 is not the one the
// signed checksums.txt lists.
type checksumMismatchError struct{ got, want string }

func (e *checksumMismatchError) Error() string {
	return fmt.Sprintf("checksum mismatch: got %s want %s", e.got, e.want)
}

// extractLimit caps how many bytes a single archive entry may extract to
// (zip-bomb guard). A var so tests can exercise the limit without writing
// half-gigabyte fixtures.
var extractLimit int64 = 512 << 20

// archiveEntryTarget resolves an archive entry name to its path under dst,
// refusing anything that escapes it. A directory entry naming the root itself
// ("./", as `tar -C dir -czf x.tgz .` writes first) reports isRoot so the
// caller skips it; any other entry naming the root is refused (ut-docs#4565,
// mirrors internal/plugins' archiveEntryTarget from ut-docs#4563).
func archiveEntryTarget(dst, name string, isDir bool) (target string, isRoot bool, err error) {
	root := filepath.Clean(dst)
	target = filepath.Join(root, name)
	if target == root {
		if isDir {
			return "", true, nil
		}
		return "", false, fmt.Errorf("unsafe path in archive: %s", name)
	}
	if !strings.HasPrefix(target, root+string(os.PathSeparator)) {
		return "", false, fmt.Errorf("unsafe path in archive: %s", name)
	}
	return target, false, nil
}

func extractTarGz(src, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		// Guard against path traversal.
		target, isRoot, err := archiveEntryTarget(dst, hdr.Name, hdr.Typeflag == tar.TypeDir)
		if err != nil {
			return err
		}
		if isRoot {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(hdr.Mode)&0o777)
			if err != nil {
				return err
			}
			// Read one byte past the cap so an over-limit entry fails loudly
			// instead of silently truncating (a truncated binary would pass
			// the swap — the archive checksum covers the .tar.gz, not the
			// extracted files).
			n, err := io.Copy(out, io.LimitReader(tr, extractLimit+1))
			out.Close()
			if err != nil {
				return err
			}
			if n > extractLimit {
				return fmt.Errorf("archive entry %s exceeds the %d-byte extraction limit", hdr.Name, extractLimit)
			}
		}
	}
}

// moveFile / moveDir fall back to copy+remove across filesystems.
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func moveDir(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return moveFile(p, target)
	})
}
