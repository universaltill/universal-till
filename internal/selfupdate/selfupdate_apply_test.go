package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/updates"
)

// These tests mutate package-level seams (osExecutable, reexecFn, releaseSource,
// buildinfo.Version) — none of them may use t.Parallel. Everything is hermetic:
// all HTTP goes to local httptest servers, the "running binary" is a fake file
// in a t.TempDir, and re-exec is stubbed (a real one would replace the test
// process image).

// tarEntry is one file or directory for makeTarGz.
type tarEntry struct {
	name string
	body string
	dir  bool
	mode int64
}

func makeTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = 0o755
		}
		hdr := &tar.Header{Name: e.name, Mode: mode}
		if e.dir {
			hdr.Typeflag = tar.TypeDir
		} else {
			hdr.Typeflag = tar.TypeReg
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if !e.dir {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha256hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// releaseServer serves a fake GitHub "latest release" plus its assets.
type releaseServer struct {
	srv       *httptest.Server
	tag       string
	sizes     map[string]int    // optional listed size per asset
	urls      map[string]string // optional per-asset listed URL, overriding srv.URL/asset/<name> (trust-refusal tests)
	assets    map[string][]byte // asset name -> content, served at /asset/<name>; a nil body is listed in /latest but 404s on download
	mu        sync.Mutex
	assetHits int      // requests to /asset/ (must stay 0 when a release is refused before download)
	paths     []string // release-metadata paths asked for (/latest, /tags/<tag>), in order
	// assetHook, when set, may answer an /asset/<name> request itself (n is
	// the 1-based count of requests for that asset); true = handled.
	assetHook  func(n int, w http.ResponseWriter, r *http.Request, name string) bool
	assetCount map[string]int
}

// requested returns the release-metadata paths asked for so far.
func (rs *releaseServer) requested() []string {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return append([]string(nil), rs.paths...)
}

func newReleaseServer(t *testing.T, tag string, assets map[string][]byte) *releaseServer {
	t.Helper()
	return newReleaseServerStalling(t, tag, assets, 0)
}

// newReleaseServerStalling is newReleaseServer whose first stallConns TCP
// connections never complete the TLS handshake (ut-docs#7793).
func newReleaseServerStalling(t *testing.T, tag string, assets map[string][]byte, stallConns int) *releaseServer {
	t.Helper()
	return newReleaseServerStallingAfter(t, tag, assets, 0, stallConns)
}

// newReleaseServerStallingAfter serves the first skipConns connections
// normally, then stalls the TLS handshake of the next stallConns.
func newReleaseServerStallingAfter(t *testing.T, tag string, assets map[string][]byte, skipConns, stallConns int) *releaseServer {
	t.Helper()
	rs := &releaseServer{tag: tag, assets: assets, assetCount: map[string]int{}}
	mux := http.NewServeMux()
	release := func(w http.ResponseWriter, r *http.Request) {
		rs.mu.Lock()
		rs.paths = append(rs.paths, r.URL.Path)
		rs.mu.Unlock()
		// GitHub's /releases/tags/<tag> 404s for a tag it doesn't have.
		if tag, ok := strings.CutPrefix(r.URL.Path, "/tags/"); ok && tag != rs.tag {
			http.NotFound(w, r)
			return
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf(`{"tag_name":%q,"assets":[`, rs.tag))
		first := true
		for name := range rs.assets {
			if !first {
				sb.WriteString(",")
			}
			first = false
			u := rs.srv.URL + "/asset/" + name
			if o, ok := rs.urls[name]; ok {
				u = o
			}
			sb.WriteString(fmt.Sprintf(`{"name":%q,"size":%d,"browser_download_url":%q}`, name, rs.sizes[name], u))
		}
		sb.WriteString("]}")
		w.Write([]byte(sb.String()))
	}
	mux.HandleFunc("/latest", release)
	mux.HandleFunc("/tags/", release)
	mux.HandleFunc("/asset/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/asset/")
		rs.mu.Lock()
		rs.assetHits++
		rs.assetCount[name]++
		n, hook := rs.assetCount[name], rs.assetHook
		rs.mu.Unlock()
		if hook != nil && hook(n, w, r, name) {
			return
		}
		body, ok := rs.assets[name]
		if !ok || body == nil {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	})
	if stallConns > 0 {
		rs.srv = startStalledTLSAfter(t, skipConns, stallConns, mux)
	} else {
		rs.srv = httptest.NewTLSServer(mux)
		t.Cleanup(rs.srv.Close)
	}
	useReleaseSource(t, rs.srv, rs.srv.URL)
	if stallConns > 0 {
		useFastTLSClient(t, rs.srv, transportTimeouts{dial: time.Second, tlsHandshake: 150 * time.Millisecond, responseHeader: 400 * time.Millisecond})
	}
	return rs
}

func (rs *releaseServer) hitsFor(name string) int {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.assetCount[name]
}

// installFixture is a fake portable install: a directory holding the "current"
// binary and web/ assets, with the osExecutable seam pointing at it.
type installFixture struct {
	dir     string
	exe     string
	oldBin  string
	reexecd chan string
}

// chdirTo switches the process working directory for the duration of the test
// (restored on cleanup). Safe here because these tests are non-parallel.
func chdirTo(t *testing.T, dir string) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
}

func newInstallFixture(t *testing.T) *installFixture {
	t.Helper()
	dir := t.TempDir()
	// Run "from" the install dir, like a real portable install (cwd ==
	// installDir). Apply resolves the on-disk web/ override relative to cwd, so
	// this both mirrors production and keeps the test off the real repo's web/.
	chdirTo(t, dir)
	exe := filepath.Join(dir, "unitill-pos")
	f := &installFixture{dir: dir, exe: exe, oldBin: "OLD-BINARY-v1", reexecd: make(chan string, 1)}
	if err := os.WriteFile(exe, []byte(f.oldBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "web", "index.html"), []byte("OLD-WEB"), 0o644); err != nil {
		t.Fatal(err)
	}

	oldExec, oldReexec, oldDelay, oldVer := osExecutable, reexecFn, reexecDelay, buildinfo.Version
	// The stubbed re-exec "succeeds" but the test process keeps running, so
	// keep the restart watchdog (ut-docs#2759) from firing mid-suite.
	oldWatchdog := restartWatchdogAfter
	restartWatchdogAfter = time.Hour
	t.Cleanup(func() { restartWatchdogAfter = oldWatchdog })
	// The archive "binaries" here are text, not executables: stub the
	// can-it-start smoke run (ut-docs#2759); its own tests use real scripts.
	stubSmokeRun(t, nil)
	osExecutable = func() (string, error) { return exe, nil }
	reexecFn = func(path string) error { f.reexecd <- path; return nil }
	reexecDelay = 5 * time.Millisecond
	buildinfo.Version = "0.1.0"
	t.Cleanup(func() {
		osExecutable, reexecFn, reexecDelay, buildinfo.Version = oldExec, oldReexec, oldDelay, oldVer
	})
	return f
}

func archiveNameFor(version string) string {
	return fmt.Sprintf("unitill-pos_%s_%s_%s.tar.gz", version, runtime.GOOS, runtime.GOARCH)
}

// The happy path: Apply downloads the release archive, verifies its checksum,
// swaps binary + web/ keeping .bak backups, and schedules a re-exec.
func TestApplySuccessSwapsBinaryAndWeb(t *testing.T) {
	fix := newInstallFixture(t)
	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{
		{name: "unitill-pos", body: "NEW-BINARY-v2"},
		{name: "web", dir: true},
		{name: "web/index.html", body: "NEW-WEB"},
	})
	newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	})

	if err := Apply(context.Background()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != "NEW-BINARY-v2" {
		t.Errorf("binary not swapped, content = %q", got)
	}
	if info, err := os.Stat(fix.exe); err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Errorf("new binary not executable: %v %v", info, err)
	}
	if got, _ := os.ReadFile(fix.exe + ".bak"); string(got) != fix.oldBin {
		t.Errorf("backup missing/wrong, content = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(fix.dir, "web", "index.html")); string(got) != "NEW-WEB" {
		t.Errorf("web not swapped, content = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(fix.dir, "web.bak", "index.html")); string(got) != "OLD-WEB" {
		t.Errorf("web backup missing/wrong, content = %q", got)
	}
	select {
	case exe := <-fix.reexecd:
		if exe != fix.exe {
			t.Errorf("re-exec'd %q, want %q", exe, fix.exe)
		}
	case <-time.After(2 * time.Second):
		t.Error("re-exec never scheduled")
	}
}

// Regression for ut-docs#148 (found reviewing the #147 fix): on the Pi kiosk
// layout the binary lives in a bin/ subdir while web/ sits in the working
// directory (the server reads it cwd-relative). Apply must swap web/ where the
// server reads it (cwd/web), NOT next to the binary (cwd/bin/web) — otherwise a
// self-update leaves stale /public assets shadowing the new embedded ones.
func TestApplySwapsWebAtWorkingDirNotBinaryDir(t *testing.T) {
	dir := t.TempDir()
	chdirTo(t, dir) // cwd = install root, like unitill-pos.service WorkingDirectory
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(binDir, "unitill-pos")
	if err := os.WriteFile(exe, []byte("OLD-BINARY-v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "web", "index.html"), []byte("OLD-WEB"), 0o644); err != nil {
		t.Fatal(err)
	}

	reexecd := make(chan string, 1)
	oldExec, oldReexec, oldDelay, oldVer := osExecutable, reexecFn, reexecDelay, buildinfo.Version
	// The stubbed re-exec "succeeds" but the test process keeps running, so
	// keep the restart watchdog (ut-docs#2759) from firing mid-suite.
	oldWatchdog := restartWatchdogAfter
	restartWatchdogAfter = time.Hour
	t.Cleanup(func() { restartWatchdogAfter = oldWatchdog })
	// The archive "binaries" here are text, not executables: stub the
	// can-it-start smoke run (ut-docs#2759); its own tests use real scripts.
	stubSmokeRun(t, nil)
	osExecutable = func() (string, error) { return exe, nil }
	reexecFn = func(path string) error { reexecd <- path; return nil }
	reexecDelay = 5 * time.Millisecond
	buildinfo.Version = "0.1.0"
	t.Cleanup(func() {
		osExecutable, reexecFn, reexecDelay, buildinfo.Version = oldExec, oldReexec, oldDelay, oldVer
	})

	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{
		{name: "unitill-pos", body: "NEW-BINARY-v2"},
		{name: "web", dir: true},
		{name: "web/index.html", body: "NEW-WEB"},
	})
	newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	})

	if err := Apply(context.Background()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "NEW-BINARY-v2" {
		t.Errorf("binary not swapped, content = %q", got)
	}
	// web/ swapped at the working dir (where the server reads it)...
	if got, _ := os.ReadFile(filepath.Join(dir, "web", "index.html")); string(got) != "NEW-WEB" {
		t.Errorf("web not swapped at cwd/web, content = %q", got)
	}
	// ...NOT dumped next to the binary where nothing reads it.
	if _, err := os.Stat(filepath.Join(binDir, "web")); !os.IsNotExist(err) {
		t.Errorf("web wrongly written under the binary dir (bin/web): err=%v", err)
	}
	select {
	case <-reexecd:
	case <-time.After(2 * time.Second):
		t.Error("re-exec never scheduled")
	}
}

func TestApplyUnsupportedInstall(t *testing.T) {
	old := osExecutable
	osExecutable = func() (string, error) { return "/usr/bin/unitill-pos", nil }
	t.Cleanup(func() { osExecutable = old })
	if err := Apply(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Apply on a .deb install = %v, want ErrUnsupported", err)
	}
}

func TestSupportedFalseWhenExecutableUnknown(t *testing.T) {
	old := osExecutable
	osExecutable = func() (string, error) { return "", errors.New("boom") }
	t.Cleanup(func() { osExecutable = old })
	if Supported() {
		t.Fatal("Supported() = true with an unlocatable executable")
	}
}

// Regression guard (ut-docs#79 review): before this, two Apply callers (the
// manual "Update now" button and the unattended scheduler) could race inside
// the unguarded binary-swap sequence — one's os.Remove(bak) deleting the
// other's only backup mid-rename could leave the install with NO binary at
// all. Apply must refuse a second concurrent run outright rather than let
// two swaps interleave.
func TestApplyRefusesConcurrentRun(t *testing.T) {
	applyMu.Lock()
	defer applyMu.Unlock()
	err := Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "already being applied") {
		t.Fatalf("Apply while another is in progress = %v, want an already-in-progress error", err)
	}
}

func TestApplyAlreadyLatest(t *testing.T) {
	newInstallFixture(t)
	newReleaseServer(t, "v0.1.0", map[string][]byte{}) // same as buildinfo.Version pinned by fixture
	err := Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "already on the latest") {
		t.Fatalf("err = %v, want already-on-latest", err)
	}
}

func TestApplyNoArchiveForPlatform(t *testing.T) {
	fix := newInstallFixture(t)
	newReleaseServer(t, "v0.2.0", map[string][]byte{"something-else.zip": []byte("x")})
	err := Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no release archive") {
		t.Fatalf("err = %v, want no-release-archive", err)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
		t.Errorf("binary touched on failed update: %q", got)
	}
}

// SECURITY: a release with no checksums.txt must abort, not silently install an
// unverified archive. Every real release ships checksums.txt (.goreleaser.yaml
// name_template), so a missing one only ever means a broken or tampered release.
func TestApplyRefusesReleaseWithoutChecksums(t *testing.T) {
	fix := newInstallFixture(t)
	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{{name: "unitill-pos", body: "NEW-BINARY-v2"}})
	newReleaseServer(t, "v0.2.0", map[string][]byte{name: archive}) // no checksums.txt
	err := Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "checksums.txt") {
		t.Fatalf("err = %v, want refusal over missing checksums.txt", err)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
		t.Errorf("unverified archive was installed: %q", got)
	}
}

func TestApplyDownloadFailureAborts(t *testing.T) {
	fix := newInstallFixture(t)
	name := archiveNameFor("0.2.0")
	// Archive listed in the release (and in checksums.txt, which is read
	// before the download, ut-docs#7793) but 404s on download (nil body).
	newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            nil,
		"checksums.txt": []byte(sha256hex([]byte("x")) + "  " + name + "\n"),
	})
	err := Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "download") {
		t.Fatalf("err = %v, want download failure", err)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
		t.Errorf("binary touched on failed download: %q", got)
	}
}

func TestApplyChecksumMismatchAborts(t *testing.T) {
	fix := newInstallFixture(t)
	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{{name: "unitill-pos", body: "NEW-BINARY-v2"}})
	newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(strings.Repeat("0", 64) + "  " + name + "\n"),
	})
	err := Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v, want checksum mismatch", err)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
		t.Errorf("binary touched after checksum mismatch: %q", got)
	}
	if _, err := os.Stat(fix.exe + ".bak"); !os.IsNotExist(err) {
		t.Errorf(".bak created before verification passed: %v", err)
	}
}

func TestApplyArchiveMissingBinary(t *testing.T) {
	fix := newInstallFixture(t)
	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{{name: "web", dir: true}, {name: "web/index.html", body: "W"}})
	newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	})
	err := Apply(context.Background())
	if err == nil || !strings.Contains(err.Error(), "update archive missing") {
		t.Fatalf("err = %v, want archive-missing-binary", err)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
		t.Errorf("binary touched: %q", got)
	}
}

// A read-only install directory can't be swapped into. The writability
// precondition (Supported → dirWritable) now catches this up front and returns
// ErrUnsupported, so the binary is never touched and the UI shows the clean
// "no in-app update" fallback rather than half-attempting a swap that fails at
// the rename. (Before ut-docs#147 this only surfaced as a "back up current
// binary" rename error mid-Apply.)
func TestApplyReadOnlyDirIsUnsupportedAndLeavesBinary(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root; read-only dir does not block writes")
	}
	fix := newInstallFixture(t)
	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{{name: "unitill-pos", body: "NEW-BINARY-v2"}})
	newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	})
	if err := os.Chmod(fix.dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(fix.dir, 0o755) })
	err := Apply(context.Background())
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported for a read-only install dir", err)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
		t.Errorf("binary changed despite unwritable dir: %q", got)
	}
}

// fetchRelease error branches -----------------------------------------------

func TestFetchLatestHTTPError(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)
	useReleaseSource(t, srv, srv.URL)
	_, err := fetchRelease(context.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("err = %v, want HTTP 502", err)
	}
}

func TestFetchLatestBadJSON(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("{nope"))
	}))
	t.Cleanup(srv.Close)
	useReleaseSource(t, srv, srv.URL)
	if _, err := fetchRelease(context.Background(), ""); err == nil {
		t.Fatal("want decode error, got nil")
	}
}

// Helper units ---------------------------------------------------------------

func TestDownload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			w.Write([]byte("payload"))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	dst := filepath.Join(t.TempDir(), "f")
	if err := downloadVerified(context.Background(), srv.URL+"/ok", dst, sha256hex([]byte("payload"))); err != nil {
		t.Fatalf("download: %v", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "payload" {
		t.Errorf("downloaded %q", got)
	}
	if err := downloadVerified(context.Background(), srv.URL+"/missing", dst, "x"); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Errorf("err = %v, want HTTP 404", err)
	}
}

// checksumFor was folded into verifiedChecksums (ADR-0178); this keeps its
// parsing cases (lowercasing, malformed lines, absent names) on the shared
// parser.
func TestChecksumLookup(t *testing.T) {
	body := "ABCDEF0123  unitill-pos_0.2.0_linux_amd64.tar.gz\nmalformed line\ndeadbeef  other.tar.gz\n"
	s := parseSums([]byte(body))
	got, err := s.lookup("unitill-pos_0.2.0_linux_amd64.tar.gz")
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if got != "abcdef0123" { // lowercased
		t.Errorf("checksum = %q", got)
	}
	if _, err := s.lookup("absent.tar.gz"); err == nil || !strings.Contains(err.Error(), "checksum not found") {
		t.Errorf("err = %v, want not-found", err)
	}
}

func TestVerifySHA256(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := sha256hex([]byte("hello"))
	if err := verifySHA256(p, want); err != nil {
		t.Errorf("matching checksum rejected: %v", err)
	}
	if err := verifySHA256(p, strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Errorf("err = %v, want mismatch", err)
	}
	if err := verifySHA256(filepath.Join(t.TempDir(), "absent"), want); err == nil {
		t.Error("missing file accepted")
	}
}

func TestExtractTarGz(t *testing.T) {
	dst := t.TempDir()
	src := filepath.Join(t.TempDir(), "a.tar.gz")
	archive := makeTarGz(t, []tarEntry{
		{name: "bin", body: "B"},
		{name: "web", dir: true},
		{name: "web/x.css", body: "C", mode: 0o644},
	})
	if err := os.WriteFile(src, archive, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := extractTarGz(src, dst); err != nil {
		t.Fatalf("extract: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dst, "web", "x.css")); string(got) != "C" {
		t.Errorf("extracted %q", got)
	}
}

func TestExtractTarGzRejectsTraversal(t *testing.T) {
	dst := t.TempDir()
	src := filepath.Join(t.TempDir(), "evil.tar.gz")
	archive := makeTarGz(t, []tarEntry{{name: "../evil", body: "X"}})
	if err := os.WriteFile(src, archive, 0o644); err != nil {
		t.Fatal(err)
	}
	err := extractTarGz(src, dst)
	if err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("err = %v, want unsafe-path rejection", err)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(dst), "evil")); statErr == nil {
		t.Error("traversal file was written outside dst")
	}
}

func TestExtractTarGzBadGzip(t *testing.T) {
	src := filepath.Join(t.TempDir(), "junk.tar.gz")
	if err := os.WriteFile(src, []byte("not gzip at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := extractTarGz(src, t.TempDir()); err == nil {
		t.Fatal("garbage input accepted")
	}
	if err := extractTarGz(filepath.Join(t.TempDir(), "absent"), t.TempDir()); err == nil {
		t.Fatal("missing input accepted")
	}
}

// An entry larger than the extraction cap must fail loudly, not silently
// truncate — a truncated binary would pass the swap and brick the install
// (the archive checksum is verified, the EXTRACTED files are not).
func TestExtractTarGzRejectsOversizeEntry(t *testing.T) {
	oldLimit := extractLimit
	extractLimit = 16
	t.Cleanup(func() { extractLimit = oldLimit })
	dst := t.TempDir()
	src := filepath.Join(t.TempDir(), "big.tar.gz")
	archive := makeTarGz(t, []tarEntry{{name: "bin", body: strings.Repeat("A", 64)}})
	if err := os.WriteFile(src, archive, 0o644); err != nil {
		t.Fatal(err)
	}
	err := extractTarGz(src, dst)
	if err == nil {
		got, _ := os.ReadFile(filepath.Join(dst, "bin"))
		t.Fatalf("oversize entry extracted silently truncated to %d bytes, want error", len(got))
	}
}

func TestMoveFileErrors(t *testing.T) {
	if err := moveFile(filepath.Join(t.TempDir(), "absent"), filepath.Join(t.TempDir(), "dst")); err == nil {
		t.Error("moving a missing file succeeded")
	}
	src := filepath.Join(t.TempDir(), "src")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// dst parent missing: rename fails, and so must the copy fallback.
	if err := moveFile(src, filepath.Join(t.TempDir(), "no", "such", "dir", "dst")); err == nil {
		t.Error("move into a missing directory succeeded")
	}
}

func TestMoveDirErrors(t *testing.T) {
	if err := moveDir(filepath.Join(t.TempDir(), "absent"), filepath.Join(t.TempDir(), "dst")); err == nil {
		t.Error("moving a missing dir succeeded")
	}
}

// SetBeforeRestart's hook must run CONCURRENTLY with Apply's flush-delay
// sleep (started immediately, not after the sleep) but must still be fully
// complete strictly BEFORE reexecFn runs — it exists so a caller
// (internal/app) can cleanly stop hardware-plugin child processes that an
// exec of this process alone would never reach (ut-docs#1616) — and Apply
// must still return promptly regardless, same as every other Apply caller.
func TestApplyRunsBeforeRestartHookBeforeReexec(t *testing.T) {
	fix := newInstallFixture(t)
	t.Cleanup(func() { SetBeforeRestart(nil) })

	var order []string
	var mu sync.Mutex
	hookRan := make(chan struct{})
	SetBeforeRestart(func(ctx context.Context) {
		mu.Lock()
		order = append(order, "hook")
		mu.Unlock()
		close(hookRan)
	})
	oldReexec := reexecFn
	reexecFn = func(path string) error {
		mu.Lock()
		order = append(order, "reexec")
		mu.Unlock()
		fix.reexecd <- path
		return nil
	}
	t.Cleanup(func() { reexecFn = oldReexec })

	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{{name: "unitill-pos", body: "NEW-BINARY-v2"}})
	newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	})

	if err := Apply(context.Background()); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	select {
	case <-hookRan:
	case <-time.After(2 * time.Second):
		t.Fatal("beforeRestart hook never ran")
	}
	select {
	case <-fix.reexecd:
	case <-time.After(2 * time.Second):
		t.Fatal("reexecFn never ran")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "hook" || order[1] != "reexec" {
		t.Fatalf("call order = %v, want [hook reexec]", order)
	}
}

// The hook must START concurrently with the flush-delay sleep, not after it
// — a silent regression back to sequential (hook only starts once the sleep
// ends) would reintroduce the additive-latency bug this design fixed
// (ut-docs#1616 review finding: web/ui/layouts/base.html's update-status
// poll times off reexecDelay) without TestApplyRunsBeforeRestartHookBefore
// Reexec catching it — that test only proves ordering (hook fully done
// before reexec), not that the hook started early.
func TestApplyHookStartsConcurrentlyNotAfterSleep(t *testing.T) {
	fix := newInstallFixture(t)
	t.Cleanup(func() { SetBeforeRestart(nil) })
	reexecDelay = 200 * time.Millisecond

	hookStarted := make(chan time.Time, 1)
	SetBeforeRestart(func(context.Context) {
		hookStarted <- time.Now()
	})

	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{{name: "unitill-pos", body: "NEW-BINARY-v2"}})
	newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	})

	start := time.Now()
	if err := Apply(context.Background()); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	select {
	case startedAt := <-hookStarted:
		if elapsed := startedAt.Sub(start); elapsed >= reexecDelay {
			t.Fatalf("beforeRestart hook started %v after Apply() — it must start "+
				"concurrently with the flush delay, not after it", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("beforeRestart hook never started")
	}

	select {
	case <-fix.reexecd:
	case <-time.After(2 * time.Second):
		t.Fatal("reexecFn never ran")
	}
}

// The default hook is a no-op: every other test in this file never calls
// SetBeforeRestart, so Apply() must work exactly as before when nothing has
// registered a hook (TestApplySuccessSwapsBinaryAndWeb above already covers
// this implicitly; this test makes the no-op guarantee explicit).
func TestApplyDefaultBeforeRestartHookIsNoop(t *testing.T) {
	fix := newInstallFixture(t)
	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{{name: "unitill-pos", body: "NEW-BINARY-v2"}})
	newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	})
	if err := Apply(context.Background()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	select {
	case <-fix.reexecd:
	case <-time.After(2 * time.Second):
		t.Fatal("re-exec never fired with the default (no-op) beforeRestart hook")
	}
}

// ut-docs#2738: an additional till installs EXACTLY its main till's version,
// never "latest" (a newer release than the main till's would run it ahead of
// its main till). ApplyVersion asks GitHub for /releases/tags/v<version> and
// installs that release with the same verify + swap + re-exec as Apply.
func TestApplyVersionFetchesTheTagNotLatest(t *testing.T) {
	fix := newInstallFixture(t)
	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{{name: "unitill-pos", body: "NEW-BINARY-v2"}})
	rs := newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	})

	if err := ApplyVersion(context.Background(), "0.2.0"); err != nil {
		t.Fatalf("ApplyVersion: %v", err)
	}
	if got := rs.requested(); len(got) != 1 || got[0] != "/tags/v0.2.0" {
		t.Fatalf("release metadata asked for %v, want exactly [/tags/v0.2.0]", got)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != "NEW-BINARY-v2" {
		t.Errorf("binary not swapped, content = %q", got)
	}
	select {
	case <-fix.reexecd:
	case <-time.After(2 * time.Second):
		t.Error("re-exec never scheduled")
	}
}

// Apply is ApplyVersion with no version: it still installs /latest.
func TestApplyStillFetchesLatest(t *testing.T) {
	newInstallFixture(t)
	rs := newReleaseServer(t, "v0.2.0", map[string][]byte{"something-else.zip": []byte("x")})
	_ = Apply(context.Background())
	if got := rs.requested(); len(got) != 1 || got[0] != "/latest" {
		t.Fatalf("release metadata asked for %v, want exactly [/latest]", got)
	}
}

// Never a downgrade, never a reinstall of the running version, and never a
// non-release string: ApplyVersion refuses before any network call.
func TestApplyVersionRefusesNotNewerOrNotARelease(t *testing.T) {
	fix := newInstallFixture(t) // running 0.1.0
	rs := newReleaseServer(t, "v0.0.9", map[string][]byte{})
	for _, v := range []string{"0.1.0", "v0.1.0", "0.0.9", "dev", "latest", "../../x", "0.2.0/../../y"} {
		if err := ApplyVersion(context.Background(), v); err == nil {
			t.Errorf("ApplyVersion(%q) = nil, want a refusal", v)
		}
	}
	if got := rs.requested(); len(got) != 0 {
		t.Fatalf("a refused version still reached the releases API: %v", got)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
		t.Errorf("binary touched by a refused version: %q", got)
	}
}

// A tag GitHub doesn't have (404) fails cleanly; nothing is swapped.
func TestApplyVersionUnknownTagFails(t *testing.T) {
	fix := newInstallFixture(t)
	newReleaseServer(t, "v0.2.0", map[string][]byte{})
	err := ApplyVersion(context.Background(), "0.3.0")
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("err = %v, want the releases API's 404", err)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
		t.Errorf("binary touched on a failed update: %q", got)
	}
}

// ut-docs#2738 review: an unattended update now runs during trading hours
// (an additional till follows its main till at once), so the basket check
// before the download is not enough — a sale can start while the release
// downloads. ApplyVersionWhenIdle downloads and verifies, then waits for
// idle() BEFORE swapping anything: an old process must never serve the new
// web/ assets to an open sale, nor restart under it.
func TestApplyVersionWhenIdleSwapsAndRestartsOnlyOnceIdle(t *testing.T) {
	fix := newInstallFixture(t)
	oldPoll := restartIdlePoll
	restartIdlePoll = 5 * time.Millisecond
	t.Cleanup(func() { restartIdlePoll = oldPoll })
	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{{name: "unitill-pos", body: "NEW-BINARY-v2"}, {name: "web/index.html", body: "NEW-WEB"}})
	newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	})

	var idle atomic.Bool
	errc := make(chan error, 1)
	go func() { errc <- ApplyVersionWhenIdle(context.Background(), "0.2.0", idle.Load) }()
	select {
	case err := <-errc:
		t.Fatalf("returned while a sale was open: %v", err)
	case <-fix.reexecd:
		t.Fatal("restarted while a sale was open")
	case <-time.After(150 * time.Millisecond):
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
		t.Fatalf("binary swapped while a sale was open: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(fix.dir, "web", "index.html")); string(got) != "OLD-WEB" {
		t.Fatalf("web/ swapped while a sale was open: %q", got)
	}

	idle.Store(true)
	if err := <-errc; err != nil {
		t.Fatalf("ApplyVersionWhenIdle: %v", err)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != "NEW-BINARY-v2" {
		t.Errorf("binary not swapped once idle: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(fix.dir, "web", "index.html")); string(got) != "NEW-WEB" {
		t.Errorf("web/ not swapped once idle: %q", got)
	}
	select {
	case <-fix.reexecd:
	case <-time.After(2 * time.Second):
		t.Fatal("re-exec never ran once the till was idle")
	}
}

// Shutting down while an unattended update waits for idle leaves the install
// untouched: nothing was swapped yet.
func TestApplyVersionWhenIdleCancelledLeavesInstallUntouched(t *testing.T) {
	fix := newInstallFixture(t)
	oldPoll := restartIdlePoll
	restartIdlePoll = 5 * time.Millisecond
	t.Cleanup(func() { restartIdlePoll = oldPoll })
	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{{name: "unitill-pos", body: "NEW-BINARY-v2"}})
	newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := ApplyVersionWhenIdle(ctx, "0.2.0", func() bool { return false }); err == nil {
		t.Fatal("want an error when cancelled while waiting for idle")
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
		t.Fatalf("binary swapped although the wait was cancelled: %q", got)
	}
}

// A tags/v<version> answer for a different tag must be refused: every asset
// name and checksum line is derived from the response's tag (ADR-0178 s1).
func TestFetchReleaseTagMismatch(t *testing.T) {
	cases := []struct {
		name, want, answered string
		wantErr              bool
	}{
		{"exact", "9.9.9", "v9.9.9", false},
		{"older release replayed", "9.9.9", "v0.29.0", true},
		{"no v prefix", "9.9.9", "9.9.9", true},
		{"empty tag", "9.9.9", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"tag_name":%q}`, c.answered)
			}))
			t.Cleanup(srv.Close)
			useReleaseSource(t, srv, srv.URL)
			_, err := fetchRelease(context.Background(), c.want)
			if c.wantErr != (err != nil) {
				t.Fatalf("err = %v, wantErr %v", err, c.wantErr)
			}
			if err != nil && !strings.HasPrefix(err.Error(), "releases API") {
				t.Errorf("err = %q, want a 'releases API' prefix (followErrorCode: release)", err)
			}
		})
	}
}

// ut-docs#6958: a pre-release/test build (hand-built "0.0.0-6955", a nightly)
// may already hold migrations newer than any stable release, so installing
// one in-app could leave the till unable to open its data. Every install
// path refuses before any network call, download or swap.
func TestApplyRefusesStableOverPreReleaseBuild(t *testing.T) {
	for _, running := range []string{"0.0.0-6955", "0.36.3-nightly.20261120.abc1234", "0.36.3-rc1"} {
		t.Run(running, func(t *testing.T) {
			fix := newInstallFixture(t)
			buildinfo.Version = running
			rs := newReleaseServer(t, "v0.36.4", map[string][]byte{})

			err := ApplyVersion(context.Background(), "0.36.4")
			if !errors.Is(err, updates.ErrNewerData) {
				t.Fatalf("ApplyVersion err = %v, want updates.ErrNewerData", err)
			}
			err = ApplyVersionWhenIdle(context.Background(), "0.36.4", func() bool { return true })
			if !errors.Is(err, updates.ErrNewerData) {
				t.Fatalf("ApplyVersionWhenIdle err = %v, want updates.ErrNewerData", err)
			}
			if got := rs.requested(); len(got) != 0 {
				t.Fatalf("explicit version reached the releases API: %v", got)
			}

			// The "latest" path: metadata is fetched, but no asset download
			// and no swap.
			err = Apply(context.Background())
			if !errors.Is(err, updates.ErrNewerData) {
				t.Fatalf("Apply err = %v, want updates.ErrNewerData", err)
			}
			for _, p := range rs.requested() {
				if p != "/latest" {
					t.Errorf("unexpected request %q after a refused latest", p)
				}
			}
			if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
				t.Errorf("binary touched: %q", got)
			}
		})
	}
}
