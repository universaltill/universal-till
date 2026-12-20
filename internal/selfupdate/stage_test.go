package selfupdate

// Stage early, install later (ut-docs#8493). hostGOOS is pinned to linux so
// the archive path runs on every development host.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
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
