package pages

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	_ "github.com/universaltill/universal-till/internal/fiscal/signingdevice/drivers" // registers the drivers the build tags link (none in a release build)
	"github.com/universaltill/universal-till/internal/fiscal/tse"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Boot wiring of the hardware signing device (ADR-0229, ut-docs#7349). Three
// independent switches must all be on before a card is touched: the build tag
// (a driver is registered), DE_TSE_PROVIDER_CHOICE_ENABLED, and the shop's
// fiscal.signing_provider.<cc> = hardware_tse. The service runs only on the
// main till (design D-8: the card is plugged into one till).

// Till-local, non-secret setting keys (design 2.3; per-till scope in
// data.PerTillSettingPrefixes).
const (
	keySDDriver        = "fiscal.signing_device.driver"
	keySDVolumeID      = "fiscal.signing_device.volume_id"
	keySDSerial        = "fiscal.signing_device.serial"
	keySDClientID      = "fiscal.signing_device.client_id"
	keySDSetupAt       = "fiscal.signing_device.setup_completed_at"
	keySDLastExportAt  = "fiscal.signing_device.last_export_at"
	keySDLastExportCtr = "fiscal.signing_device.last_export_signature_counter"
	keySDLastExportSum = "fiscal.signing_device.last_export_sha256"
	keySDPinStates     = "fiscal.signing_device.pin_states_raw"
	keySDFailAdmin     = "fiscal.signing_device.pin_failures.admin"
	keySDFailTimeAdmin = "fiscal.signing_device.pin_failures.time_admin"
	// keySDTimeAdminRefused: the card refused the stored TimeAdmin PIN; no
	// unattended login until a new TimeAdmin credential is saved (non-secret).
	keySDTimeAdminRefused = "fiscal.signing_device.time_admin_refused"
)

var (
	sdMu      sync.Mutex
	sdRunning bool
	sdCtx     context.Context
	sdWizard  *signingdevice.Wizard
	sdGuard   *signingdevice.PinGuard
)

// signingProviderFlagOn is the DE_TSE_PROVIDER_CHOICE_ENABLED switch.
func signingProviderFlagOn(d *common.Deps) bool {
	return d != nil && d.Cfg != nil && d.Cfg.DETSEProviderChoice
}

// signingProviderMarket reports whether the shop's market lets a shop choose.
func signingProviderMarket(d *common.Deps) bool {
	return fiscal.SupportsSigningProviderChoice(d.CurrentState().Country)
}

// signingProviderAvailable is the one condition set behind the Fiscal / TSE
// provider tile, its page and its POSTs (they answer 404 on exactly the same
// terms, so a tile never leads to a refusal): the flag is on, the shop's market
// lets a shop choose, AND either a fiscal signing plugin is installed and
// enabled (the active owner of fiscal.sign.ask, not marked broken) or the shop
// has already chosen a provider. The second branch keeps the page for an owner
// whose add-on went away, so the shop can still switch back to "none"
// (ADR-0226 Decision 6). No plugin id and no country is named here: the market
// comes from the obligations table and the signer from the extension point.
func signingProviderAvailable(ctx context.Context, d *common.Deps) bool {
	if !signingProviderFlagOn(d) || !signingProviderMarket(d) || d.Db == nil {
		return false
	}
	if signingPluginEnabled(ctx, d) {
		return true
	}
	p, err := fiscal.ActiveProvider(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
	return err == nil && p != "" && p != fiscal.ProviderNone
}

// signingPluginEnabled: an enabled fiscal.sign.ask owner exists and no active
// owner of that extension point is marked broken. Database rows only (the
// runtime bus is not asked). Any read error is "no".
func signingPluginEnabled(ctx context.Context, d *common.Deps) bool {
	repo := data.NewPluginRepo(d.Db)
	_, _, found, err := repo.ActiveHookOwner(ctx, nil, plugins.FiscalSignAskEvent, "")
	if err != nil || !found {
		return false
	}
	broken, err := repo.HasBrokenActivePluginForEvent(ctx, plugins.FiscalSignAskEvent)
	return err == nil && !broken
}

// hardwareProviderActive is the combined runtime reading of the flag, the
// market and the shop's provider setting (the build tag is "a driver is
// registered"). Any read error is "not active".
func hardwareProviderActive(ctx context.Context, d *common.Deps) bool {
	if !signingProviderFlagOn(d) || !signingProviderMarket(d) || d.Db == nil {
		return false
	}
	p, err := fiscal.ActiveProvider(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
	return err == nil && p == fiscal.ProviderHardware
}

// signingProviderSkipsFiskaly: with the flag on and the hardware provider
// chosen, the reseller-provisioned fiskaly flow of setup_tse.go stays idle.
// Flag off = today's behaviour byte for byte (a test pins it).
func signingProviderSkipsFiskaly(ctx context.Context, d *common.Deps) bool {
	return hardwareProviderActive(ctx, d)
}

type sdSettingsSnap map[string]string

func (s sdSettingsSnap) Get(k string) string { return s[k] }

func sdGet(ctx context.Context, d *common.Deps, key string) string {
	v, _, err := d.Settings.Get(ctx, key)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(v)
}

func sdSet(ctx context.Context, d *common.Deps, kv map[string]string) error {
	// settings-write:allow hardware signing state: main till only, gated by tseRequireMainTill and the owner check of every caller (ADR-0229, ut-docs#7349)
	return d.Settings.SetMany(ctx, kv)
}

func sdAudit(ctx context.Context, d *common.Deps, actor, entity, action string, payload map[string]any) {
	if d.Db == nil {
		return
	}
	if actor == "" {
		actor = tseSystemActor
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := data.NewPOSRepo(d.Db).InsertAudit(ctx, nil, actor, "fiscal_device", entity, action, payload, now, ""); err != nil {
		logging.L().Errorf("signing device: audit %s: %v", action, err)
	}
}

// sdClientID is this till's stable card client id: "ut-" plus 24 hex chars of
// the device id (the card allows 1..30 characters).
func sdClientID(ctx context.Context, d *common.Deps) (string, error) {
	if v := sdGet(ctx, d, keySDClientID); v != "" {
		return v, nil
	}
	raw, err := d.Settings.GetOrCreate(ctx, data.DeviceInfoIDSettingsKey, hex.EncodeToString(randBytes(16)))
	if err != nil {
		return "", err
	}
	id := strings.ReplaceAll(strings.TrimSpace(raw), "-", "")
	if len(id) > 24 {
		id = id[:24]
	}
	cid := "ut-" + id
	if err := sdSet(ctx, d, map[string]string{keySDClientID: cid}); err != nil {
		return "", err
	}
	return cid, nil
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func sdDriverName(ctx context.Context, d *common.Deps) string {
	names := signingdevice.Drivers()
	if want := sdGet(ctx, d, keySDDriver); want != "" {
		for _, n := range names {
			if n == want {
				return n
			}
		}
	}
	for _, n := range names {
		if n == "cryptovision" { // core-neutral:allow prefers the built-in vendor driver; the preference leaves core with #7471
			return n
		}
	}
	if len(names) > 0 {
		return names[0]
	}
	return ""
}

// signingDeviceDeps builds the service's connections to the till.
func signingDeviceDeps(ctx context.Context, d *common.Deps) (signingdevice.Deps, error) {
	country := d.CurrentState().Country
	snap, err := d.Settings.GetByPrefix(ctx, "fiscal.signing_device.")
	if err != nil {
		return signingdevice.Deps{}, err
	}
	name := sdDriverName(ctx, d)
	factory, ok := signingdevice.Lookup(name)
	if !ok {
		return signingdevice.Deps{}, fmt.Errorf("no signing-device driver in this build")
	}
	tse.SetLiveProbe(func() bool {
		v, _ := fiscal.IsSystemOfRecord(context.Background(), fiscalSettingsReader(d))
		return v
	})
	if err := tse.CheckRedaction(); err != nil {
		return signingdevice.Deps{}, err
	}
	dev, loc, err := factory(sdSettingsSnap(snap))
	if err != nil {
		return signingdevice.Deps{}, err
	}
	announceShellDevice(dev)
	cid, err := sdClientID(ctx, d)
	if err != nil {
		return signingdevice.Deps{}, err
	}
	store := fiscal.NewSigningDeviceCredentialStore()
	failingKey := fiscal.SigningDeviceFailingSinceKey(country)
	return signingdevice.Deps{
		Dev: dev, Locator: loc, ClientID: cid,
		WantVolume: func() string { return sdGet(context.Background(), d, keySDVolumeID) },
		TimeAdminPIN: func() (tse.Secret, bool) {
			c, ok, err := fiscal.LoadDeviceCredential(store)
			if err != nil || !ok {
				return tse.Secret{}, false
			}
			return c.TimeAdminPIN, true
		},
		CredentialSerial: func() string {
			c, ok, err := fiscal.LoadDeviceCredential(store)
			if err != nil || !ok {
				return ""
			}
			return c.Serial
		},
		TimeAdminRefused: func() bool { return sdGet(context.Background(), d, keySDTimeAdminRefused) != "" },
		SetTimeAdminRefused: func() {
			if err := sdSet(context.Background(), d, map[string]string{keySDTimeAdminRefused: "1"}); err != nil {
				logging.L().Errorf("signing device: record refused TimeAdmin PIN: %v", err)
			}
		},
		Guard: sdPinGuard(d),
		Configured: func() bool {
			return settingIsTrue(sdGet(context.Background(), d, fiscal.SigningDeviceConfiguredKey(country)))
		},
		Enabled: func(c context.Context) bool { return hardwareProviderActive(c, d) },
		SetFailing: func(since time.Time) {
			if err := sdSet(context.Background(), d, map[string]string{failingKey: since.UTC().Format(time.RFC3339)}); err != nil {
				logging.L().Errorf("signing device: write failing_since: %v", err)
			}
		},
		ClearFailing: func() {
			if err := sdSet(context.Background(), d, map[string]string{failingKey: ""}); err != nil {
				logging.L().Errorf("signing device: clear failing_since: %v", err)
			}
		},
		OnState: func(from, to signingdevice.State) {
			sdAudit(context.Background(), d, "", "till", "fiscal_device_state_changed", map[string]any{"from": string(from), "to": string(to)})
		},
		LastExport: func() time.Time {
			t, _ := time.Parse(time.RFC3339, sdGet(context.Background(), d, keySDLastExportAt))
			return t
		},
		LockPath: paths.Data("fiscal", "signing_device.lock"),
	}, nil
}

func sdPinGuard(d *common.Deps) *signingdevice.PinGuard {
	key := func(u tse.UserID) string {
		if u == tse.UserAdmin {
			return keySDFailAdmin
		}
		return keySDFailTimeAdmin
	}
	return &signingdevice.PinGuard{
		Get: func(u tse.UserID) int {
			n, _ := strconv.Atoi(sdGet(context.Background(), d, key(u)))
			return n
		},
		Set: func(u tse.UserID, n int) {
			_ = sdSet(context.Background(), d, map[string]string{key(u): strconv.Itoa(n)})
		},
	}
}

func sdNewWizard(d *common.Deps, svc *signingdevice.Service, guard *signingdevice.PinGuard) *signingdevice.Wizard {
	store := fiscal.NewSigningDeviceCredentialStore()
	country := d.CurrentState().Country
	return signingdevice.NewWizard(signingdevice.WizardDeps{
		Svc: svc, Guard: guard,
		SaveCredential: func(serial string, pin tse.Secret) error {
			if err := fiscal.SaveDeviceCredential(store, fiscal.DeviceCredential{Serial: serial, TimeAdminPIN: pin}); err != nil {
				return err
			}
			// A new TimeAdmin credential: the unattended clock sync may try again.
			return sdSet(context.Background(), d, map[string]string{keySDTimeAdminRefused: ""})
		},
		MarkConfigured: func(ctx context.Context, serial string) error {
			return sdSet(ctx, d, map[string]string{
				fiscal.SigningDeviceConfiguredKey(country): "true",
				keySDSetupAt: time.Now().UTC().Format(time.RFC3339),
				keySDSerial:  serial,
			})
		},
		SystemOfRecord: func(ctx context.Context) bool {
			v, _ := fiscal.IsSystemOfRecord(ctx, fiscalSettingsReader(d))
			return v
		},
		RecordPinStates: func(raw [4]byte) {
			_ = sdSet(context.Background(), d, map[string]string{keySDPinStates: hex.EncodeToString(raw[:])})
		},
		Audit: func(action string, p map[string]any) {
			sdAudit(context.Background(), d, "", "till", action, p)
		},
	})
}

// ensureSigningDevice starts or stops the service to match the three
// switches. Idempotent; called at boot and after a provider change.
func ensureSigningDevice(ctx context.Context, d *common.Deps) {
	sdMu.Lock()
	defer sdMu.Unlock()
	want := len(signingdevice.Drivers()) > 0 && hardwareProviderActive(ctx, d) && tseRequireMainTill(ctx, d) == nil
	// The shell's runtime wish (Android): on only while all switches are on.
	setShellWanted(want)
	if !want {
		if sdRunning {
			signingdevice.Default().Stop()
			sdRunning, sdWizard, sdGuard = false, nil, nil
		}
		return
	}
	if sdRunning {
		return
	}
	deps, err := signingDeviceDeps(ctx, d)
	if err != nil {
		logging.L().Warnf("signing device: not started: %v", err)
		return
	}
	svc := signingdevice.New()
	runCtx := sdCtx
	if runCtx == nil {
		runCtx = context.Background()
	}
	if err := svc.Start(runCtx, deps); err != nil {
		logging.L().Warnf("signing device: start: %v", err)
		return
	}
	signingdevice.SetDefault(svc)
	sdGuard = sdPinGuard(d)
	sdWizard = sdNewWizard(d, svc, sdGuard)
	sdRunning = true
}

// StartSigningDevice starts the service at boot when all three switches are
// on, and stops it with the application. Flag off, no driver in the build or
// provider none: nothing runs and no card is touched.
func StartSigningDevice(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	sdMu.Lock()
	sdCtx = ctx
	sdMu.Unlock()
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.signingDevice")
		defer wg.Done()
		ensureSigningDevice(ctx, d)
		// Zero the secrets of an abandoned wizard session when its idle TTL
		// runs out, not only at the next request.
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
	reap:
		for {
			select {
			case <-ctx.Done():
				break reap
			case <-tick.C:
				if wz, _ := sdWizardNow(); wz != nil {
					wz.Expire()
				}
			}
		}
		sdMu.Lock()
		if sdRunning {
			signingdevice.Default().Stop()
			sdRunning, sdWizard, sdGuard = false, nil, nil
		}
		sdMu.Unlock()
	}()
}

func sdWizardNow() (*signingdevice.Wizard, *signingdevice.PinGuard) {
	sdMu.Lock()
	defer sdMu.Unlock()
	return sdWizard, sdGuard
}
