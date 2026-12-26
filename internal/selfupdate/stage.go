package selfupdate

// Stage early, install later (ut-docs#8493): the release is downloaded and
// verified into the data directory whenever it appears, so the install in the
// update window needs no network. This slice covers the release-archive
// installs (Linux, Pi, portable macOS).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/diskspace"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/releasesig"
	"github.com/universaltill/universal-till/internal/updates"
)

// diskProbe is a test seam.
var diskProbe = diskspace.Probe

const stageMetaName = "staged.json"

var stageDirFn = func() string { return paths.Data("updates") }

type stageMeta struct {
	Version string `json:"version"`
}

// stageMu guards the stage folder. It is separate from applyMu so a download
// in the background never makes a manual "Update now" answer "in progress".
var stageMu sync.Mutex

var stageCancel struct {
	sync.Mutex
	fn      context.CancelFunc
	waiting int
}

// stopStaging cancels a running Stage and holds the stage folder until the
// returned func is called. An apply calls it before it starts.
func stopStaging() (release func()) {
	stageCancel.Lock()
	stageCancel.waiting++
	if stageCancel.fn != nil {
		stageCancel.fn()
	}
	stageCancel.Unlock()
	stageMu.Lock()
	stageCancel.Lock()
	stageCancel.waiting--
	stageCancel.Unlock()
	return stageMu.Unlock
}

// StageSupported reports whether this install can stage a release.
func StageSupported() bool {
	if !Supported() || hostGOOS == "windows" {
		return false
	}
	if hostGOOS == "darwin" {
		exe, err := osExecutable()
		return err == nil && appBundlePath(exe) == ""
	}
	return true
}

func stagedArchive(version string) string {
	name := fmt.Sprintf("unitill-pos_%s_%s_%s.tar.gz", version, runtime.GOOS, runtime.GOARCH)
	return filepath.Join(stageDirFn(), version, name)
}

// StagedVersion is the release waiting to be installed, if it is complete and
// newer than this build. It does not hash anything; InstallStagedWhenIdle does.
func StagedVersion() (string, bool) {
	b, err := os.ReadFile(filepath.Join(stageDirFn(), stageMetaName))
	if err != nil {
		return "", false
	}
	var m stageMeta
	if json.Unmarshal(b, &m) != nil || !releaseVersionRe.MatchString(m.Version) {
		return "", false
	}
	if !updates.Newer(m.Version, buildinfo.Version) || !updates.SchemaSafe(m.Version, buildinfo.Version) {
		return "", false
	}
	if _, err := os.Stat(stagedArchive(m.Version)); err != nil {
		return "", false
	}
	return m.Version, true
}

// DiscardStaged removes whatever is staged.
func DiscardStaged() {
	release := stopStaging()
	defer release()
	_ = os.RemoveAll(stageDirFn())
}

// Stage downloads and verifies the latest release without installing it, and
// returns its version. It changes nothing outside the stage folder. A partial
// download stays on disk and is resumed by the next call.
func Stage(ctx context.Context) (string, error) { return stageRelease(ctx, "") }

// StageVersion is Stage for one exact release (ut-docs#8493 slice 5): an
// additional till stages its main till's version early, never "latest",
// which could run it ahead of its main till. Same refusals as ApplyVersion:
// a version that is not newer than this build, or not safe for its data,
// is refused before any network call.
func StageVersion(ctx context.Context, version string) (string, error) {
	version = strings.TrimSpace(version)
	if !releaseVersionRe.MatchString(version) {
		return "", fmt.Errorf("not a release version: %q", version)
	}
	version = strings.TrimPrefix(version, "v")
	if !updates.Newer(version, buildinfo.Version) {
		return "", fmt.Errorf("v%s is not newer than this build (v%s)", version, buildinfo.Version)
	}
	if !updates.SchemaSafe(version, buildinfo.Version) {
		return "", fmt.Errorf("v%s: %w (running build v%s is a pre-release)", version, updates.ErrNewerData, buildinfo.Version)
	}
	return stageRelease(ctx, version)
}

func stageRelease(ctx context.Context, tag string) (string, error) {
	if !StageSupported() {
		return "", ErrUnsupported
	}
	if !stageMu.TryLock() {
		return "", ErrApplyInProgress
	}
	defer stageMu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stageCancel.Lock()
	if stageCancel.waiting > 0 {
		stageCancel.Unlock()
		return "", context.Canceled
	}
	stageCancel.fn = cancel
	stageCancel.Unlock()
	defer func() {
		stageCancel.Lock()
		stageCancel.fn = nil
		stageCancel.Unlock()
	}()
	v, err := stage(ctx, tag)
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		return "", context.Canceled
	}
	return v, err
}

func stage(ctx context.Context, tag string) (string, error) {
	rel, err := fetchRelease(ctx, tag)
	if err != nil {
		return "", err
	}
	version := strings.TrimPrefix(rel.TagName, "v")
	if !releaseVersionRe.MatchString(version) {
		return "", fmt.Errorf("not a release version: %q", version)
	}
	if v, ok := StagedVersion(); ok && v == version {
		return v, nil
	}
	archivePath := stagedArchive(version)
	name := filepath.Base(archivePath)
	url, size := "", int64(0)
	for _, a := range rel.Assets {
		if a.Name == name {
			url, size = a.URL, a.Size
		}
	}
	if url == "" {
		return "", fmt.Errorf("no release archive for %s/%s (%s)", runtime.GOOS, runtime.GOARCH, name)
	}
	if err := rel.requireTrustedRelease(url); err != nil {
		return "", err
	}
	checksums, body, sig, err := fetchVerifiedChecksums(ctx, rel)
	if err != nil {
		return "", err
	}
	want, err := checksums.lookup(name)
	if err != nil {
		return "", err
	}

	root := stageDirFn()
	// The release already staged stays until this one is complete, so a
	// failed download still leaves something to install.
	previous, _ := StagedVersion()
	if err := pruneStage(version, previous); err != nil {
		return "", err
	}
	dir := filepath.Dir(archivePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create update folder: %w", err)
	}
	// The archive, its extraction and the .bak copies all need room.
	part := archivePath + ".part"
	need := uint64(max(size, 0)) * 4
	if fi, err := os.Stat(part); err == nil {
		need -= min(uint64(fi.Size()), uint64(max(size, 0)))
	}
	if u, err := diskProbe(dir); err == nil && size > 0 && u.Free < need {
		return "", installErr(fmt.Errorf("not enough free disk space for v%s", version))
	}
	if err := downloadVerified(ctx, url, part, want); err != nil {
		return "", wrapDownload("download", err)
	}
	if err := os.Rename(part, archivePath); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "checksums.txt"), body, 0o600); err != nil {
		return "", err
	}
	if len(sig) > 0 {
		if err := os.WriteFile(filepath.Join(dir, releasesig.SigAsset), sig, 0o600); err != nil {
			return "", err
		}
	}
	meta, err := json.Marshal(stageMeta{Version: version})
	if err != nil {
		return "", err
	}
	// Written last: without it the folder does not count as staged.
	// Renamed into place: a cut write must not lose the previous stage.
	tmpMeta := filepath.Join(root, stageMetaName+".tmp")
	if err := os.WriteFile(tmpMeta, meta, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmpMeta, filepath.Join(root, stageMetaName)); err != nil {
		return "", err
	}
	_ = pruneStage(version, "")
	logging.L().Infof("[selfupdate] v%s downloaded and verified, waiting for the update window", version)
	return version, nil
}

// pruneStage removes everything in the stage folder except the meta file and
// the named versions' folders.
func pruneStage(version, previous string) error {
	root := stageDirFn()
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		if n := e.Name(); n != version && n != stageMetaName && (previous == "" || n != previous) {
			_ = os.RemoveAll(filepath.Join(root, n))
		}
	}
	return nil
}

// verifyStaged checks the staged files again, exactly as a download is.
func verifyStaged(version string) error {
	archivePath := stagedArchive(version)
	dir := filepath.Dir(archivePath)
	body, err := os.ReadFile(filepath.Join(dir, "checksums.txt"))
	if err != nil {
		return err
	}
	if buildinfo.ReleasePublicKeys != "" {
		sig, err := os.ReadFile(filepath.Join(dir, releasesig.SigAsset))
		if err != nil {
			return fmt.Errorf("%w: %v", ErrSignature, err)
		}
		if err := checkSignature(version, body, sig); err != nil {
			return err
		}
	}
	want, err := parseSums(body).lookup(filepath.Base(archivePath))
	if err != nil {
		return err
	}
	return verifySHA256(archivePath, want)
}

// InstallStagedWhenIdle installs the staged release once idle() is true. It
// uses no network. A stage that fails verification is removed.
func InstallStagedWhenIdle(ctx context.Context, idle func() bool) error {
	if windowsHandover.Load() || !applyMu.TryLock() {
		return ErrApplyInProgress
	}
	defer applyMu.Unlock()
	release := stopStaging()
	defer release()
	version, ok := StagedVersion()
	if !ok || !StageSupported() {
		return errors.New("no staged update to install")
	}
	progressBegin()
	err := installStaged(ctx, version, idle)
	progressEnd(err)
	return err
}

// PrepareInstallStaged is PrepareApply for "Install now" on a till that holds
// a complete stage (ut-docs#8493): run installs the staged copy at once, with
// no download and no network. A stage that fails verification is dropped and
// the release is downloaded afresh, still under the same lock and progress
// record. Same contract as PrepareApply: call run exactly once, idle as there.
func PrepareInstallStaged(ctx context.Context, idle func() bool) (run func() error, err error) {
	if windowsHandover.Load() || !applyMu.TryLock() {
		return nil, ErrApplyInProgress
	}
	release := stopStaging()
	progressBegin()
	return func() (err error) {
		defer applyMu.Unlock()
		defer release()
		done := false
		defer func() {
			if !done {
				progressEnd(errors.New("update failed unexpectedly"))
				return
			}
			progressEnd(err)
		}()
		version, ok := StagedVersion()
		if !ok || !StageSupported() {
			err = applyLockedFn(ctx, "", idle)
			done = true
			return err
		}
		err = installStaged(ctx, version, idle)
		if err != nil && verifyFailed(err) {
			err = applyLockedFn(ctx, "", idle)
		}
		done = true
		return err
	}, nil
}

func installStaged(ctx context.Context, version string, idle func() bool) error {
	progressStep(PhaseVerifying)
	if err := verifyStaged(version); err != nil {
		_ = os.RemoveAll(stageDirFn())
		return &stageVerifyError{version: version, err: err}
	}
	progressStep(PhaseInstalling)
	exe, err := osExecutable()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}
	tmp, err := os.MkdirTemp("", "ut-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := installArchive(ctx, exe, webBaseDir(filepath.Dir(exe)), stagedArchive(version), tmp, version, idle); err != nil {
		return err
	}
	_ = os.RemoveAll(stageDirFn())
	return nil
}

// stageVerifyError: the staged copy was damaged or its signature failed. The
// stage is already removed; a caller may download afresh.
type stageVerifyError struct {
	version string
	err     error
}

func (e *stageVerifyError) Error() string {
	return fmt.Sprintf("staged v%s failed verification: %v", e.version, e.err)
}

func (e *stageVerifyError) Unwrap() error { return e.err }

func verifyFailed(err error) bool {
	var v *stageVerifyError
	return errors.As(err, &v)
}
