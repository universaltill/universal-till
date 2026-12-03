package selfupdate

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/releasesig"
)

// End-to-end Apply behaviour of the resilient transport (ut-docs#7793).

func simpleArchive(t *testing.T) (name string, archive []byte, assets map[string][]byte) {
	t.Helper()
	name = archiveNameFor("0.2.0")
	archive = makeTarGz(t, []tarEntry{
		{name: "unitill-pos", body: "NEW-BINARY-v2"},
		{name: "web", dir: true},
		{name: "web/index.html", body: "NEW-WEB"},
	})
	assets = map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	}
	return
}

func requireSwapped(t *testing.T, fix *installFixture) {
	t.Helper()
	if got, _ := os.ReadFile(fix.exe); string(got) != "NEW-BINARY-v2" {
		t.Errorf("binary not swapped, content = %q", got)
	}
	select {
	case <-fix.reexecd:
	case <-time.After(2 * time.Second):
		t.Error("re-exec never scheduled")
	}
}

func TestApply_TLSStallOnChecksumsThenSucceeds(t *testing.T) {
	fix := newInstallFixture(t)
	_, _, assets := simpleArchive(t)
	// Tester fix (ut-docs#7793): the stalled handshakes used to be the first
	// two connections, i.e. /latest, not checksums.txt, and nothing asserted
	// a retry. Now: one connection per request, the first (release
	// metadata) served, the next two (the checksums.txt tries) stalled.
	newReleaseServerStallingAfter(t, "v0.2.0", assets, 1, 2)
	netaccess.BaseTransport(outboundClient.Transport).(*http.Transport).DisableKeepAlives = true
	lines := captureWarnf(t)
	if err := Apply(context.Background()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	requireSwapped(t, fix)
	got := lines()
	if len(got) != 2 {
		t.Fatalf("warn lines = %q, want 2 retries of checksums.txt", got)
	}
	for _, line := range got {
		if !strings.Contains(line, "checksums: try") || !strings.Contains(line, "checksums.txt") || !strings.Contains(line, "TLS handshake timeout") {
			t.Errorf("warn line %q is not a checksums.txt TLS-handshake retry", line)
		}
	}
}

func TestApply_ArchiveDropResumesAndInstalls(t *testing.T) {
	fix := newInstallFixture(t)
	name, archive, assets := simpleArchive(t)
	rs := newReleaseServer(t, "v0.2.0", assets)
	var ranged atomic.Int32
	rs.assetHook = func(n int, w http.ResponseWriter, r *http.Request, asset string) bool {
		if asset != name {
			return false
		}
		if r.Header.Get("Range") != "" {
			ranged.Add(1)
		}
		if n == 1 {
			writeThenAbort(w, archive, len(archive), len(archive)/2)
		}
		return false
	}
	// A plain Write (no ServeContent) ignores Range, so serve with Range support.
	rs.assetHook = wrapRangeHook(rs.assetHook, name, archive)
	if err := Apply(context.Background()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	requireSwapped(t, fix)
	if ranged.Load() == 0 {
		t.Error("the retry did not resume with a Range request")
	}
}

// wrapRangeHook answers the asset itself with http.ServeContent after inner
// had its chance (the releaseServer default handler ignores Range).
func wrapRangeHook(inner func(int, http.ResponseWriter, *http.Request, string) bool, name string, body []byte) func(int, http.ResponseWriter, *http.Request, string) bool {
	return func(n int, w http.ResponseWriter, r *http.Request, asset string) bool {
		if inner(n, w, r, asset) {
			return true
		}
		if asset == name {
			http.ServeContent(w, r, name, time.Time{}, strings.NewReader(string(body)))
			return true
		}
		return false
	}
}

func TestApply_ChecksumsAlwaysTimesOut_ChecksumsStepErrorInstallUntouched(t *testing.T) {
	fix := newInstallFixture(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	_, _, assets := simpleArchive(t)
	rs := newReleaseServerStalling(t, "v0.2.0", assets, 0)
	useFastTLSClient(t, rs.srv, transportTimeouts{dial: time.Second, tlsHandshake: time.Second, responseHeader: 150 * time.Millisecond})
	rs.assetHook = func(n int, w http.ResponseWriter, r *http.Request, asset string) bool {
		if asset == "checksums.txt" {
			<-r.Context().Done()
			return true
		}
		return false
	}
	err := Apply(context.Background())
	se := requireStep(t, err, StepChecksums)
	if !se.Transient || se.Tries != fetchPolicy.maxIdleTries {
		t.Fatalf("tries=%d transient=%v, want %d and true", se.Tries, se.Transient, fetchPolicy.maxIdleTries)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
		t.Errorf("install touched: %q", got)
	}
	if _, err := os.Stat(fix.exe + ".bak"); err == nil {
		t.Error("a .bak exists though nothing was swapped")
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("temp dir not clean: %v", left)
	}
	if n := rs.hitsFor(archiveNameFor("0.2.0")); n != 0 {
		t.Errorf("archive requested %d times before the checksums were verified", n)
	}
}

func TestApply_DownloadAlwaysDrops_DownloadStepErrorCleansTemp(t *testing.T) {
	fix := newInstallFixture(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	name, _, assets := simpleArchive(t)
	rs := newReleaseServer(t, "v0.2.0", assets)
	rs.assetHook = func(n int, w http.ResponseWriter, r *http.Request, asset string) bool {
		if asset == name {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		return false
	}
	err := Apply(context.Background())
	se := requireStep(t, err, StepDownload)
	if !se.Transient || !strings.HasPrefix(err.Error(), "download: ") {
		t.Fatalf("err = %v transient=%v, want a transient download: error", err, se.Transient)
	}
	if got, _ := os.ReadFile(fix.exe); string(got) != fix.oldBin {
		t.Errorf("install touched: %q", got)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("temp dir not clean: %v", left)
	}
}

func TestVerifiedChecksums_Sig404NotRetried(t *testing.T) {
	armKeys(t, sigPubHex(1))
	var sigHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sig") {
			sigHits.Add(1)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("abc  x\n"))
	}))
	t.Cleanup(srv.Close)
	rel := &ghRelease{TagName: "v0.2.0", Assets: []ghAsset{
		{Name: "checksums.txt", URL: srv.URL + "/checksums.txt"},
		{Name: releasesig.SigAsset, URL: srv.URL + "/checksums.txt.sig"},
	}}
	_, err := verifiedChecksums(context.Background(), rel)
	if !errors.Is(err, ErrSignature) {
		t.Fatalf("err = %v, want ErrSignature", err)
	}
	if n := sigHits.Load(); n != 1 {
		t.Fatalf("sig requests = %d, want 1", n)
	}
}

func TestApply_InstallErrorsCarryInstallStep(t *testing.T) {
	newInstallFixture(t)
	name := archiveNameFor("0.2.0")
	archive := makeTarGz(t, []tarEntry{{name: "other-file", body: "x"}})
	newReleaseServer(t, "v0.2.0", map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(sha256hex(archive) + "  " + name + "\n"),
	})
	err := Apply(context.Background())
	requireStep(t, err, StepInstall)
	if !strings.HasPrefix(err.Error(), "update archive missing ") {
		t.Fatalf("err text = %q, want it unchanged (update archive missing …)", err)
	}
}

func TestFetchRelease_5xxRetriedTextUnchanged(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)
	useReleaseSource(t, srv, srv.URL)
	_, err := fetchRelease(context.Background(), "")
	se := requireStep(t, err, StepRelease)
	if err.Error() != "releases API: HTTP 502" {
		t.Fatalf("text = %q, want %q", err.Error(), "releases API: HTTP 502")
	}
	if !se.Transient || int(hits.Load()) != fetchPolicy.maxIdleTries {
		t.Fatalf("transient=%v hits=%d, want true and %d", se.Transient, hits.Load(), fetchPolicy.maxIdleTries)
	}
}

func TestFetchRelease_403IsNotRetriedAndNotTransient(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	useReleaseSource(t, srv, srv.URL)
	_, err := fetchRelease(context.Background(), "")
	if se := requireStep(t, err, StepRelease); se.Transient {
		t.Fatal("403 must not be transient")
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}
}

func TestApplyWindowsInstaller_DownloadResumes(t *testing.T) {
	f := newWinFixture(t)
	setup := []byte(strings.Repeat("SIGNED-SETUP-v2-", 2000))
	rs := newReleaseServer(t, "v0.2.0", winAssets(setup))
	var ranged atomic.Int32
	rs.assetHook = wrapRangeHook(func(n int, w http.ResponseWriter, r *http.Request, asset string) bool {
		if asset != winSetup {
			return false
		}
		if r.Header.Get("Range") != "" {
			ranged.Add(1)
		}
		if n == 1 {
			writeThenAbort(w, setup, len(setup), len(setup)/2)
		}
		return false
	}, winSetup, setup)

	if err := Apply(context.Background()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	c := f.waitHelper(t)
	if b, err := os.ReadFile(c.setup); err != nil || string(b) != string(setup) {
		t.Fatalf("setup on disk wrong (%v)", err)
	}
	if ranged.Load() == 0 {
		t.Error("no Range request: the installer download did not resume")
	}
}
