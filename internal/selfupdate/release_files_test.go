package selfupdate

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/universaltill/universal-till/internal/updates"
)

// ut-docs#8981: the file a till looks for before it offers a release, for
// every system the release has a file for. Names as release.yml and
// .goreleaser.yaml publish them.
func TestOwnReleaseFiles(t *testing.T) {
	const app = "/Applications/Universal Till.app/Contents/MacOS/unitill-desktop"
	for _, c := range []struct {
		name, goos, arch, exe string
		want                  []string
	}{
		{"Mac app", "darwin", "arm64", app, []string{"unitill-pos-1.2.3-macOS-arm64.dmg"}},
		{"Mac, portable", "darwin", "arm64", "/Users/x/till/unitill-pos", []string{"unitill-pos_1.2.3_darwin_arm64.tar.gz"}},
		{"Intel Mac: never built", "darwin", "amd64", app, []string{}},
		{"Intel Mac, bare program", "darwin", "amd64", "/opt/till/unitill-pos", []string{}},
		{"32-bit Linux on ARM", "linux", "arm", "/opt/unitill/bin/unitill-pos", []string{}},
		{"another system", "freebsd", "amd64", "/opt/unitill/bin/unitill-pos", []string{}},
		{"Windows", "windows", "amd64", `C:\till\unitill-pos.exe`, []string{"unitill-pos-setup-1.2.3.exe"}},
		{"Linux", "linux", "amd64", "/opt/unitill/bin/unitill-pos", []string{"unitill-pos_1.2.3_linux_amd64.tar.gz"}},
		{"Raspberry Pi", "linux", "arm64", "/opt/unitill/bin/unitill-pos", []string{"unitill-pos_1.2.3_linux_arm64.tar.gz"}},
		{"Linux under /usr", "linux", "amd64", "/usr/bin/unitill-pos", []string{"unitill-pos_1.2.3_linux_amd64.deb"}},
		{"Android, 64-bit", "android", "arm64", "/x/libgojni.so", []string{"unitill-pos-android-arm64-latest.apk"}},
		{"Android, 32-bit", "android", "arm", "/x/libgojni.so", []string{"unitill-pos-android-armv7-latest.apk"}},
		{"Android, emulator", "android", "amd64", "/x/libgojni.so", []string{"unitill-pos-android-latest.apk"}},
		{"iPhone: the store", "ios", "arm64", "/x/app", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			oldExe, oldOS, oldArch := osExecutable, hostGOOS, goarch
			t.Cleanup(func() { osExecutable, hostGOOS, goarch = oldExe, oldOS, oldArch })
			osExecutable = func() (string, error) { return c.exe, nil }
			hostGOOS, goarch = c.goos, c.arch
			// Asked through updates: that is what the version check calls.
			if got := updates.ReleaseFiles("1.2.3"); !slices.Equal(got, c.want) || (got == nil) != (c.want == nil) {
				t.Fatalf("files = %q, want %q (nil: not known, empty: none ever)", got, c.want)
			}
		})
	}
}

// Every install path names the same cause when its file is not in the release.
func TestApply_FileMissingIsItsOwnError(t *testing.T) {
	t.Run("archive", func(t *testing.T) {
		newInstallFixture(t)
		newReleaseServer(t, "v0.2.0", map[string][]byte{"checksums.txt": []byte("x")})
		if err := Apply(t.Context()); !errors.Is(err, ErrFileMissing) {
			t.Fatalf("Apply = %v, want ErrFileMissing", err)
		}
	})
	t.Run("download ahead", func(t *testing.T) {
		newInstallFixture(t)
		oldDir := stageDirFn
		dir := t.TempDir()
		stageDirFn = func() string { return dir }
		t.Cleanup(func() { stageDirFn = oldDir })
		newReleaseServer(t, "v0.2.0", map[string][]byte{"checksums.txt": []byte("x")})
		if _, err := Stage(t.Context()); !errors.Is(err, ErrFileMissing) {
			t.Fatalf("Stage = %v, want ErrFileMissing", err)
		}
	})
	t.Run("windows", func(t *testing.T) {
		newInstallFixture(t)
		exe, _ := osExecutable()
		if err := os.WriteFile(filepath.Join(filepath.Dir(exe), windowsUninstaller), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		oldOS := hostGOOS
		hostGOOS = "windows"
		t.Cleanup(func() { hostGOOS = oldOS })
		newReleaseServer(t, "v0.2.0", map[string][]byte{"checksums.txt": []byte("x")})
		if err := Apply(t.Context()); !errors.Is(err, ErrFileMissing) {
			t.Fatalf("Apply = %v, want ErrFileMissing", err)
		}
	})
}
