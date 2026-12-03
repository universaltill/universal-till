package fiscal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/issuereport"
	"github.com/universaltill/universal-till/internal/paths"
)

const (
	testCloudAccountID = "3f2b8c1a-0d4e-4a7b-9c11-5e6d7f8a9b0c"
	testCloudToken     = "test-token-placeholder"
)

func TestCloudAccountStoreRoundtripAndRecordShape(t *testing.T) {
	dir := withTestDataDir(t)
	s := NewCloudAccountCredentialStore()
	if want := filepath.Join(dir, "fiscal", "cloud_account_credential.json"); s.Path() != want {
		t.Fatalf("path = %q, want %q", s.Path(), want)
	}
	if _, ok, err := s.Load(); ok || err != nil {
		t.Fatalf("fresh Load ok=%v err=%v, want false,nil", ok, err)
	}
	if err := s.Save(CloudAccount{Provider: "p1", AccountID: testCloudAccountID, AccessToken: testCloudToken, Environment: "sandbox"}); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Load()
	if err != nil || !ok {
		t.Fatalf("Load ok=%v err=%v", ok, err)
	}
	want := CloudAccount{Provider: "p1", AccountID: testCloudAccountID, AccessToken: testCloudToken, Environment: "sandbox"}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
	raw, _ := os.ReadFile(s.Path())
	for _, frag := range []string{`"kind":"cloud_account"`, `"provider":"p1"`, `"account_id":"` + testCloudAccountID + `"`, `"access_token":"` + testCloudToken + `"`, `"environment":"sandbox"`} {
		if !strings.Contains(string(raw), frag) {
			t.Fatalf("record %s lacks %s", raw, frag)
		}
	}
}

func TestCloudAccountStoreModesAndSeparateFile(t *testing.T) {
	withTestDataDir(t)
	s := NewCloudAccountCredentialStore()
	if err := s.Save(CloudAccount{Provider: "p1", AccountID: "a", AccessToken: "t", Environment: "sandbox"}); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(s.Path())
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file perm %o, want 0600", fi.Mode().Perm())
	}
	di, _ := os.Stat(filepath.Dir(s.Path()))
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir perm %o, want 0700", di.Mode().Perm())
	}
	if _, err := os.Stat(s.Path() + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("tmp file left behind: %v", err)
	}
	if s.Path() == NewSigningDeviceCredentialStore().Path() {
		t.Fatal("cloud account must use its own file, not the signing-device one")
	}
	if NewSigningDeviceCredentialStore().Exists() {
		t.Fatal("saving the cloud account must not create the signing-device credential")
	}
}

func TestCloudAccountStoreRefusesEmptyToken(t *testing.T) {
	withTestDataDir(t)
	s := NewCloudAccountCredentialStore()
	for _, tok := range []string{"", "   "} {
		if err := s.Save(CloudAccount{Provider: "p1", AccountID: "a", AccessToken: tok, Environment: "sandbox"}); err == nil {
			t.Fatalf("empty token %q accepted", tok)
		}
	}
	if s.Exists() {
		t.Fatal("a refused save left a file")
	}
}

func TestCloudAccountStoreDelete(t *testing.T) {
	withTestDataDir(t)
	s := NewCloudAccountCredentialStore()
	if err := s.Delete(); err != nil {
		t.Fatalf("delete of nothing: %v", err)
	}
	_ = s.Save(CloudAccount{Provider: "p1", AccountID: "a", AccessToken: "t", Environment: "sandbox"})
	if err := s.Delete(); err != nil {
		t.Fatal(err)
	}
	if s.Exists() {
		t.Fatal("file still present after Delete")
	}
}

func TestCloudAccountStoreLoadRejectsOtherKind(t *testing.T) {
	withTestDataDir(t)
	s := NewCloudAccountCredentialStore()
	if err := NewSigningDeviceCredentialStoreAt(s.Path()).Save(map[string]any{"kind": "other", "access_token": "x"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Load(); ok || err == nil {
		t.Fatalf("a record of another kind must not load: ok=%v err=%v", ok, err)
	}
}

// Same custody as the signing-device store: under paths.Data/fiscal, never in
// the plugins tree, never in a support bundle.
func TestCloudAccountCredentialExcludedFromSupportBundleAndPlugins(t *testing.T) {
	dataDir := withTestDataDir(t)
	origPending := issuereport.PendingDir
	issuereport.PendingDir = filepath.Join(dataDir, "issue-reports", "pending")
	t.Cleanup(func() { issuereport.PendingDir = origPending })

	const secret = "super-secret-cloud-token-XYZZY"
	s := NewCloudAccountCredentialStore()
	if err := s.Save(CloudAccount{Provider: "p1", AccountID: testCloudAccountID, AccessToken: secret, Environment: "sandbox"}); err != nil {
		t.Fatal(err)
	}
	if rel, err := filepath.Rel(paths.Plugins(), s.Path()); err == nil && !strings.HasPrefix(rel, "..") {
		t.Fatalf("credential %q is inside the plugins tree", s.Path())
	}
	id, err := issuereport.SaveReport(issuereport.SaveInput{Note: "printer jams on long receipts", Locale: "en", Audio: nil, Video: nil, Images: nil})
	if err != nil {
		t.Fatal(err)
	}
	bundles, err := issuereport.Pending()
	if err != nil || len(bundles) != 1 || bundles[0].Meta.ID != id {
		t.Fatalf("Pending: %v (%d)", err, len(bundles))
	}
	if rel, err := filepath.Rel(bundles[0].Dir, s.Path()); err == nil && !strings.HasPrefix(rel, "..") {
		t.Fatalf("credential path %q is inside the bundle dir %q", s.Path(), bundles[0].Dir)
	}
	_ = filepath.Walk(bundles[0].Dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if b, _ := os.ReadFile(p); strings.Contains(string(b), secret) {
			t.Fatalf("bundle file %s carries the token", p)
		}
		return nil
	})
}
