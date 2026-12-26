package selfupdate

// Stage early, install later (ut-docs#8493). hostGOOS is pinned to linux so
// the archive path runs on every development host.

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/diskspace"
)

func stageFixture(t *testing.T) (*installFixture, *releaseServer, string) {
	t.Helper()
	fix := newInstallFixture(t)
	oldGOOS, oldDir := hostGOOS, stageDirFn
	hostGOOS = "linux"
	dir := filepath.Join(t.TempDir(), "updates")
	stageDirFn = func() string { return dir }
	t.Cleanup(func() { hostGOOS, stageDirFn = oldGOOS, oldDir })
	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{
		{name: "unitill-pos", body: "NEW-BINARY-v2"},
		{name: "web", dir: true},
		{name: "web/index.html", body: "NEW-WEB"},
	})
	rs := newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	})
	return fix, rs, name
}

func binaryOf(t *testing.T, f *installFixture) string {
	t.Helper()
	b, err := os.ReadFile(f.exe)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestStageDownloadsAndChangesNothing(t *testing.T) {
	fix, rs, name := stageFixture(t)
	if _, ok := StagedVersion(); ok {
		t.Fatal("something is staged before Stage")
	}
	for range 2 { // the second call must not download again
		v, err := Stage(context.Background())
		if err != nil || v != "0.2.0" {
			t.Fatalf("Stage = %q, %v", v, err)
		}
	}
	if v, ok := StagedVersion(); !ok || v != "0.2.0" {
		t.Fatalf("StagedVersion = %q, %v", v, ok)
	}
	if n := rs.hitsFor(name); n != 1 {
		t.Errorf("archive downloaded %d times, want 1", n)
	}
	if got := binaryOf(t, fix); got != fix.oldBin {
		t.Errorf("Stage changed the binary: %q", got)
	}
}

func TestInstallStagedWorksOffline(t *testing.T) {
	fix, rs, _ := stageFixture(t)
	if _, err := Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	rs.srv.Close()
	if err := InstallStagedWhenIdle(context.Background(), func() bool { return true }); err != nil {
		t.Fatalf("InstallStagedWhenIdle: %v", err)
	}
	if got := binaryOf(t, fix); got != "NEW-BINARY-v2" {
		t.Errorf("binary = %q", got)
	}
	<-fix.reexecd
	if _, ok := StagedVersion(); ok {
		t.Error("stage left behind after install")
	}
}

func TestInstallStagedRefusesAChangedArchive(t *testing.T) {
	fix, _, name := stageFixture(t)
	if _, err := Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stageDirFn(), "0.2.0", name), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := InstallStagedWhenIdle(context.Background(), nil); err == nil {
		t.Fatal("installed a changed archive")
	}
	if got := binaryOf(t, fix); got != fix.oldBin {
		t.Errorf("binary = %q", got)
	}
	if _, ok := StagedVersion(); ok {
		t.Error("bad stage kept")
	}
}

func TestStagedVersionIgnoresOldAndHostileMeta(t *testing.T) {
	stageFixture(t)
	if _, err := Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	buildinfo.Version = "0.2.0" // the fixture's cleanup restores it
	if _, ok := StagedVersion(); ok {
		t.Error("a release that is not newer counts as staged")
	}
	buildinfo.Version = "0.1.0"
	if err := os.WriteFile(filepath.Join(stageDirFn(), stageMetaName), []byte(`{"version":"../../x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := StagedVersion(); ok {
		t.Error("a hostile version counts as staged")
	}
}

// A manual "Update now" must not be refused because a background download is
// running: it cancels the stage and goes ahead.
func TestManualApplyCancelsARunningStage(t *testing.T) {
	fix, rs, name := stageFixture(t)
	started := make(chan struct{})
	rs.assetHook = func(n int, w http.ResponseWriter, r *http.Request, asset string) bool {
		if asset != name || n != 1 {
			return false
		}
		close(started)
		<-r.Context().Done() // hang until the client gives up
		return true
	}
	oldStall := fetchPolicy.stall
	fetchPolicy.stall = 0
	t.Cleanup(func() { fetchPolicy.stall = oldStall })
	errc := make(chan error, 1)
	go func() {
		_, err := Stage(context.Background())
		errc <- err
	}()
	<-started
	if err := Apply(context.Background()); err != nil {
		t.Fatalf("Apply during a stage: %v", err)
	}
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Errorf("Stage = %v, want canceled", err)
	}
	if got := binaryOf(t, fix); got != "NEW-BINARY-v2" {
		t.Errorf("binary = %q", got)
	}
	<-fix.reexecd
}

// A newer release must not destroy the staged one before it is complete.
func TestStageKeepsTheOldStageUntilTheNewOneIsComplete(t *testing.T) {
	_, rs, _ := stageFixture(t)
	if _, err := Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	name := archiveNameFor("0.3.0")
	archive := makeTarGz(t, []tarEntry{{name: "unitill-pos", body: "NEWER"}})
	rs.tag = "v0.3.0"
	rs.assets = map[string][]byte{name: nil, "checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n")}
	if _, err := Stage(context.Background()); err == nil {
		t.Fatal("staged a release whose download fails")
	}
	if v, ok := StagedVersion(); !ok || v != "0.2.0" {
		t.Fatalf("StagedVersion = %q, %v after a failed download", v, ok)
	}
	rs.assets[name] = archive
	if v, err := Stage(context.Background()); err != nil || v != "0.3.0" {
		t.Fatalf("Stage = %q, %v", v, err)
	}
	if _, err := os.Stat(filepath.Join(stageDirFn(), "0.2.0")); !os.IsNotExist(err) {
		t.Errorf("old stage left behind: %v", err)
	}
}

func TestInstallStagedReportsInstalling(t *testing.T) {
	fix, _, _ := stageFixture(t)
	if _, err := Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	var phase Phase
	if err := InstallStagedWhenIdle(context.Background(), func() bool {
		if phase == "" {
			phase = CurrentProgress().Step
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	<-fix.reexecd
	if phase != PhaseInstalling {
		t.Errorf("phase while waiting for no open sale = %q", phase)
	}
}

// idle() alone does not look at the context: a stopping app must not swap.
func TestInstallStagedDoesNotSwapDuringShutdown(t *testing.T) {
	fix, _, _ := stageFixture(t)
	if _, err := Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := InstallStagedWhenIdle(ctx, func() bool { return true }); !errors.Is(err, context.Canceled) {
		t.Fatalf("install = %v, want canceled", err)
	}
	if got := binaryOf(t, fix); got != fix.oldBin {
		t.Errorf("binary = %q", got)
	}
	if _, ok := StagedVersion(); !ok {
		t.Error("stage removed")
	}
}

// Bytes already in the partial file need no more room.
func TestStageCountsThePartialDownloadTowardsFreeSpace(t *testing.T) {
	_, rs, name := stageFixture(t)
	size := len(rs.assets[name])
	rs.sizes = map[string]int{name: size}
	oldProbe := diskProbe
	t.Cleanup(func() { diskProbe = oldProbe })
	diskProbe = func(string) (diskspace.Usage, error) {
		return diskspace.Usage{Free: uint64(size*4 - size/2), Total: 1 << 40}, nil
	}
	if _, err := Stage(context.Background()); err == nil {
		t.Fatal("staged without room")
	}
	part := stagedArchive("0.2.0") + ".part"
	if err := os.MkdirAll(filepath.Dir(part), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part, rs.assets[name][:size*3/4], 0o600); err != nil {
		t.Fatal(err)
	}
	rs.assetHook = func(_ int, w http.ResponseWriter, r *http.Request, asset string) bool {
		if asset != name {
			return false
		}
		http.ServeContent(w, r, asset, time.Time{}, bytes.NewReader(rs.assets[name]))
		return true
	}
	if _, err := Stage(context.Background()); err != nil {
		t.Fatalf("Stage with a partial download: %v", err)
	}
}

// "Install now" on a till that holds a stage installs that copy: no network.
func TestPrepareInstallStagedInstallsTheStageOffline(t *testing.T) {
	fix, rs, _ := stageFixture(t)
	if _, err := Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	rs.srv.Close()
	run, err := PrepareInstallStaged(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := binaryOf(t, fix); got != "NEW-BINARY-v2" {
		t.Errorf("binary = %q", got)
	}
	<-fix.reexecd
	if _, ok := StagedVersion(); ok {
		t.Error("stage left behind")
	}
}

// A damaged stage is dropped and the release is downloaded afresh.
func TestPrepareInstallStagedDownloadsAfreshWhenTheStageIsDamaged(t *testing.T) {
	fix, _, name := stageFixture(t)
	if _, err := Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stageDirFn(), "0.2.0", name), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	run, err := PrepareInstallStaged(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := binaryOf(t, fix); got != "NEW-BINARY-v2" {
		t.Errorf("binary = %q", got)
	}
	<-fix.reexecd
}

// With no stage there is still an install: the normal download.
func TestPrepareInstallStagedWithoutAStageDownloads(t *testing.T) {
	fix, _, _ := stageFixture(t)
	run, err := PrepareInstallStaged(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := binaryOf(t, fix); got != "NEW-BINARY-v2" {
		t.Errorf("binary = %q", got)
	}
	<-fix.reexecd
}

func TestPrepareInstallStagedRefusesWhileAnApplyRuns(t *testing.T) {
	stageFixture(t)
	if !applyMu.TryLock() {
		t.Fatal("lock busy")
	}
	defer applyMu.Unlock()
	if _, err := PrepareInstallStaged(context.Background(), nil); !errors.Is(err, ErrApplyInProgress) {
		t.Fatalf("err = %v", err)
	}
}
