package plugins

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8865: the marketplace may answer with an older release that fits an
// older till. It must never replace a newer one that is already installed.

const fitID = "com.test.fits"

// fitArch is this machine: an install from the store checks the real one.
const fitArch = runtime.GOOS + "/" + runtime.GOARCH

type fitTill struct {
	t    *testing.T
	db   *sql.DB
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
}

func newFitTill(t *testing.T) *fitTill {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	db := openMarketplaceInstallerDB(t)
	t.Cleanup(func() { db.Close() })
	return &fitTill{t, db, pub, priv}
}

func (f *fitTill) installer(url string) *MarketplaceInstaller {
	return newTestMarketplaceInstaller(f.t, &config.Config{Marketplace: config.MarketplaceConfig{
		EndpointURL: url, APIVersion: "1.0.0", ClientID: "m", StoreID: "s", DeviceID: "d",
		PublicKey: hex.EncodeToString(f.pub), RequestTimeoutSec: 30}}, f.db)
}

// answer is a marketplace that serves version whatever is asked for.
func (f *fitTill) answer(version string) *httptest.Server {
	m := &Manifest{ID: fitID, Name: "Fits", Version: version, Entrypoint: "./plugin-bin", Executable: "plugin-bin",
		Runtime: "go", CanonicalType: "page", DeviceArch: fitArch}
	artifact := signedMarketplaceArtifactWithManifest(f.t, f.priv, m)
	srv := marketplaceInstallTestServer(f.t, artifact, map[string]any{"error": nil, "data": map[string]any{
		"token": "tok", "bundle_url": "", "release_id": "r", "version": version,
		"checksum_sha256": checksumSHA256Hex(f.t, artifact), "signature": m.Signature, "resumable_supported": true}})
	f.t.Cleanup(srv.Close)
	return srv
}

func fitRequest(asked string) MarketplaceInstallRequest {
	return MarketplaceInstallRequest{ListingID: "listing-fits", Version: asked, MerchantID: "m", StoreID: "s", DeviceID: "d", DeviceArch: fitArch}
}

func (f *fitTill) install(served, asked string) error {
	_, err := f.installer(f.answer(served).URL).Install(context.Background(), fitRequest(asked))
	return err
}

func (f *fitTill) installed() string {
	v, _, err := data.NewPluginRepo(f.db).GetInstalledPluginVersion(context.Background(), fitID)
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

func TestInstall_NeverGoesBackUnasked(t *testing.T) {
	f := newFitTill(t)
	if err := f.install("1.10.0", ""); err != nil {
		t.Fatal(err)
	}
	err := f.install("1.9.0", "")
	if !errors.Is(err, ErrNoNewerRelease) || f.installed() != "1.10.0" {
		t.Fatalf("err %v, installed %s; want refused and 1.10.0 kept", err, f.installed())
	}
	if got := ClassifyInstallError(err, true); got.MessageKey != "plugins.install.error.no_newer" || got.Retryable || got.Status != http.StatusConflict {
		t.Errorf("classified as %+v", got)
	}
	// The same version again (repair) and a newer one stay possible.
	for _, v := range []string{"1.10.0", "1.11.0"} {
		if err := f.install(v, ""); err != nil {
			t.Errorf("%s: %v", v, err)
		}
	}
	// An exact version is a person's or the main till's decision.
	if err := f.install("1.9.0", "1.9.0"); err != nil || f.installed() != "1.9.0" {
		t.Errorf("exact older version: %v, installed %s", err, f.installed())
	}
}

func TestInstall_GoesBackFromAWithdrawnRelease(t *testing.T) {
	f := newFitTill(t)
	if err := f.install("1.10.0", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := data.NewPluginRepo(f.db).ReplaceRevokedReleases(context.Background(),
		[]data.RevokedRelease{{ManifestID: fitID, Version: "1.10.0", Reason: "bad"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.install("1.9.0", ""); err != nil || f.installed() != "1.9.0" {
		t.Fatalf("after a withdrawal: %v, installed %s", err, f.installed())
	}
}

func TestInstallFromStore_NeverGoesBack(t *testing.T) {
	f := newFitTill(t)
	if err := f.install("1.10.0", ""); err != nil {
		t.Fatal(err)
	}
	inst := f.installer(f.answer("1.9.0").URL)
	if _, err := inst.DownloadToStore(context.Background(), fitRequest("")); err != nil {
		t.Fatal(err)
	}
	if _, err := inst.InstallFromStore(context.Background(), "listing-fits", "verified"); !errors.Is(err, ErrNoNewerRelease) || f.installed() != "1.10.0" {
		t.Fatalf("err %v, installed %s", err, f.installed())
	}
	// A refused bundle is not kept: it could never be installed.
	if _, err := inst.GetStoreDownload("listing-fits"); err == nil {
		t.Error("the refused download is still there")
	}
}

// The marketplace's refusal is the till's own "needs a newer till", so an
// additional till stops asking for that version until it restarts.
func TestInstall_MarketplaceSaysTillTooOld(t *testing.T) {
	f := newFitTill(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"till_too_old","message":"needs till 0.43.0"}}`))
	}))
	defer srv.Close()
	inst := f.installer(srv.URL)
	_, err := inst.Install(context.Background(), fitRequest("1.2.3"))
	_, derr := inst.DownloadToStore(context.Background(), fitRequest(""))
	for name, e := range map[string]error{"install": err, "download": derr} {
		if !errors.Is(e, ErrTillTooOld) {
			t.Errorf("%s: %v is not ErrTillTooOld", name, e)
		}
		if got := ClassifyInstallError(e, true); got.MessageKey != TillTooOldMsgID || got.Retryable {
			t.Errorf("%s classified as %+v", name, got)
		}
	}
}
