// Package enroll implements anonymous store enrolment (ADR-0013, layer 1).
// A fresh till mints a stable device_id at boot and, once set up, registers
// itself in the background (ADR-0200, auto.go) via POST /v1/stores/register;
// the returned store/merchant identity + device token persist in settings. A
// plugin download/install (EnsureRegistered) registers as a fallback.
// Explicit configuration (UT_MARKETPLACE_CLIENT_ID / _STORE_ID / _DEVICE_ID)
// always wins; enrolment only fills the gaps. A main/standalone till whose
// shop has no real name yet never registers (ErrStoreUnnamed, ut-docs#4272):
// it waits until the wizard or Settings names the shop. Nothing here ever
// blocks startup or checkout (offline-first).
//
// The marketplace's Ed25519 signing key (needed to verify plugin bundles) is
// fetched alongside enrolment, or lazily by EnsureSigningKey at the first
// plugin install/update/import (ADR-0148 audit item 3), when
// UT_MARKETPLACE_PUBLIC_KEY is not set, and persisted on first sight — a
// later key change never silently replaces it.
//
// Registration is AUTOMATIC since ADR-0200 (ut-docs#6559, 2026-11-17), which
// supersedes ADR-0071's wizard opt-in and ADR-0015's lazy-only rule: a set-up
// till registers itself from one background loop (auto.go: capped backoff,
// honesty guards, notice shown first, a stop switch in Settings) and
// refreshes its cloud record on every start. EnsureRegistered stays as the
// fallback a plugin download or install uses (it applies the same honesty
// guards, auto.go); the signing key is still
// fetched lazily. Setup's automatic base-plugin install for a country whose
// language core doesn't bundle (basePluginsForCountry in
// internal/pages/setup_base_plugins.go) calls EnsureRegistered as part of
// installing that plugin, as before.
package enroll

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/approvalkey"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
)

// Settings is the key/value persistence enrolment needs; *settings.Store
// satisfies it. GetOrCreate makes it a discovery.SettingsReader too, so the
// till id it reports resolves through discovery.ReportedTillID (ut-docs#3307).
type Settings interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string) error
	GetOrCreate(ctx context.Context, key, defaultValue string) (string, error)
}

// Settings keys holding the enrolled identity.
const (
	keyDeviceID   = "marketplace.device_id"
	keyStoreID    = "marketplace.store_id"
	keyMerchantID = "marketplace.merchant_id"
	keyToken      = "marketplace.token"
	keyPublicKey  = "marketplace.public_key"
	keyEnrolledAt = "marketplace.enrolled_at"
	// keyPairedAt (RFC3339) marks a till paired with a my. shop (adoptPaired
	// only, never anonymous registration); discovery reads it to hide the
	// "join a main till" banner (ut-docs#4836). Cleared on identity reset.
	keyPairedAt = discovery.CloudPairedAtSettingKey
	// keyDeviceRegistered holds the device_id last registered as a device under
	// the store. When it differs from the current device_id (a replica that
	// joined a shop and minted its own device id), the till registers itself as
	// a new device under the shared store — the store's fleet (ADR-0013).
	keyDeviceRegistered = "marketplace.device_registered"
	// keyRegisterBlockedUntil (RFC 3339, ut-docs#5145): the cloud answered a
	// register with 409 device_live; the lazy path does not try again before
	// this time. Under "marketplace.device_" on purpose: this till's own state,
	// so it is neither admin-synced to a replica nor copied by a join snapshot
	// (data.PerTillSettingPrefixes, db.TillCloudIdentityPrefixes).
	keyRegisterBlockedUntil = RegisterBlockedUntilKey
)

// RegisterBlockedUntilKey is the settings key of the register block, for the
// pages that read it (through RegisterBlockedUntil) and their tests.
const RegisterBlockedUntilKey = "marketplace.device_register_blocked_until"

// keyRegisterKeyRefused (RFC 3339, ut-docs#5145): the cloud knows another
// approval key for this device and refused the signed re-register twice. The
// lazy path stays quiet until an operator action; a successful register clears
// it. Device-local like the block above ("marketplace.device_" prefix).
const keyRegisterKeyRefused = "marketplace.device_register_key_refused"

// T4 (ut-docs#7097, AC10): a copied data folder keeps the device live for ever,
// so the device_live block would be re-armed again and again. After
// maxRegisterRearms the till stops and says it is in use on two machines.
// Per-till state under the never-synced till_identity. prefix.
const (
	keyRegisterRearms = "till_identity.register_rearms"
	keyInUseElsewhere = "till_identity.in_use_elsewhere_at"
	maxRegisterRearms = 3
	keyRefusedHoldFor = 24 * time.Hour
)

// InUseElsewhere: this till's identity is live on another machine (a copied
// data folder) and the till stopped re-arming. Local only.
func InUseElsewhere(ctx context.Context, kv Settings) bool {
	v, _, err := kv.Get(ctx, keyInUseElsewhere)
	return err == nil && strings.TrimSpace(v) != ""
}

// keyRefusedHolds: the key-refused hold is in force for keyRefusedHoldFor, then
// the till tries once more (a changed key or a fixed cloud heals itself).
func keyRefusedHolds(ctx context.Context, kv Settings) bool {
	at := KeyRefusedAt(ctx, kv)
	return !at.IsZero() && time.Since(at) < keyRefusedHoldFor
}

// StoreCountrySettingsKey is the settings.key a shop's chosen country lives
// under (ADR-0026 setup wizard). Duplicated from
// internal/pages/common.KeyCountry ("store.country") rather than imported —
// same convention internal/data/reset_archive_repo.go already uses for this
// exact key, to avoid a new cross-package dependency. Exported (rather than
// a private literal) so TestEnrollStoreCountrySettingsKeyMatchesCommon (in
// internal/pages/common) can assert the two never drift apart instead of
// each just trusting the other's copy — see that test and
// reset_archive_repo.go's own StoreCountrySettingsKey for why this matters:
// a silent drift here means the region hint is never sent, with green CI.
const StoreCountrySettingsKey = "store.country"

// StoreNameSettingsKey is the settings.key the shop's name lives under (the
// setup wizard and Settings write it; settings.LoadRuntimeConfig reads it
// into cfg.StoreName, but only at boot). Registration reads it live
// (ut-docs#2776): the wizard saves the name and registers in the same
// request, so cfg.StoreName still holds the "My Store" env default then,
// and every fresh install created another cloud shop called "My Store".
// internal/settings' TestLoadRuntimeConfigReadsEnrollStoreNameKey keeps the
// two from drifting apart.
const StoreNameSettingsKey = "store.name"

type identity struct {
	DeviceID   string
	StoreID    string
	MerchantID string
	Token      string
	PublicKey  string
}

var (
	// mu guards cur and every var below it through identityReplaced, plus
	// vouchedDevice (ut-docs#3021).
	mu  sync.RWMutex
	cur identity
	// storeIDExplicit records whether UT_MARKETPLACE_STORE_ID was set in the
	// environment. cfg.Marketplace.StoreID falls back to the store NAME when
	// unset, so emptiness alone can't tell "operator chose this" from default.
	storeIDExplicit bool
	// explicitConfigured: the operator set a merchant identity via env, so the
	// till counts as registered without auto-enrolment.
	explicitConfigured bool
	// displayStoreID is what UI surfaces show as this till's store identity.
	displayStoreID string
	// tokenExplicit records whether UT_MARKETPLACE_MERCHANT_TOKEN pinned the
	// cloud bearer. When it did, that value always wins; otherwise the live
	// persisted token (cur.Token) does — including one the cloud rotated to
	// this till after boot (ADR-0116 D4, ut-docs#2769), which the startup
	// copy in cfg would otherwise shadow until a restart.
	tokenExplicit bool
	// deviceIDExplicit records whether UT_MARKETPLACE_DEVICE_ID pinned the
	// device id.
	deviceIDExplicit bool
	// identityReplaced: Pair (ADR-0116 D5, ut-docs#3523) replaced this
	// till's cloud identity after boot, so the startup copy Init filled into
	// cfg (device id, merchant id, token) is stale: Effective and
	// currentStoreAuth report the live values instead — even when empty, as
	// after a refused pairing code — unless the environment pinned them.
	identityReplaced bool
	// vouchedDevice is the device id this replica's main till registered in
	// the cloud on its behalf (ut-docs#2753); empty when none. The replica
	// holds no store token, so Status.Registered stays false — this is what
	// lets the UI say "registered through the main till" instead. Guarded
	// by mu together with cur.
	vouchedDevice string

	// attemptSem serializes registration attempts (background loop + the
	// the (removed) registration button, EnsureSigningKey) so the marketplace
	// never sees two concurrent registers from one till — a 1-buffered
	// channel rather than
	// a plain sync.Mutex so an acquire can also observe a caller's context
	// (ut-docs#1298). RegisterNow's callers bind a single attempt with a
	// short context.WithTimeout (5s in practice) expecting that to cap the
	// worst case; a plain mutex would let a caller queue behind the
	// background loop's own longer-bounded (~15s httpClient.Timeout)
	// device registration, roughly quadrupling the intended wait on a
	// black-holed network. Acquire/release only through acquireAttempt/
	// releaseAttempt below — never send/receive on this channel directly.
	attemptSem = make(chan struct{}, 1)

	// Overridable in tests.
	httpClient = lantls.NewPeerClient(15 * time.Second)
	// lazyKeyTimeout bounds EnsureSigningKey's wait (slot + fetch), the same
	// 5 s RegisterNow's interactive callers use.
	lazyKeyTimeout = 5 * time.Second
	retryDelays    = []time.Duration{30 * time.Second, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute}
)

// acquireAttempt blocks until attemptSem is acquired or ctx is done,
// whichever comes first, and reports which happened. A caller that gets
// true owns the slot and must eventually call releaseAttempt; a caller that
// gets false must not — there is nothing to release.
func acquireAttempt(ctx context.Context) bool {
	select {
	case attemptSem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// releaseAttempt releases a slot previously acquired via acquireAttempt. A
// release with no matching acquire panics rather than blocking silently —
// that failure class (an unpaired release stealing a live token from
// another goroutine, permanently hanging its own eventual release) has
// already happened once during this fix's own development; see resetState's
// doc comment in enroll_test.go. A loud, immediate crash beats a silent,
// undiagnosable hang.
func releaseAttempt() {
	select {
	case <-attemptSem:
	default:
		panic("enroll: releaseAttempt called without a matching acquireAttempt")
	}
}

// Status describes the till's registration state for UI surfaces (status-bar
// chip, Settings card).
type Status struct {
	Registered bool
	// ViaMainTill: this replica has no cloud credential of its own (so
	// Registered is false) but its main till registered its device
	// (ut-docs#2753).
	ViaMainTill bool
	StoreID     string
	DeviceID    string
}

// credentialsReady reports whether this till has a store id and merchant
// token it can use right now — explicit (env-pinned) or persisted. It is
// CurrentStatus().Registered's credential test (HasCredentials does NOT use
// it; see there). CurrentStatus used to check only the persisted
// (cur.StoreID/cur.Token) case, missing an env-pinned store id + token with
// no client id — such a till already ticks (the sync loop and check-plan
// handler resolve Effective(cfg) to a usable identity) but Settings showed
// "not registered" (ut-docs#3637). Unlike HasCredentials it ignores the
// endpoint, and it never counts Effective's store-NAME fallback for
// cfg.Marketplace.StoreID as a store id (an env-pinned token with no store
// id at all reads as registered to HasCredentials but not here). Callers
// hold mu (read).
func credentialsReady() bool {
	return (storeIDExplicit || cur.StoreID != "") && (tokenExplicit || cur.Token != "")
}

// HasStoreIdentity reports whether this till has a real store identity: an
// env-pinned store id or a persisted one. It never counts config's store-NAME
// fallback ("My Store") in cfg.Marketplace.StoreID as an identity
// (ut-docs#8012).
func HasStoreIdentity() bool {
	mu.RLock()
	defer mu.RUnlock()
	return storeIDExplicit || cur.StoreID != ""
}

// CurrentStatus returns the live registration state. Explicitly configured
// tills (env identity) count as registered.
func CurrentStatus() Status {
	mu.RLock()
	defer mu.RUnlock()
	registered := explicitConfigured || credentialsReady()
	return Status{
		Registered:  registered,
		ViaMainTill: !registered && vouchedDevice != "" && vouchedDevice == cur.DeviceID,
		StoreID:     displayStoreID,
		DeviceID:    cur.DeviceID,
	}
}

// HasCredentials reports whether cfg's effective marketplace identity
// (Effective(cfg)) has everything needed to call the cloud: an endpoint, a
// store id and a merchant token. Many call sites (the sync loop's gate,
// the check-plan handler, Fleet, diagnostics, issue reports, TSE
// provisioning...) each ran their own copy of this same three-field check
// against Effective(cfg).Marketplace; this and CredentialsComplete (for a
// caller already holding the resolved config) are the one shared predicate
// behind all of them, so they can't drift apart again (ut-docs#3637).
//
// Deliberately re-resolves through Effective(cfg) rather than reusing
// credentialsReady's package-level flags: those flags are only ever set by
// Init, so a cfg built directly (common in tests, and anywhere a caller
// hands enroll a *config.Config that never went through Init/Pair) would
// read as having no credentials even when its own Marketplace fields are
// fully populated. Effective(cfg) already does the right thing for that
// case — it falls back to cfg's own fields whenever nothing overrides them.
func HasCredentials(cfg *config.Config) bool {
	return CredentialsComplete(Effective(cfg).Marketplace)
}

// CredentialsComplete is HasCredentials' test applied to a marketplace
// config the caller has ALREADY resolved (Effective, EnsureRegistered).
// A caller that goes on to use m's endpoint/store/token must guard on m
// itself rather than on HasCredentials(cfg): the latter resolves Effective
// a second time, and a Pair or token rotation in between could let the
// guard pass while the request is built from the other, stale copy.
func CredentialsComplete(m config.MarketplaceConfig) bool {
	return m.EndpointURL != "" && m.StoreID != "" && m.MerchantToken != ""
}

// ForgetReplicaVouch drops the "registered through the main till" state.
// Called when a replica is promoted to main till without a restart
// (ut-docs#2753): it no longer has a main till vouching for it.
func ForgetReplicaVouch() {
	mu.Lock()
	vouchedDevice = ""
	mu.Unlock()
}

// Failures the Settings card names on their own instead of "check the
// internet connection" (ut-docs#3990).
var (
	// ErrNotConfigured: this till has no marketplace endpoint at all.
	ErrNotConfigured = errors.New("marketplace endpoint is not configured")
	// ErrAttemptBusy: another registration attempt held the slot until the
	// caller's deadline; it wraps ctx.Err() too.
	ErrAttemptBusy = errors.New("registration attempt did not start before the caller's deadline (slot held by another attempt)")
	// ErrTillNotRegistered: this till has no store identity yet, so it has
	// nothing to mint a claim code for.
	ErrTillNotRegistered = errors.New("till is not registered with the marketplace yet")
	// ErrStoreUnnamed: the shop has no real name yet (blank or a
	// placeholder, config.IsPlaceholderStoreName), so the till does not
	// create an anonymous cloud store — the cloud would hold a shop nobody
	// can recognise (ut-docs#4272). Registration waits for a shop name.
	ErrStoreUnnamed = errors.New("shop is not named yet; registration waits for a shop name")
)

// AwaitingShopName reports whether registration is currently held back only
// because the shop has no real name: the till is not registered, is not a
// replica (a replica registers through its main till, never anonymously),
// and shopName finds no usable name. Callers that would otherwise trigger
// registration (the setup wizard's tax-plugin install) use it to queue
// their work for after the shop is named instead of failing (ut-docs#4272).
func AwaitingShopName(ctx context.Context, cfg *config.Config, kv Settings) bool {
	return !CurrentStatus().Registered && !isReplica(ctx, kv) && shopName(ctx, cfg, kv) == ""
}

// RegisterHTTPError is a non-2xx answer from one of the cloud's store
// enrolment calls — POST /v1/stores/register (ut-docs#3861), claim-code and
// devices/register (ut-docs#3990) — or a main till relaying the cloud's
// refusal to a replica. Error() keeps the text the log always had; callers
// that show something to an operator branch on Status/Code (see
// IsServiceRefused) instead of printing the raw body.
type RegisterHTTPError struct {
	Op     string // the call, for the log text; empty means "register"
	Status int
	Code   string // the envelope's error.code; empty when the body is not that JSON
	// RetryAfter is the Retry-After header of a refused call, when the cloud sent one.
	RetryAfter string
	Body       string // already length-limited and trimmed
}

func (e *RegisterHTTPError) Error() string {
	op := e.Op
	if op == "" {
		op = "register"
	}
	return fmt.Sprintf("%s returned %d: %s", op, e.Status, e.Body)
}

func newRegisterHTTPError(status int, body string) *RegisterHTTPError {
	return newCloudHTTPError("", status, body)
}

func newCloudHTTPError(op string, status int, body string) *RegisterHTTPError {
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	// Best-effort: a non-JSON or truncated body just leaves Code empty.
	_ = json.Unmarshal([]byte(body), &env)
	return &RegisterHTTPError{Op: op, Status: status, Code: env.Error.Code, Body: body}
}

// ServiceRefusedCode is the cloud's error code for a shop it will not serve;
// a main till relays it to its replicas under the same name (ut-docs#3990).
const ServiceRefusedCode = "service_unavailable"

// IsServiceRefused reports whether the cloud refused to serve this shop
// (HTTP 403 with error code "service_unavailable").
func IsServiceRefused(err error) bool {
	var he *RegisterHTTPError
	return errors.As(err, &he) && he.Status == http.StatusForbidden && he.Code == ServiceRefusedCode
}

// DeviceLiveCode is the cloud's error code (409) for a register of a device
// that was in use in the last 72 h (ut-docs#5145); data.usable_from says when
// it may try again. Mirrors ut-cloud internal/paircontract.DeviceLiveCode.
const DeviceLiveCode = "device_live"

// deviceLiveRetry is how long the lazy path waits when the cloud gave no
// usable usable_from: the till's existing hourly cadence.
const deviceLiveRetry = time.Hour

// IsDeviceLive reports whether err is the cloud refusing to re-register this
// device because it was in use recently (HTTP 409 device_live), with the time
// it may try again. usableFrom is zero when the answer carried none, or one
// that does not parse. The refusal is not a lockout: the till keeps selling
// and RegisterBlockedUntil keeps the lazy path quiet until then.
func IsDeviceLive(err error) (usableFrom time.Time, ok bool) {
	var he *RegisterHTTPError
	if !errors.As(err, &he) || he.Status != http.StatusConflict || he.Code != DeviceLiveCode {
		return time.Time{}, false
	}
	var env struct {
		Data struct {
			UsableFrom string `json:"usable_from"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(he.Body), &env) == nil {
		if at, perr := time.Parse(time.RFC3339, strings.TrimSpace(env.Data.UsableFrom)); perr == nil {
			return at.UTC(), true
		}
	}
	return time.Time{}, true
}

// RegisterBlockedUntil is when the lazy registration path may call the cloud
// again after a device_live refusal; zero when there is no block in force (none
// stored, unreadable, or already past). Local only, never a network call.
func RegisterBlockedUntil(ctx context.Context, kv Settings) time.Time {
	v, _, err := kv.Get(ctx, keyRegisterBlockedUntil)
	if err != nil || strings.TrimSpace(v) == "" {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(v))
	if err != nil || !at.After(time.Now()) {
		return time.Time{}
	}
	return at.UTC()
}

// The cloud's codes for the anonymous re-register proof (ut-docs#5145;
// ut-cloud internal/paircontract).
const (
	ReregisterChallengeRequiredCode = "key_required"
	StoreNotReusableCode            = "store_not_reusable"
	maxDeviceLiveBlock              = 72*time.Hour + time.Hour // L3: usable_from is capped here
	maxChallengeLen                 = 128
)

// ErrUpdateNeeded: the cloud wants a proof this build cannot make (key_required
// with no usable challenge). The till says "update this till"; nothing is sent.
var ErrUpdateNeeded = errors.New("the cloud asked for a key proof this till cannot make; the till's software is too old")

// ErrReconnectUnavailable: Reconnect and StartAsNewStore only apply to a
// main or standalone till, and Reconnect only to a registered one.
var ErrReconnectUnavailable = errors.New("this till cannot reconnect or start a new shop this way")

// ErrReconnectOtherShop: the cloud answered a Reconnect for a different shop
// than the one the till asked to rejoin. Not a cloud code, so it is no
// *RegisterHTTPError; nothing was persisted (ut-docs#6424 T1).
var ErrReconnectOtherShop = errors.New("reconnect: the cloud answered for a different shop than the one this till asked to rejoin")

// IsReconnectOtherShop reports whether err is ErrReconnectOtherShop.
func IsReconnectOtherShop(err error) bool { return errors.Is(err, ErrReconnectOtherShop) }

// keyRefusedError: the cloud knows another key for this device and refused the
// signed proof (or the till has no key to sign with).
type keyRefusedError struct{ cause error }

func (e *keyRefusedError) Error() string {
	return "register: the cloud knows another approval key for this till: " + e.cause.Error()
}
func (e *keyRefusedError) Unwrap() error { return e.cause }

// IsKeyRefused reports whether err is the cloud refusing this till's key proof.
func IsKeyRefused(err error) bool {
	var k *keyRefusedError
	return errors.As(err, &k)
}

// IsUpdateNeeded reports whether err is the "software too old" case.
func IsUpdateNeeded(err error) bool { return errors.Is(err, ErrUpdateNeeded) }

func httpCode(err error, status int, code string) bool {
	var he *RegisterHTTPError
	return errors.As(err, &he) && he.Status == status && (code == "" || he.Code == code)
}

// IsStoreNotReusable: the shop this till asked to rejoin was claimed or removed.
func IsStoreNotReusable(err error) bool {
	return httpCode(err, http.StatusConflict, StoreNotReusableCode)
}

// IsRateLimited: the cloud's limiter answered 429. Not a block.
func IsRateLimited(err error) bool { return httpCode(err, http.StatusTooManyRequests, "") }

// IsServerError: the cloud answered with a 5xx (it was reached, it failed).
func IsServerError(err error) bool {
	var he *RegisterHTTPError
	return errors.As(err, &he) && he.Status >= 500
}

// KeyRefusedAt is when the cloud refused this till's key proof; zero when it
// has not (or the value is unreadable). Local only.
func KeyRefusedAt(ctx context.Context, kv Settings) time.Time {
	v, _, err := kv.Get(ctx, keyRegisterKeyRefused)
	if err != nil || strings.TrimSpace(v) == "" {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(v))
	if err != nil {
		return time.Time{}
	}
	return at.UTC()
}

// challengeOf reads data.challenge from a key_required body; ok only for a
// short, single-line value.
func challengeOf(body string) (string, bool) {
	var env struct {
		Data struct {
			Challenge string `json:"challenge"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(body), &env) != nil {
		return "", false
	}
	c := env.Data.Challenge
	if c == "" || len(c) > maxChallengeLen || strings.ContainsAny(c, "\r\n") {
		return "", false
	}
	return c, true
}

// noteRegisterOutcome persists a device_live block (usable_from, else an
// hour) and clears it on success. Best-effort: a failed write only means one
// more refused attempt later.
func noteRegisterOutcome(ctx context.Context, kv Settings, err error) {
	if usable, ok := IsDeviceLive(err); ok {
		if usable.IsZero() || !usable.After(time.Now()) {
			usable = time.Now().Add(deviceLiveRetry)
		} else if cap := time.Now().Add(maxDeviceLiveBlock); usable.After(cap) {
			usable = cap // L3: a far-future usable_from must not silence the lazy path for good
		}
		if serr := kv.Set(ctx, keyRegisterBlockedUntil, usable.UTC().Format(time.RFC3339)); serr != nil {
			logging.L().Warnf("enrolment: persist register block: %v", serr)
		}
		noteRearm(ctx, kv)
		return
	}
	if IsKeyRefused(err) {
		if serr := kv.Set(ctx, keyRegisterKeyRefused, time.Now().UTC().Format(time.RFC3339)); serr != nil {
			logging.L().Warnf("enrolment: persist key refusal: %v", serr)
		}
		return
	}
	if err == nil {
		for _, key := range []string{keyRegisterBlockedUntil, keyRegisterKeyRefused, keyRegisterRearms, keyInUseElsewhere} {
			if v, _, gerr := kv.Get(ctx, key); gerr == nil && v != "" {
				if serr := kv.Set(ctx, key, ""); serr != nil {
					logging.L().Warnf("enrolment: clear %s: %v", key, serr)
				}
			}
		}
	}
}

// noteRearm counts a device_live re-arm and, past maxRegisterRearms, records
// the two-machines state.
func noteRearm(ctx context.Context, kv Settings) {
	v, _, _ := kv.Get(ctx, keyRegisterRearms)
	n, _ := strconv.Atoi(strings.TrimSpace(v))
	n++
	if err := kv.Set(ctx, keyRegisterRearms, strconv.Itoa(n)); err != nil {
		logging.L().Warnf("enrolment: persist register re-arm count: %v", err)
	}
	if n > maxRegisterRearms && !InUseElsewhere(ctx, kv) {
		if err := kv.Set(ctx, keyInUseElsewhere, time.Now().UTC().Format(time.RFC3339)); err != nil {
			logging.L().Warnf("enrolment: persist in-use-elsewhere state: %v", err)
		}
	}
}

// RegisterNow performs one immediate, synchronous registration (and signing
// key fetch) attempt — the (removed) registration button. The background
// retry loop keeps running regardless; attempts are serialized. Bounded by
// ctx end to end (ut-docs#1298): if the attempt slot is held by the
// background loop's own longer-bounded work when ctx expires, RegisterNow
// gives up rather than blocking past its caller's own deadline.
func RegisterNow(ctx context.Context, cfg *config.Config, kv Settings) (Status, error) {
	eff := Effective(cfg)
	m := eff.Marketplace
	if m.EndpointURL == "" {
		return CurrentStatus(), ErrNotConfigured
	}
	if !acquireAttempt(ctx) {
		// acquireAttempt only returns false via ctx's own Done case, so
		// ctx.Err() is guaranteed non-nil here — wrap it rather than a
		// static string, so a caller can errors.Is(err,
		// context.DeadlineExceeded) and so the message names the real
		// cause (the attempt slot was held) instead of guessing.
		return CurrentStatus(), fmt.Errorf("%w: %w", ErrAttemptBusy, ctx.Err())
	}
	defer releaseAttempt()
	return registerLocked(ctx, cfg, kv, "")
}

// registerLocked is RegisterNow's body; the caller holds the attempt slot.
// expectStoreID is only ever set by Reconnect.
func registerLocked(ctx context.Context, cfg *config.Config, kv Settings, expectStoreID string) (Status, error) {
	m := Effective(cfg).Marketplace
	var firstErr error
	if s := CurrentStatus(); !s.Registered {
		// A replica never creates its own anonymous store — that would split
		// the shop in the cloud; its credential comes from the main till
		// (ut-docs#2730). A main/standalone till never creates an anonymous
		// store for a shop with no real name (ut-docs#4272): it waits until
		// the wizard or Settings names the shop.
		var registerFn func() error
		if isReplica(ctx, kv) {
			registerFn = func() error { return registerOnReplica(ctx, m, kv) }
		} else if isAnonymousRegister(ctx) {
			// ADR-0238 d1 (supersedes ADR-0200 s1): the automatic register
			// carries the shop name too; registerSend leaves it out until
			// checkin-notice-v3 was shown, or when the name is refused.
			name := shopName(ctx, cfg, kv)
			registerFn = func() error { return register(ctx, m, name, kv, expectStoreID) }
		} else if name := shopName(ctx, cfg, kv); name != "" {
			registerFn = func() error { return register(ctx, m, name, kv, expectStoreID) }
		} else {
			registerFn = func() error { return ErrStoreUnnamed }
		}
		err := registerFn()
		noteRegisterOutcome(ctx, kv, err) // ut-docs#5145
		if err != nil {
			firstErr = err
		}
	}
	if m.PublicKey == "" {
		mu.RLock()
		haveKey := cur.PublicKey != ""
		mu.RUnlock()
		if !haveKey {
			if err := fetchSigningKey(ctx, m.EndpointURL, kv); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return CurrentStatus(), firstErr
}

// reconnectGate: Reconnect and StartAsNewStore are for a main or standalone
// till whose cloud identity is its own (not a replica's, not pinned by the
// environment).
func reconnectGate(ctx context.Context, kv Settings) error {
	if isReplica(ctx, kv) || CurrentStatus().ViaMainTill {
		return ErrReconnectUnavailable
	}
	mu.RLock()
	pinned := tokenExplicit || explicitConfigured || deviceIDExplicit || storeIDExplicit
	mu.RUnlock()
	if pinned {
		return ErrPairIdentityPinned
	}
	return nil
}

// CanReconnect reports whether Reconnect and StartAsNewStore apply to this till
// (a main or standalone till with its own, not environment-pinned, identity).
// A local read; Settings shows the two actions only when it is true.
func CanReconnect(ctx context.Context, kv Settings) bool { return reconnectGate(ctx, kv) == nil }

// Reconnect re-registers a REGISTERED till whose cloud sign-in was refused
// (ADR-0116 D6, ut-docs#5145), keeping its device id and shop. The register call
// carries expect_store_id, so the cloud answers store_not_reusable instead of
// minting a new shop. The dead credential is not dropped first: on 200 the new
// token overwrites it in place, and on any refusal the till is exactly as it
// was. An operator action, never called by a background loop.
func Reconnect(ctx context.Context, cfg *config.Config, kv Settings) (Status, error) {
	m := Effective(cfg).Marketplace
	if m.EndpointURL == "" {
		return CurrentStatus(), ErrNotConfigured
	}
	if err := reconnectGate(ctx, kv); err != nil {
		return CurrentStatus(), err
	}
	if !acquireAttempt(ctx) {
		return CurrentStatus(), fmt.Errorf("%w: %w", ErrAttemptBusy, ctx.Err())
	}
	defer releaseAttempt()
	mu.RLock()
	storeID := cur.StoreID
	registered := cur.Token != "" && storeID != ""
	mu.RUnlock()
	if !registered {
		return CurrentStatus(), ErrReconnectUnavailable
	}
	// The name goes as the till has it, blank included: the cloud's re-use path
	// ignores a blank name, while a made-up one (the store id) would be adopted
	// and rename an unnamed shop (v2 M5).
	err := register(ctx, m, shopName(ctx, cfg, kv), kv, storeID)
	noteRegisterOutcome(ctx, kv, err)
	return CurrentStatus(), err
}

// StartAsNewStore is "Register as a new shop" (ADR-0116 D6, ut-docs#5145,
// ut-docs#6424): the cloud is asked first. The register goes out under a fresh
// device id the till has not saved; only on a 2xx does the till do the identity
// wipe of pairing (the id and the new shop's credential replace the old ones)
// and report the left shop. On any other answer, a network failure or a
// cancelled ctx, nothing local changed: the old identity, its lock-out marks
// and its off-site backup key are exactly as they were. The attempt slot is
// held from before the send until after the commit. Local sales data is never
// touched.
func StartAsNewStore(ctx context.Context, cfg *config.Config, kv Settings) (Status, error) {
	m := Effective(cfg).Marketplace
	if m.EndpointURL == "" {
		return CurrentStatus(), ErrNotConfigured
	}
	if err := reconnectGate(ctx, kv); err != nil {
		return CurrentStatus(), err
	}
	if !acquireAttempt(ctx) {
		return CurrentStatus(), fmt.Errorf("%w: %w", ErrAttemptBusy, ctx.Err())
	}
	defer releaseAttempt()
	// Re-check now the slot is ours: the till may have changed while we waited
	// (e.g. healed by the ADR-0222 recover), and must not move shops then.
	if err := reconnectGate(ctx, kv); err != nil {
		return CurrentStatus(), err
	}
	name := shopName(ctx, cfg, kv)
	if name == "" {
		return CurrentStatus(), ErrStoreUnnamed
	}
	candidate := "till-" + uuid.NewString()
	// No noteRegisterOutcome: its block marks would describe a device id the
	// till never adopted.
	res, err := registerSend(ctx, m, name, kv, "", candidate, true)
	if err != nil {
		return CurrentStatus(), err
	}
	// The cloud said yes: never half-adopt it because the caller went away.
	commit := context.WithoutCancel(ctx)
	oldStore := resetIdentityForPair(commit, kv, false, candidate)
	for _, key := range []string{keyRegisterBlockedUntil, keyRegisterKeyRefused, keyRegisterRearms, keyInUseElsewhere} {
		if err := kv.Set(commit, key, ""); err != nil {
			logging.L().Warnf("enrolment: new shop: clear %s: %v", key, err)
		}
	}
	adoptRegistered(commit, kv, m, candidate, res)
	// The till left the old shop: its off-site backup key file goes now, not
	// before the cloud accepted the new one (ADR-0199 D2, ut-docs#6612).
	storeLeft(commit, kv, oldStore, res.storeID)
	var keyErr error
	if m.PublicKey == "" {
		mu.RLock()
		haveKey := cur.PublicKey != ""
		mu.RUnlock()
		if !haveKey {
			keyErr = fetchSigningKey(commit, m.EndpointURL, kv)
		}
	}
	if keyErr != nil {
		return CurrentStatus(), fmt.Errorf("%w: %w", ErrNewShopKeyLater, keyErr)
	}
	return CurrentStatus(), nil
}

// ErrNewShopKeyLater: StartAsNewStore adopted the new shop, but the follow-up
// signing-key fetch failed. The till IS in the new shop; callers treat this as
// success and the key is fetched again later.
var ErrNewShopKeyLater = errors.New("enroll: registered as a new shop, signing key fetch failed")

// Init loads (or creates) this till's marketplace identity, fills the empty
// cfg.Marketplace fields from it, and — when the till is not yet enrolled and
// not explicitly configured — starts a background registration loop. Call once
// at startup, after LoadRuntimeConfig and before the server starts. wg is
// marked Done once that background loop (if started) has fully exited, so
// callers can wait out shutdown instead of returning while it still runs.
func Init(ctx context.Context, cfg *config.Config, kv Settings, wg *sync.WaitGroup) {
	log := logging.L()
	ReleaseRegistration() // a hold never outlives the process state it guarded
	resetMoveState()      // ut-docs#5127: moves belong to the identity loaded below
	// Locals here; the mu-guarded globals are set under the lock below
	// (ut-docs#3021).
	storeIDExplicitLocal := os.Getenv("UT_MARKETPLACE_STORE_ID") != ""
	// At this point cfg.Marketplace.ClientID can only have come from the
	// environment; a non-empty value means the operator configured a merchant
	// identity themselves, so auto-enrolment must not mint another one.
	clientIDExplicit := cfg.Marketplace.ClientID != ""
	// Same for the merchant token: only the environment can have set it yet.
	tokenExplicitLocal := cfg.Marketplace.MerchantToken != ""
	deviceIDExplicitLocal := cfg.Marketplace.DeviceID != ""

	get := func(key string) string {
		v, _, err := kv.Get(ctx, key)
		if err != nil {
			log.Warnf("enrolment: read setting %s: %v", key, err)
		}
		return v
	}
	// ut-docs#2730: a replica whose device id was copied from another till
	// mints its own before anything below reads it. Operator-pinned
	// identities (env) are left alone.
	if cfg.Marketplace.DeviceID == "" && !clientIDExplicit {
		repairCopiedIdentity(ctx, kv, get)
	}
	replica := strings.TrimSpace(get(keySyncPrimaryURL)) != ""
	id := identity{
		DeviceID:   get(keyDeviceID),
		StoreID:    get(keyStoreID),
		MerchantID: get(keyMerchantID),
		Token:      get(keyToken),
		PublicKey:  get(keyPublicKey),
	}
	if id.DeviceID == "" {
		id.DeviceID = cfg.Marketplace.DeviceID
		if id.DeviceID == "" {
			id.DeviceID = "till-" + uuid.NewString()
		}
		if err := kv.Set(ctx, keyDeviceID, id.DeviceID); err != nil {
			log.Warnf("enrolment: persist device_id: %v", err)
		}
	}
	// ut-docs#2753: read before taking mu, like the reads above.
	vouched := ""
	if replica && !clientIDExplicit && id.DeviceID != "" && get(keyDeviceRegistered) == id.DeviceID {
		vouched = id.DeviceID
	}
	mu.Lock()
	cur = id
	explicitConfigured = clientIDExplicit
	storeIDExplicit = storeIDExplicitLocal
	tokenExplicit = tokenExplicitLocal
	deviceIDExplicit = deviceIDExplicitLocal
	identityReplaced = false
	vouchedDevice = vouched
	if clientIDExplicit {
		displayStoreID = cfg.Marketplace.StoreID
	} else {
		displayStoreID = id.StoreID
	}
	mu.Unlock()

	// Startup fill: explicit (env) values win, the persisted identity fills
	// the gaps. Safe to mutate cfg here — the server hasn't started yet.
	setApprovalReportKV(kv)
	m := &cfg.Marketplace
	// ut-docs#5127: once per start, in the background, offline-safe. Runs
	// after the startup fill below on the same config copy.
	defer func() { kickApprovalKeyReportUnlessStopped(ctx, kv, *m, wg) }()
	if m.DeviceID == "" {
		m.DeviceID = id.DeviceID
	}
	if m.ClientID == "" {
		m.ClientID = id.MerchantID
	}
	if id.StoreID != "" && !storeIDExplicitLocal {
		m.StoreID = id.StoreID
	}
	if compiled := buildinfo.MarketplacePublicKey; compiled != "" {
		m.PublicKey = compiled // ADR-0158: the persisted key never replaces it
	} else if m.PublicKey == "" {
		m.PublicKey = id.PublicKey
	}
	if m.MerchantToken == "" {
		m.MerchantToken = id.Token
	}

	if m.EndpointURL == "" {
		return
	}
	// ADR-0200 (ut-docs#6559): a set-up till registers ITSELF, from one
	// background loop (startAutoRegister) that re-asks the honesty guards
	// before every attempt: a real release, not a demo or test till, not
	// stopped, the notice shown. It never runs on the sale,
	// setup or start path. EnsureRegistered stays the fallback a plugin
	// download or install uses. The signing-key fetch is still lazy
	// (EnsureSigningKey, ADR-0148 audit item 3, ut-docs#3625): a till that
	// never installs, updates or imports a plugin never calls out for it.
	// The device loop below registers this device under the shop's store, for
	// a main till that already has a store identity (one store, many devices).
	//
	// A replica's device registration goes through its main till
	// (replicaLoop, ut-docs#2730); only a main/standalone till registers its
	// own device under the store here.
	if !replica && !clientIDExplicit {
		startAutoRegister(ctx, cfg, kv, wg)
	}
	needDevice := !replica && !clientIDExplicit && m.StoreID != "" && m.MerchantToken != "" && get(keyDeviceRegistered) != id.DeviceID
	deviceName := DeviceName(ctx, kv)
	if replica && !clientIDExplicit {
		wg.Add(1)
		go func() {
			defer logging.RecoverAndLog("enroll.replicaLoop")
			defer wg.Done()
			replicaLoop(ctx, *m, kv)
		}()
	}
	if !needDevice {
		return
	}
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("enroll.run")
		defer wg.Done()
		run(ctx, *m, deviceName, kv)
	}()
}

// EnsureSigningKey returns the effective config, first fetching the
// marketplace's release-signing key when neither the operator nor an earlier
// fetch supplied one. The fetch is lazy (ADR-0148 audit item 3, ut-docs#3625):
// call it only as part of an action that verifies a plugin bundle — install,
// update, store install, file import, a cloud-pushed install — never as a
// standalone background fetch. It waits at most lazyKeyTimeout, so an
// offline till's import is not held for the full client timeout. Failure is
// non-fatal: the returned config simply has no key, and the caller's
// verifier refuses a marketplace bundle the way it always has without one.
// The next action retries.
func EnsureSigningKey(ctx context.Context, cfg *config.Config, kv Settings) config.Config {
	eff := Effective(cfg)
	if eff.Marketplace.PublicKey != "" || eff.Marketplace.EndpointURL == "" {
		return eff
	}
	ctx, cancel := context.WithTimeout(ctx, lazyKeyTimeout)
	defer cancel()
	if !acquireAttempt(ctx) {
		return eff // timed out while a RegisterNow or the device loop held the slot
	}
	defer releaseAttempt()
	// A RegisterNow holding the slot may have fetched it meanwhile.
	mu.RLock()
	haveKey := cur.PublicKey != ""
	mu.RUnlock()
	if !haveKey {
		if err := fetchSigningKey(ctx, eff.Marketplace.EndpointURL, kv); err != nil {
			logging.L().Infof("enrolment: lazy signing-key fetch failed (next plugin action retries): %v", err)
		}
	}
	return Effective(cfg)
}

// registrationHoldMax bounds HoldRegistration: it must outlive the wizard's
// own 30-minute pairing hold (pages.cloudPairHold) but can never strand a
// till if nothing releases it (the wizard expires its held pairing lazily,
// only when someone calls it again).
const registrationHoldMax = 35 * time.Minute

// registrationHeldUntil is the unix-nano deadline of the hold; 0 = none.
var registrationHeldUntil atomic.Int64

// HoldRegistration makes EnsureRegistered a no-op (it returns the effective
// config without registering) until ReleaseRegistration, or at most
// registrationHoldMax. The first-boot wizard takes it while a cloud pairing
// is held in memory, so a plugin install queued before the pairing is saved
// cannot register a till-born store that Commit would then orphan
// (ut-docs#5127). Idempotent (a repeat refreshes the deadline); one Release
// ends it. An explicit RegisterNow is deliberately not affected (it is only
// reachable after setup); do not move the check into it.
func HoldRegistration() {
	registrationHeldUntil.Store(time.Now().Add(registrationHoldMax).UnixNano())
}

// ReleaseRegistration ends HoldRegistration.
func ReleaseRegistration() { registrationHeldUntil.Store(0) }

// RegistrationHeld reports whether HoldRegistration is in force.
func RegistrationHeld() bool {
	until := registrationHeldUntil.Load()
	return until != 0 && time.Now().UnixNano() < until
}

// lazySkipLast is the last reason logLazySkip logged, so a till that cannot
// register logs each distinct reason once, not once per plugin click.
var lazySkipLast atomic.Value

func logLazySkip(reason string) {
	if prev, _ := lazySkipLast.Load().(string); prev == reason {
		return
	}
	lazySkipLast.Store(reason)
	logging.L().Infof("enrolment: plugin-download registration skipped (%s): automatic registration is off on this till", reason)
}

// EnsureRegistered returns the effective config, first enrolling the till
// when it isn't registered yet: store registration is lazy, and a plugin
// download/install is the first interaction that actually needs a store
// identity (entitlements hang off it). Failure is non-fatal — the effective
// config is returned regardless and the caller's marketplace call surfaces
// its own error; the next attempt retries.
func EnsureRegistered(ctx context.Context, cfg *config.Config, kv Settings) config.Config {
	if RegistrationHeld() {
		// A cloud pairing is held (my.-first wizard, ADR-0166): the till is
		// about to adopt that shop's identity, so creating a till-born store
		// now would leave it behind as an orphan (ut-docs#5127). Callers
		// retry after the pairing is saved.
		return Effective(cfg)
	}
	if s := CurrentStatus(); !s.Registered {
		// ADR-0200 §5/§6 (ut-docs#6559, #7657): this lazy fallback is
		// automatic, so it passes every honesty guard of the auto loop, the
		// stop switch included (release build, not demo/never-register, set
		// up, notice shown, not a replica). Explicit operator
		// actions (claim code, pair, new shop, move) never pass through here
		// and stay allowed.
		if ok, why := ReportingAllowed(ctx, cfg, kv); !ok {
			logLazySkip(why)
			return Effective(cfg)
		}
		// ut-docs#7097 (AC9): a restored till never auto-registers as a new shop.
		if RestoredState(ctx, kv) {
			return Effective(cfg)
		}
		// ut-docs#5145: the cloud said this device was in use recently; the
		// lazy path stays quiet until usable_from (a deliberate operator
		// action still tries). Local read, so the till never waits on it.
		if !RegisterBlockedUntil(ctx, kv).IsZero() || keyRefusedHolds(ctx, kv) || InUseElsewhere(ctx, kv) {
			return Effective(cfg)
		}
		// Still waits for a real shop name (ut-docs#4272, unchanged for this
		// fallback), but then sends none: an automatic register carries no
		// shop name and no till name (owner decision, ADR-0200).
		if shopName(ctx, cfg, kv) == "" {
			logging.L().Infof("enrolment: registration waits until the shop is named (marketplace call will surface it)")
			return Effective(cfg)
		}
		if _, err := RegisterNow(withAnonymousRegister(ctx), cfg, kv); err != nil {
			if errors.Is(err, ErrStoreUnnamed) {
				logging.L().Infof("enrolment: registration waits until the shop is named (marketplace call will surface it)")
			} else {
				logging.L().Infof("enrolment: lazy registration failed (marketplace call will surface it): %v", err)
			}
		}
	}
	return Effective(cfg)
}

// Effective returns a copy of cfg with the live enrolled identity applied
// (explicit configuration still wins). Handlers use it per request so a till
// that enrols after boot installs plugins without a restart; reading through
// a copy keeps the shared config race-free.
func Effective(cfg *config.Config) config.Config {
	out := *cfg
	m := &out.Marketplace
	mu.RLock()
	defer mu.RUnlock()
	// After Pair, the live identity wins over Init's startup copy in cfg
	// unless the environment pinned it (identityReplaced). The store id
	// follows the same rule, including when Pair cleared it (a refused pair
	// on a main till must not keep reporting the startup store).
	if m.DeviceID == "" || (identityReplaced && !deviceIDExplicit) {
		m.DeviceID = cur.DeviceID
	}
	if m.ClientID == "" || (identityReplaced && !explicitConfigured) {
		m.ClientID = cur.MerchantID
	}
	if (cur.StoreID != "" || identityReplaced) && !storeIDExplicit {
		m.StoreID = cur.StoreID
	}
	if m.PublicKey == "" {
		m.PublicKey = cur.PublicKey
	}
	// ADR-0158: a compiled-in key is the only key; neither the persisted /
	// fetched key nor a caller's copy replaces it.
	if compiled := buildinfo.MarketplacePublicKey; compiled != "" {
		m.PublicKey = compiled
	}
	m.MerchantToken = liveToken(m.MerchantToken)
	return out
}

// liveToken is the bearer to send given the caller's (possibly startup)
// copy: the env-pinned token when there is one, else the live persisted
// token, else the copy — never the copy once Pair replaced the identity
// (identityReplaced). Callers hold mu (read).
func liveToken(copyToken string) string {
	if copyToken == "" || (!tokenExplicit && (cur.Token != "" || identityReplaced)) {
		return cur.Token
	}
	return copyToken
}

// run retries the device-under-store registration until it succeeds or the
// till shuts down. Best-effort by design: the till is fully usable offline
// the whole time.
func run(ctx context.Context, m config.MarketplaceConfig, deviceName string, kv Settings) {
	log := logging.L()
	for attempt := 0; ; attempt++ {
		if !acquireAttempt(ctx) {
			return // ctx done while waiting for a concurrent RegisterNow to finish
		}
		// Register this device under the shop's store. The store token —
		// shared by every till in the shop — authenticates the call.
		if registrationStopped(ctx, kv) {
			// ADR-0200: stopped = nothing automatic. Keep polling so
			// switching it back on resumes without a restart.
			releaseAttempt()
			if !autoWait(ctx, autoPollEvery) {
				return
			}
			continue
		}
		m.StoreID, m.MerchantToken = currentStoreAuth(m)
		err := registerDevice(ctx, m, deviceName, kv)
		releaseAttempt()
		if err == nil {
			return
		}
		log.Infof("enrolment: register device under store failed (will retry): %v", err)
		delay := retryDelays[len(retryDelays)-1]
		if attempt < len(retryDelays) {
			delay = retryDelays[attempt]
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// regionForCountry derives the region auto-sent at store registration from
// the shop's chosen country (store.country, ADR-0026 setup wizard) — no new
// setup step for the shop owner. It returns "de" iff country is, after
// trimming whitespace and uppercasing, exactly the ISO-3166 alpha-2 code
// "DE"; any other value (including an empty/unset country, a 3-letter code,
// or garbage/unicode input) returns "" with no panic. This is a jurisdiction
// match, not a language match — ADR-0049 cares about the shop's legal
// jurisdiction, so "de-AT"/"de-CH"-style language confusion must not apply
// here (there is no such ambiguity with a country code, but the exactness is
// deliberate: e.g. "DEU" must NOT match).
func regionForCountry(country string) string {
	if strings.ToUpper(strings.TrimSpace(country)) == "DE" { // core-neutral:allow ADR-0049 hosting-region routing, not a feature gate
		return "de"
	}
	return ""
}

// shopName is the name registration sends: the live store.name setting,
// falling back to cfg.StoreName when it is unset, blank or unreadable
// (ut-docs#2776). A failed read never fails registration. A placeholder
// ("My Store", which migration 001 seeds) is never sent (ut-docs#3096):
// with no real name anywhere it returns "", and RegisterNow then does not
// register at all — it returns ErrStoreUnnamed and registration waits for a
// shop name (ut-docs#4272).
func shopName(ctx context.Context, cfg *config.Config, kv Settings) string {
	if v, _, err := kv.Get(ctx, StoreNameSettingsKey); err == nil && !config.IsPlaceholderStoreName(v) {
		return strings.TrimSpace(v)
	}
	if !config.IsPlaceholderStoreName(cfg.StoreName) {
		return strings.TrimSpace(cfg.StoreName)
	}
	return ""
}

// MaxTillNameRunes is the longest till name (ut-docs#396), the same limit the
// Settings field, the wizard and the cloud's rename_till use.
const MaxTillNameRunes = 60

// CleanTillName is the till name a till sends to the cloud (ut-docs#7717):
// config.NormalizePlaceName (no control, bidi-control or invisible format
// characters; ZWNJ/ZWJ allowed) and at most MaxTillNameRunes runes, else "".
func CleanTillName(name string) string {
	n, err := config.NormalizePlaceName(name)
	if err != nil || utf8.RuneCountInString(n) > MaxTillNameRunes {
		return ""
	}
	return n
}

// countryCode normalises a stored country setting to an upper-case ISO
// 3166-1 alpha-2 code, or "" when it is not exactly two ASCII letters A-Z.
// It validates shape only; deciding which countries are served is the
// cloud's job (ut-docs#3849).
func countryCode(v string) string {
	c := strings.ToUpper(strings.TrimSpace(v))
	if len(c) != 2 {
		return ""
	}
	for i := 0; i < 2; i++ {
		if c[i] < 'A' || c[i] > 'Z' {
			return ""
		}
	}
	return c
}

// register performs the anonymous enrolment call and persists the returned
// identity (ADR-0013 layer 1; marketplace handler: /api/v1/stores/register).
// The shop's chosen country (StoreCountrySettingsKey, read once from kv) is
// mapped to a region (regionForCountry); when it maps to one, that region
// rides along in the payload so a fresh German till lands in the right
// merchant region with no extra setup step. The same country is also sent as
// an ISO 3166-1 alpha-2 "country" (countryCode) when it is well-formed, so
// the cloud can refuse enrolment for countries it does not serve
// (ut-docs#3849); the till holds no country list itself. A failed/absent
// settings read is treated as "no signal" — best-effort, same tolerant
// pattern used elsewhere in this file — and never fails registration.
func register(ctx context.Context, m config.MarketplaceConfig, storeName string, kv Settings, expectStoreID string) error {
	mu.RLock()
	deviceID := cur.DeviceID
	mu.RUnlock()
	res, err := registerSend(ctx, m, storeName, kv, expectStoreID, deviceID, false)
	if err != nil {
		return err
	}
	adoptRegistered(ctx, kv, m, deviceID, res)
	return nil
}

// registerResult is what a 2xx register answer carries, held back until the
// caller decides to adopt it (adoptRegistered).
type registerResult struct {
	storeID, merchantID, token string
	termsSent                  string // the terms version this request carried; "" when none
}

// registerSend is the HTTP half of register: it POSTs /v1/stores/register as
// deviceID (including the key_required retry and the other-shop check) and
// writes no enrolment state: no identity in kv or memory, no markers (it may
// read kv and the signing-key cache, and log). Register
// as a new shop relies on that to stay undoable until the cloud said yes
// (ut-docs#6424).
func registerSend(ctx context.Context, m config.MarketplaceConfig, storeName string, kv Settings, expectStoreID, deviceID string, newShop bool) (registerResult, error) {
	var region, country string
	if v, _, err := kv.Get(ctx, StoreCountrySettingsKey); err == nil {
		region = regionForCountry(v)
		country = countryCode(v)
	}

	fields := map[string]any{
		"device_id": deviceID,
		"version":   buildinfo.Version,
	}
	// ADR-0238 d1/d4 (ut-docs#7717, legal #7716 H1: "no name leaves before
	// v3 in ANY register"): every register, automatic or operator-initiated
	// (Reconnect, Register as a new shop), carries the shop name and till name
	// only after checkin-notice-v3 was shown on this till, and only values the
	// till's own rules accept; a refused one is left out and the register goes
	// on. Before v3 the cloud keeps (or creates) the store unnamed and the
	// first check-in after the notice names it.
	//
	// ADR-0238 d5: "Send usage facts" off is the shop's objection, and the
	// notice says a stopped till stops sending its names. The automatic and
	// lazy registers never run while stopped; an operator-initiated one still
	// does, without the names (a shop with an account gets them from the full
	// report of its cloud features).
	if NoticeShown(ctx, kv) && !Stopped(ctx, kv) {
		if n, err := config.NormalizeStoreName(storeName); err == nil {
			fields["store_name"] = n
		}
		if tn := CleanTillName(DeviceName(ctx, kv)); tn != "" {
			fields["device_name"] = tn
		}
	}
	if region != "" {
		fields["region"] = region
	}
	if country != "" {
		fields["country"] = country
	}
	// Best-effort like region: the cloud merges/retires older rows by the
	// till's stable id (ut-docs#2802). A joined till registers through
	// registerOnReplica, so a till reaching here is a main/standalone one: it
	// reports the cloud id it kept from an earlier join, else its own LAN id
	// (discovery.ReportedTillID, ut-docs#3307) — the same id its heartbeat
	// carries.
	if tid, err := discovery.ReportedTillID(ctx, kv); err == nil && strings.TrimSpace(tid) != "" {
		fields["till_id"] = strings.TrimSpace(tid)
	}
	fields["platform"] = devicePlatform()
	// ut-docs#5127: the approval key is pinned in the transaction that
	// mints the token. A till with no usable key still registers.
	ak := approvalkey.Shared().Report(deviceID, "")
	if expectStoreID != "" {
		fields["expect_store_id"] = expectStoreID // ut-docs#5145: reconnect, never a new shop
	}
	// The operator's acceptance of the cloud terms (ut-docs#4717), only when
	// the current version was accepted on this till. Operator-initiated
	// registrations collect it first, as do the plugin store's Download and
	// install-from-marketplace (ut-docs#4791); the other lazy triggers
	// (wizard base plugins, cloud-directed installs, update, TSE) send it only
	// if already recorded. "Register as a new shop" sends none: what is stored
	// was accepted for the shop the till leaves (review 2026-12-31).
	termsSent := ""
	if !newShop {
		for k, v := range termsFields(ctx, kv) {
			fields[k] = v
		}
		termsSent, _ = fields["terms_version"].(string)
	}
	url := strings.TrimRight(m.EndpointURL, "/") + "/v1/stores/register"
	// send posts the register body with the given approval_key object (nil:
	// none) and returns the response, a 2xx for the caller to decode.
	send := func(akObj map[string]any) (*http.Response, error) {
		if akObj != nil {
			fields["approval_key"] = akObj
		}
		payload, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		return httpClient.Do(req)
	}
	var akObj map[string]any
	if ak != nil {
		akObj = map[string]any{"kid": ak["kid"], "public_key": ak["public_key"], "pop": ak["pop"]}
	}
	resp, err := send(akObj)
	if err != nil {
		return registerResult{}, err
	}
	defer func() { resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		he := newRegisterHTTPError(resp.StatusCode, strings.TrimSpace(string(body)))
		if resp.StatusCode != http.StatusConflict || he.Code != ReregisterChallengeRequiredCode {
			return registerResult{}, he
		}
		// ut-docs#5145: the cloud holds a key for this device and wants it
		// proven. Sign the challenge it handed out (only that) and try once
		// more; a second key_required is final.
		challenge, ok := challengeOf(he.Body)
		if !ok {
			return registerResult{}, fmt.Errorf("%w: %w", ErrUpdateNeeded, he)
		}
		if akObj == nil {
			return registerResult{}, &keyRefusedError{cause: he} // no key to prove with
		}
		sig, serr := approvalkey.Shared().SignReregister(deviceID, challenge)
		if serr != nil {
			return registerResult{}, &keyRefusedError{cause: he}
		}
		proofObj := map[string]any{"kid": akObj["kid"], "public_key": akObj["public_key"], "pop": akObj["pop"],
			"reregister": map[string]string{"challenge": challenge, "sig": sig}}
		resp2, err := send(proofObj)
		if err != nil {
			return registerResult{}, err
		}
		resp.Body.Close()
		resp = resp2
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			he2 := newRegisterHTTPError(resp.StatusCode, strings.TrimSpace(string(body)))
			if resp.StatusCode == http.StatusConflict && he2.Code == ReregisterChallengeRequiredCode {
				return registerResult{}, &keyRefusedError{cause: he2}
			}
			return registerResult{}, he2
		}
	}
	var envelope struct {
		Data struct {
			StoreID    string `json:"store_id"`
			MerchantID string `json:"merchant_id"`
			Token      string `json:"token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return registerResult{}, fmt.Errorf("decode register response: %w", err)
	}
	d := envelope.Data
	if d.StoreID == "" || d.Token == "" {
		return registerResult{}, fmt.Errorf("register response missing store_id or token")
	}
	if d.MerchantID == "" {
		d.MerchantID = d.StoreID
	}
	// Fable review M1 (ut-docs#5145): a Reconnect is "same shop or nothing".
	// A cloud that ignored expect_store_id (older build, failed device lookup)
	// may answer with a different store; never adopt it.
	if expectStoreID != "" && d.StoreID != expectStoreID {
		return registerResult{}, ErrReconnectOtherShop
	}

	return registerResult{storeID: d.StoreID, merchantID: d.MerchantID, token: d.Token, termsSent: termsSent}, nil
}

// adoptRegistered is the local half of register: it persists and adopts the
// identity a 2xx register answered with, for deviceID, which the caller has
// already made the till's own.
func adoptRegistered(ctx context.Context, kv Settings, m config.MarketplaceConfig, deviceID string, res registerResult) {
	log := logging.L()
	if res.termsSent != "" {
		// The cloud now has the acceptance (ut-docs#4792): no resend needed.
		if err := markTermsSent(ctx, kv, res.termsSent); err != nil {
			log.Warnf("enrolment: persist terms sent marker: %v", err)
		}
	}
	for key, value := range map[string]string{
		keyStoreID:          res.storeID,
		keyMerchantID:       res.merchantID,
		keyToken:            res.token,
		keyEnrolledAt:       time.Now().UTC().Format(time.RFC3339),
		keyDeviceRegistered: deviceID, // /stores/register recorded this till as device #1
	} {
		if err := kv.Set(ctx, key, value); err != nil {
			log.Warnf("enrolment: persist %s: %v", key, err)
		}
	}
	// ADR-0200: remember whether this identity came from the automatic
	// (anonymous) register; an operator-initiated one clears the mark.
	setAutoRegistered(ctx, kv, isAnonymousRegister(ctx))
	mu.Lock()
	cur.StoreID = res.storeID
	cur.MerchantID = res.merchantID
	cur.Token = res.token
	displayStoreID = res.storeID
	mu.Unlock()
	log.Infof("enrolment: till registered with marketplace as %s (device %s)", res.storeID, deviceID)
	// ut-docs#5127: pin the approval key if the register body's copy was not
	// taken (an older cloud ignores it). Background, never blocks.
	kickApprovalKeyReport(context.WithoutCancel(ctx), m, nil)
}

// ClaimInfo is a freshly minted store claim code plus where to redeem it.
type ClaimInfo struct {
	Code      string `json:"code"`
	ExpiresAt string `json:"expires_at"`
	ClaimURL  string `json:"claim_url"`
}

// claimCodeCache remembers the last code minted for a store. Every mint
// REPLACES the code server-side, so a second button click would silently
// invalidate the code the operator is reading off the screen — re-showing
// the fresh one instead is what saves them. Duration-based on the till's own
// clock (not the server's expires_at) so marketplace clock skew can't extend
// it past the server-side 15-minute TTL.
var claimCodeCache struct {
	sync.Mutex
	storeID string
	info    ClaimInfo
	until   time.Time
}

// claimCodeReuseWindow is how long a fetched code is re-shown instead of
// re-minted: the server TTL minus a safety margin for typing time.
const claimCodeReuseWindow = 13 * time.Minute

// ClaimCode asks the marketplace for a short-lived claim code (ADR-0013
// layer 2): the operator shows it to the owner, who redeems it at the
// marketplace's /ui/claim after signing in with their Universal Till ID.
// Needs a registered store; the store token authenticates the call.
// Repeated calls within the reuse window return the SAME code.
func ClaimCode(ctx context.Context, cfg *config.Config) (ClaimInfo, error) {
	eff := Effective(cfg)
	m := eff.Marketplace
	storeID, token := currentStoreAuth(m)
	if m.EndpointURL == "" || storeID == "" || token == "" {
		return ClaimInfo{}, ErrTillNotRegistered
	}
	claimCodeCache.Lock()
	if claimCodeCache.storeID == storeID && time.Now().Before(claimCodeCache.until) {
		info := claimCodeCache.info
		claimCodeCache.Unlock()
		return info, nil
	}
	claimCodeCache.Unlock()
	payload, err := json.Marshal(map[string]string{"store_id": storeID})
	if err != nil {
		return ClaimInfo{}, err
	}
	url := strings.TrimRight(m.EndpointURL, "/") + "/v1/stores/claim-code"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return ClaimInfo{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return ClaimInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return ClaimInfo{}, newCloudHTTPError("claim-code", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var envelope struct {
		Data struct {
			Code      string `json:"code"`
			ExpiresAt string `json:"expires_at"`
			ClaimPath string `json:"claim_path"`
			// ClaimURL is optional (ut-docs#6786): an absolute link to the
			// claim page on my.; older clouds do not send it.
			ClaimURL string `json:"claim_url"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return ClaimInfo{}, fmt.Errorf("decode claim-code response: %w", err)
	}
	if envelope.Data.Code == "" {
		return ClaimInfo{}, fmt.Errorf("claim-code response missing code")
	}
	info := ClaimInfo{
		Code:      envelope.Data.Code,
		ExpiresAt: envelope.Data.ExpiresAt,
		ClaimURL:  chooseClaimURL(m.EndpointURL, envelope.Data.ClaimURL, envelope.Data.ClaimPath, envelope.Data.Code, storeID),
	}
	claimCodeCache.Lock()
	claimCodeCache.storeID = storeID
	claimCodeCache.info = info
	claimCodeCache.until = time.Now().Add(claimCodeReuseWindow)
	claimCodeCache.Unlock()
	return info, nil
}

// chooseClaimURL picks the link shown (and put in the QR) for a claim code
// (ut-docs#6786). The cloud's claim_url is used only when it is a plain claim
// link: https (http only when the endpoint itself is http: dev/on-prem), a
// host, no userinfo, no fragment, a path ending /claim, no query key but
// one "store" equal to this till's store id, and it does not contain the
// code (compared case-insensitively, raw and decoded). The host is deliberately not
// pinned: my. is a different host from the API, and on-prem differs again.
// Anything else falls back to WebBase(endpoint)+claimPath, the pre-6786
// behaviour. Neither the code nor a rejected URL is ever logged.
func chooseClaimURL(endpointURL, claimURL, claimPath, code, storeID string) string {
	fallback := WebBase(endpointURL) + claimPath
	if claimURL == "" {
		return fallback
	}
	u, err := url.Parse(claimURL)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawFragment != "" ||
		u.Opaque != "" || !strings.HasSuffix(u.Path, "/claim") {
		return fallback
	}
	switch u.Scheme {
	case "https":
	case "http":
		if ep, err := url.Parse(endpointURL); err != nil || ep.Scheme != "http" {
			return fallback
		}
	default:
		return fallback
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return fallback
	}
	for k, v := range q {
		if k != "store" || len(v) != 1 || v[0] != storeID {
			return fallback
		}
	}
	if code != "" {
		c := strings.ToUpper(code)
		decoded := u.Path + "?" + strings.Join(q["store"], "")
		if strings.Contains(strings.ToUpper(claimURL), c) || strings.Contains(strings.ToUpper(decoded), c) {
			return fallback
		}
	}
	return claimURL
}

// Device is one till registered under this store (the fleet).
type Device struct {
	DeviceID string `json:"device_id"`
	// TillID is the till's own id on its shop network (the local tills.id),
	// as the till reported it to the account. The device id is the till's
	// marketplace identity and never equals it; the page joins the two lists
	// on TillID. Empty when the till never reported one (ut-docs#7057).
	TillID    string `json:"till_id,omitempty"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	FirstSeen string `json:"first_seen"`
	LastSeen  string `json:"last_seen"`
	// Role is the till's role as the account records it ("main",
	// "additional" or "satellite"). Optional: older clouds do not send it,
	// and then no role mismatch is ever raised (ut-docs#7057).
	Role string `json:"role,omitempty"`
}

// Fleet fetches every till device registered under this till's store from the
// marketplace (one store, many devices). Needs a registered store; the shared
// store token authenticates it. Network call — callers should treat failure as
// "fleet unavailable", never block the kiosk on it.
func Fleet(ctx context.Context, cfg *config.Config) ([]Device, error) {
	eff := Effective(cfg)
	m := eff.Marketplace
	if !CredentialsComplete(m) {
		return nil, fmt.Errorf("till is not registered")
	}
	endpoint := strings.TrimRight(m.EndpointURL, "/") + "/v1/stores/devices?store_id=" + url.QueryEscape(m.StoreID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+m.MerchantToken)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fleet returned %d", resp.StatusCode)
	}
	var envelope struct {
		Data struct {
			Devices []Device `json:"devices"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return nil, fmt.Errorf("decode fleet: %w", err)
	}
	return envelope.Data.Devices, nil
}

// currentStoreAuth returns the live store id + token the device-registration
// call should use (the store identity register() may have just persisted wins
// over the startup copy).
func currentStoreAuth(m config.MarketplaceConfig) (string, string) {
	mu.RLock()
	defer mu.RUnlock()
	storeID := m.StoreID
	if (cur.StoreID != "" || identityReplaced) && !storeIDExplicit {
		storeID = cur.StoreID
	}
	return storeID, liveToken(m.MerchantToken)
}

// devicePlatform is this till's platform as its cloud heartbeat reports it
// (cloudsync), sent on both register calls so the cloud's re-pair retire
// guard can tell two machines with one name apart at registration
// (ut-docs#4027).
func devicePlatform() string { return runtime.GOOS + "/" + runtime.GOARCH }

// registerDevice adds this till as a device under its (already-registered)
// store — the second, third, … till of a shop that shares one store identity
// and its entitlements (marketplace: /v1/stores/devices/register). The shared
// store token authenticates it. Best-effort, retried by the background loop.
func registerDevice(ctx context.Context, m config.MarketplaceConfig, deviceName string, kv Settings) error {
	mu.RLock()
	deviceID := cur.DeviceID
	mu.RUnlock()
	tillID, _ := discovery.ReportedTillID(ctx, kv) // best-effort: "" on error
	// ADR-0238 d4 (legal #7716 H1): no till name before checkin-notice-v3 on
	// this register either; registerDeviceID then sends its "Till" fallback.
	if !NoticeShown(ctx, kv) {
		deviceName = ""
	}
	// A till registering its own device never gets a redeem code (the cloud
	// only mints one for another device with no credential yet).
	if _, err := registerDeviceID(ctx, m, deviceID, deviceName, buildinfo.Version, tillID, devicePlatform(), ""); err != nil {
		return err
	}
	if err := kv.Set(ctx, keyDeviceRegistered, deviceID); err != nil {
		logging.L().Warnf("enrolment: persist device_registered: %v", err)
	}
	kickApprovalKeyReport(context.WithoutCancel(ctx), m, nil) // ut-docs#5127
	return nil
}

// registerDeviceID is the /v1/stores/devices/register call for any device id
// — this till's own (registerDevice) or a replica's the main till vouches for
// (VouchForReplica). tillID is the till's stable id, sent when known as the
// machine key the cloud uses to merge or retire a physical till's older
// device rows (ut-docs#2730, #2752): for this till's own device, the
// discovery.ReportedTillID resolution (sync.till_id, else the kept cloud id,
// else its LAN id — ut-docs#3307); for a vouched replica, its sync.till_id.
// platform is the device's GOOS/GOARCH, sent when known (ut-docs#4027): this
// till's own for its own device, "" for a replica (the main till doesn't
// know it, and its own would be wrong for the replica's row).
//
// It returns the answer's optional data.redeem_code verbatim (ADR-0116 D3):
// the one-time code the cloud mints when a device credential vouches for
// another device that has no credential yet. An empty or undecodable body
// means no code. The caller validates it; it is never logged here.
func registerDeviceID(ctx context.Context, m config.MarketplaceConfig, deviceID, deviceName, version, tillID, platform, role string) (string, error) {
	return registerDeviceIDOpts(ctx, m, deviceID, deviceName, version, tillID, platform, role, false)
}

// registerDeviceIDOpts is registerDeviceID; recover adds "recover": true so the
// cloud mints a recover code for an existing device (ut-docs#7460). Without it
// the request body is unchanged.
func registerDeviceIDOpts(ctx context.Context, m config.MarketplaceConfig, deviceID, deviceName, version, tillID, platform, role string, recover bool) (string, error) {
	storeID, token := m.StoreID, m.MerchantToken
	if storeID == "" || token == "" {
		return "", fmt.Errorf("no store identity yet")
	}
	if deviceName == "" {
		deviceName = "Till"
	}
	body := map[string]any{
		"store_id": storeID, "device_id": deviceID, "device_name": deviceName, "version": version,
	}
	if recover {
		body["recover"] = true
	}
	if tillID = strings.TrimSpace(tillID); tillID != "" {
		body["till_id"] = tillID
	}
	if platform != "" {
		body["platform"] = platform
	}
	if role != "" {
		body["role"] = role // a vouched replica's true role (ADR-0198 Amendment 2026-11-23)
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	url := strings.TrimRight(m.EndpointURL, "/") + "/v1/stores/devices/register"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", newCloudHTTPError("device register", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	logging.L().Infof("enrolment: till registered as device %s under store %s", deviceID, storeID)
	var answer struct {
		Data struct {
			RedeemCode string `json:"redeem_code"`
		} `json:"data"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if json.Unmarshal(raw, &answer) != nil {
		return "", nil // an empty or non-JSON body: registered, no code
	}
	return answer.Data.RedeemCode, nil
}

// fetchSigningKey retrieves the marketplace's Ed25519 release-signing public
// key so a fresh till can verify plugin bundles without manual configuration.
// The endpoint lives on the marketplace UI server, a sibling of the /api base
// (same derivation the entitlements fetch uses).
func fetchSigningKey(ctx context.Context, endpointURL string, kv Settings) error {
	base := strings.TrimSuffix(strings.TrimRight(endpointURL, "/"), "/api")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/ui/api/signing-key", nil)
	if err != nil {
		return err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("signing-key returned %d", resp.StatusCode)
	}
	var envelope struct {
		Data struct {
			Algorithm    string `json:"algorithm"`
			PublicKeyHex string `json:"public_key_hex"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return fmt.Errorf("decode signing-key response: %w", err)
	}
	if envelope.Data.Algorithm != "ed25519" {
		return fmt.Errorf("unsupported signing algorithm %q", envelope.Data.Algorithm)
	}
	raw, err := hex.DecodeString(envelope.Data.PublicKeyHex)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return fmt.Errorf("signing-key response is not a valid ed25519 public key")
	}

	if err := kv.Set(ctx, keyPublicKey, envelope.Data.PublicKeyHex); err != nil {
		logging.L().Warnf("enrolment: persist public_key: %v", err)
	}
	mu.Lock()
	cur.PublicKey = envelope.Data.PublicKeyHex
	mu.Unlock()
	logging.L().Infof("enrolment: marketplace signing key pinned (%s…)", envelope.Data.PublicKeyHex[:12])
	return nil
}

// ClaimEmail asks the cloud to email the owner a one-time link that claims
// this till's shop for the account behind that address (onboarding item 5/12,
// owner 2026-12-07; ADR-0253). The till never sees a code or a link: the cloud
// mails them. Success is 202 {} (always, for a well-formed request). Errors:
// 400 invalid_email, 401, 409 already_claimed, 429 rate_limited (+Retry-After),
// 503 mail unavailable; an older cloud answers 404. Each is a *RegisterHTTPError.
func ClaimEmail(ctx context.Context, cfg *config.Config, email, locale string) error {
	eff := Effective(cfg)
	m := eff.Marketplace
	storeID, token := currentStoreAuth(m)
	if m.EndpointURL == "" || storeID == "" || token == "" {
		return ErrTillNotRegistered
	}
	payload, err := json.Marshal(map[string]string{"store_id": storeID, "email": email, "locale": locale})
	if err != nil {
		return err
	}
	url := strings.TrimRight(m.EndpointURL, "/") + "/v1/stores/claim-email"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		he := newCloudHTTPError("claim-email", resp.StatusCode, strings.TrimSpace(string(body)))
		he.RetryAfter = strings.TrimSpace(resp.Header.Get("Retry-After"))
		return he
	}
	return nil
}
