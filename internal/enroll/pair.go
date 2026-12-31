package enroll

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/approvalkey"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/shoptype"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

// Pairing a till with a shop (ADR-0116 D5/D6, ut-docs#3523).
//
// The owner's my. "Pair a till" / "Pair again" mints a short, single-use pairing
// code bound to the store. On the till, Settings → Till registration → "Pair with a
// shop" (Pair) posts the code to POST /v1/stores/pair — unauthenticated, the
// code is the only credential — directly to the cloud over TLS. When the cloud
// advertises it and the till has a usable approval key, the till first asks to
// keep its device id (ADR-0222 §9, ut-docs#7098: the same device is one
// register for life); a cloud that cannot vouch for it, and a till with no
// key, pair as a new device with a fresh id and the same code. The cloud answers with
// store_id, merchant_id and this device's own credential. Only then does the
// till clear exactly its own cloud identity — the credential and device keys
// of db.TillCloudIdentityPrefixes (its own wipe list below; the unpaid check-in
// markers stay, and Pair's own check-in re-records them), plus store_id /
// merchant_id on a main or standalone till; never the pinned signing key
// (ADR-0006) or the store-level preferences — and adopt the answer through the
// same path as a D4 rotation (adoptOwnCredential). A refused, failed or
// mismatched pairing changes nothing (ADR-0222 §9 supersedes ADR-0116 D5's
// reset-first order). A replica, whose store identity comes from its main
// till's admin bundle, refuses an answer for any other store. Neither the
// code, its hash, the proof nor the token is logged, in any branch below.

// ErrPairStoreMismatch: on a replica, the pairing code belongs to a store
// other than its main till's. Exported so the Settings handler can show
// its own message instead of the generic failure.
var ErrPairStoreMismatch = errors.New("the pairing code belongs to a different shop than this till's main till")

// ErrPairReplicaNoStore: a replica that has not synced its store from its
// main till yet cannot check the answer's store, so it does not pair (and
// does not burn the code). Exported like ErrPairStoreMismatch, so the
// Settings handler shows a translated message for it.
var ErrPairReplicaNoStore = errors.New("this till has not received its shop from its main till yet; sync with the main till before pairing")

// ErrPairIdentityPinned: UT_MARKETPLACE_* pins this till's cloud identity, so
// a paired one would only burn the single-use code (Effective keeps the
// pinned one). Exported so the setup wizard and Settings → Pair with a shop can show their own message.
var ErrPairIdentityPinned = errors.New("this till's cloud identity is set in the environment (UT_MARKETPLACE_*); remove it before pairing")

// errPairAnswerRejected: the cloud answered 200 but without a store, a
// merchant or a well-formed token.
var errPairAnswerRejected = errors.New("pair answer rejected")

// ProblemKeyPairFailed tags a failed pairing attempt in the problems ring;
// a successful pairing resolves it, so the shop's "Attention needed" does
// not keep an earlier attempt's refusal (ut-docs#5098).
const ProblemKeyPairFailed = "enrol.pair_failed"

// Pair pairs this till with the shop the owner's pairing code belongs to
// and returns the resulting status. Synchronous and bounded by ctx; the
// till keeps selling offline whatever the outcome.
func Pair(ctx context.Context, cfg *config.Config, kv Settings, code string) (Status, error) {
	return pair(ctx, cfg, kv, code, "")
}

// PairRejoin is Pair after the operator confirmed an owner rejoin code
// (ADR-0248, ut-docs#7913): rejoinDeviceID is the device id the cloud's
// RejoinConfirmError named. This till then takes that identity over (same
// device id, the cloud's name) and gives its own up. Nothing is written
// before the cloud's 200; a replica, or a till with no approval key, refuses
// before the code is sent.
func PairRejoin(ctx context.Context, cfg *config.Config, kv Settings, code, rejoinDeviceID string) (Status, error) {
	rejoinDeviceID = strings.TrimSpace(rejoinDeviceID)
	if rejoinDeviceID == "" || len(rejoinDeviceID) > maxReplaceDeviceID {
		return CurrentStatus(), errors.New("pair: no rejoin target to confirm")
	}
	return pair(ctx, cfg, kv, code, rejoinDeviceID)
}

func pair(ctx context.Context, cfg *config.Config, kv Settings, code, rejoinID string) (Status, error) {
	code = strings.TrimSpace(code)
	in, err := pairInputRefusal(ctx, cfg, kv, code)
	if err != nil {
		return CurrentStatus(), err
	}
	m, replica := in.m, in.replica
	if rejoinID != "" && replica {
		// A satellite or additional till taking a main identity is slice 2.
		return CurrentStatus(), ErrRejoinReplica
	}
	// Serialized with registration (RegisterNow and the background loop),
	// so nothing registers the old device id mid-pair.
	if !acquireAttempt(ctx) {
		// acquireAttempt only fails via ctx.Done, so ctx.Err() is non-nil.
		return CurrentStatus(), fmt.Errorf("%w: %w", ErrAttemptBusy, ctx.Err())
	}
	defer releaseAttempt()

	log := logging.L()
	own := pairOwnStore(ctx, kv, m, in)
	if replica && own == "" {
		// No answer could match a store this replica does not know yet, so
		// refuse before clearing anything or burning the single-use code.
		log.Warnf("enrolment: this replica has not received its store from its main till yet; not pairing (ADR-0116 D5)")
		return CurrentStatus(), ErrPairReplicaNoStore
	}

	// 0. A till that belongs to a shop moves into the code's shop, keeping
	// its device id and its history, when the cloud offers it (ut-docs#5127
	// UT-1b). A refusal leaves it exactly as it was; only a cloud without
	// moves, a code for its own shop, or an old shop that no longer vouches
	// for a till with no history falls through to the ordinary pairing.
	if !replica && rejoinID == "" {
		if outcome, err := pairMove(ctx, cfg, kv, code); outcome == moveDone {
			return CurrentStatus(), err
		}
	}

	// 1. Same device first (ADR-0222 §9): with a usable approval key and a
	// cloud that advertises it, ask to keep the current device id. Nothing is
	// written until a 200.
	name := DeviceName(ctx, kv)
	curID := currentDeviceID(ctx, kv)
	var a pairAnswer
	id := ""
	if rejoinID != "" {
		// ADR-0248: an owner-confirmed takeover. One request under a fresh id
		// (the proof of the old id travels as release_old), never the
		// same-device attempt above.
		newID := "till-" + uuid.NewString()
		a, err = postPairOpts(ctx, m.EndpointURL, code, newID, name, buildinfo.Version,
			pairOpts{releaseOld: rejoinProof(curID, code), rejoinDeviceID: rejoinID, bearer: m.MerchantToken})
		if err != nil {
			if !errors.Is(err, ErrRejoinNoKey) {
				log.WarnProblemf(ProblemKeyPairFailed, "enrolment: rejoining as the shop's till failed: %v (ADR-0248)", err)
			}
			return CurrentStatus(), err
		}
		id = newID
	} else if rj := rejoinProof(curID, code); rj != nil && rejoinCapable(ctx, m.EndpointURL) {
		a, err = postPairOpts(ctx, m.EndpointURL, code, curID, name, buildinfo.Version, pairOpts{rejoin: rj})
		switch {
		case err == nil:
			id = curID
		case rejoinFallsBack(err):
			// The code is unspent: pair as a new device (B6: a removed,
			// replaced or moved till is never lifted).
			log.Infof("enrolment: the shop cannot take this till back as device %s; pairing it as a new device (ADR-0222 §9)", curID)
		default:
			log.WarnProblemf(ProblemKeyPairFailed, "enrolment: pairing this till with a shop failed: %v (ADR-0222 §9)", err)
			return CurrentStatus(), err
		}
	}
	// 2. A new device: a fresh device id and the same code.
	if id == "" {
		newID := "till-" + uuid.NewString()
		// ADR-0234 section 6 (ut-docs#7369): this till leaves the device id it
		// held, so it proves that id and the cloud releases its main role,
		// row and credential in the shop it comes from (nothing in the code's
		// own shop). Nil without a usable approval key; an older cloud
		// ignores the block.
		a, err = postPairOpts(ctx, m.EndpointURL, code, newID, name, buildinfo.Version, pairOpts{releaseOld: rejoinProof(curID, code)})
		if err != nil {
			log.WarnProblemf(ProblemKeyPairFailed, "enrolment: pairing this till with a shop failed: %v (ADR-0222 §9)", err)
			return CurrentStatus(), err
		}
		id = newID
	}
	// ADR-0222 §5: never adopt an answer naming another device. A cloud that
	// names none (older) is accepted.
	if !answerDeviceOK(a, id, rejoinID) {
		err := fmt.Errorf("%w: answered for another device", errPairAnswerRejected)
		log.WarnProblemf(ProblemKeyPairFailed, "enrolment: pairing this till with a shop failed: %v (ADR-0222 §5)", err)
		return CurrentStatus(), err
	}
	if rejoinID != "" {
		id = a.rejoined.DeviceID // the adopted identity (ADR-0248)
	}
	storeID, merchantID, token := a.storeID, a.merchantID, a.token
	if replica && storeID != own {
		log.Warnf("enrolment: the pairing code belongs to store %q, but this replica's main till is in store %q; not adopting it (ADR-0116 D5)", storeID, own)
		return CurrentStatus(), ErrPairStoreMismatch
	}
	// 3. Only now clear the old identity and adopt the answer.
	oldStore := resetIdentityForPair(ctx, kv, replica, id)
	adoptPaired(ctx, kv, replica, id, storeID, merchantID, token)
	if a.rejoined != nil && rejoinID != "" {
		adoptRejoinedName(ctx, kv, a.rejoined)
	}
	storeLeft(ctx, kv, oldStore, storeID)
	logging.ResolveProblems(ProblemKeyPairFailed)
	log.Infof("enrolment: this till is now paired with store %s as device %s (ADR-0222 §9)", storeID, id)
	kickApprovalKeyReport(context.WithoutCancel(ctx), m, nil) // ut-docs#5127
	return CurrentStatus(), nil
}

// IsReplicaTill reports whether this till is a satellite or additional till
// of a main till (it holds a primary URL); such a till cannot rejoin as a
// main till (ErrRejoinReplica).
func IsReplicaTill(ctx context.Context, kv Settings) bool { return isReplica(ctx, kv) }

// pairInput is what the refusal checks learned, reused by Pair.
type pairInput struct {
	m             config.MarketplaceConfig
	replica       bool
	inUse         string
	explicitStore bool
}

// pairInputRefusal is Pair's first group of refusals: the ones decided
// without taking the registration slot and without touching the identity.
// code must already be trimmed.
func pairInputRefusal(ctx context.Context, cfg *config.Config, kv Settings, code string) (pairInput, error) {
	var in pairInput
	if code == "" || len(code) > maxRedeemCode {
		return in, fmt.Errorf("enter the pairing code from the shop's cloud account")
	}
	in.m = Effective(cfg).Marketplace
	if strings.TrimSpace(in.m.EndpointURL) == "" {
		return in, ErrNotConfigured
	}
	in.replica = isReplica(ctx, kv)
	mu.RLock()
	// UT_MARKETPLACE_STORE_ID pins the store on a main or standalone till:
	// Effective keeps the pinned store over the paired one, so adopting the
	// paired token would split the identity. On a replica the pinned store
	// is instead the store the answer must match (as in redeem), which keeps
	// the identity whole, so it is not a refusal there.
	pinned := tokenExplicit || explicitConfigured || deviceIDExplicit || (storeIDExplicit && !in.replica)
	in.inUse = cur.StoreID
	in.explicitStore = storeIDExplicit
	mu.RUnlock()
	if pinned {
		// The environment's identity would win over the paired one
		// (Effective), so pairing would only burn the single-use code.
		return in, ErrPairIdentityPinned
	}
	return in, nil
}

// pairOwnStore is the store this till actually belongs to, read before any
// write. On a replica it is kept current by the admin sync from its main
// till and is never cleared here.
func pairOwnStore(ctx context.Context, kv Settings, m config.MarketplaceConfig, in pairInput) string {
	own, _, _ := kv.Get(ctx, keyStoreID)
	own = strings.TrimSpace(own)
	if in.explicitStore {
		own = strings.TrimSpace(m.StoreID)
	}
	if own == "" {
		own = strings.TrimSpace(in.inUse)
	}
	return own
}

// PairPrecheck reports the refusals Pair makes before it touches the
// till's identity, without touching it (ut-docs#3557: Settings answers them
// before asking the operator to confirm replacing a working connection, so
// nobody confirms something that would be refused). Pair re-checks under
// its own lock; the error values are Pair's.
func PairPrecheck(ctx context.Context, cfg *config.Config, kv Settings, code string) error {
	in, err := pairInputRefusal(ctx, cfg, kv, strings.TrimSpace(code))
	if err != nil {
		return err
	}
	if in.replica && pairOwnStore(ctx, kv, in.m, in) == "" {
		return ErrPairReplicaNoStore
	}
	return nil
}

// OnStoreLeft, when set, runs once a main till has been paired with a
// DIFFERENT shop than it belonged to, with the shop it left. It never runs
// before the new pairing is committed, and never for a re-pair to the same
// shop (ut-docs#5066, H2). The off-site backup package sets it to delete the
// left shop's key file.
var OnStoreLeft func(oldStoreID string)

// storeLeft runs after a pairing committed newStore: it drops the terms
// notice record of another shop, and runs OnStoreLeft when the till really
// changed shop (oldStore known and different).
func storeLeft(ctx context.Context, kv Settings, oldStore, newStore string) {
	oldStore, newStore = strings.TrimSpace(oldStore), strings.TrimSpace(newStore)
	// ADR-0289: what this till showed for the old shop is no showing for the
	// new one.
	termsnotice.LeaveShop(func(key string) string {
		v, _, _ := kv.Get(ctx, key)
		return v
	}, func(key, value string) {
		if err := kv.Set(ctx, key, value); err != nil {
			// Not lost: the value names its shop and is not used for another.
			logging.L().Warnf("enrolment: clear the old shop's %s: %v", key, err)
		}
	}, oldStore, newStore)
	// The acceptance was the old shop's too: the new shop is asked itself.
	if oldStore != "" && oldStore != newStore {
		if err := ClearTermsAcceptance(ctx, kv); err != nil {
			logging.L().Warnf("enrolment: clear the old shop's terms acceptance: %v", err)
		}
	}
	if OnStoreLeft != nil && oldStore != "" && oldStore != newStore {
		OnStoreLeft(oldStore)
	}
}

// resetIdentityForPair clears exactly this till's cloud identity (ADR-0116
// D5) and gives it the device id newID: a fresh one, or the till's own when
// the cloud took it back (ADR-0222 §9). Callers run it only after the cloud
// answered 200, so a refused or failed pairing never leaves a half-old
// identity (ADR-0222 §9 first bullet). Caller holds the attempt slot.
func resetIdentityForPair(ctx context.Context, kv Settings, replica bool, newID string) (oldStore string) {
	log := logging.L()
	wipe := []string{keyToken, keyEnrolledAt, keyPairedAt, keyDeviceRegistered, keyDeviceTillID, keyRegisterRearms, keyInUseElsewhere}
	if !replica {
		wipe = append(wipe, keyStoreID, keyMerchantID)
		// The caller reports the left shop (storeLeft) only once the new
		// pairing succeeded.
		oldStore, _, _ = kv.Get(ctx, keyStoreID)
		oldStore = strings.TrimSpace(oldStore)
	}
	for _, key := range wipe {
		if err := kv.Set(ctx, key, ""); err != nil {
			log.Warnf("enrolment: pair: clear %s: %v", key, err)
		}
	}
	// A new identity is not the replaced one (ut-docs#5058).
	clearReplaced(ctx, kv)
	clearHeal(ctx, kv)
	// And a pairing ends a restored-install reset (ut-docs#5157).
	if err := kv.Set(ctx, keyRestoredAt, ""); err != nil {
		log.Warnf("enrolment: pair: clear %s: %v", keyRestoredAt, err)
	}
	// The device id: fresh, or the same one after a rejoin.
	if err := kv.Set(ctx, keyDeviceID, newID); err != nil {
		log.Warnf("enrolment: pair: persist device_id: %v", err)
	}
	if replica {
		// Marks the new id as minted for this till, so the next boot's
		// copied-identity repair (repairCopiedIdentity) keeps it.
		if tid, _, _ := kv.Get(ctx, keySyncTillID); strings.TrimSpace(tid) != "" {
			if err := kv.Set(ctx, keyDeviceTillID, strings.TrimSpace(tid)); err != nil {
				log.Warnf("enrolment: pair: persist %s: %v", keyDeviceTillID, err)
			}
		}
	}
	mu.Lock()
	cur.DeviceID = newID
	cur.Token = ""
	vouchedDevice = ""
	identityReplaced = true
	if !replica {
		cur.StoreID = ""
		cur.MerchantID = ""
		displayStoreID = ""
	}
	mu.Unlock()
	unsavedToken.Store(false)
	return oldStore
}

// adoptPaired adopts and persists the credential a pairing answered with,
// the same way for Settings pairing and the wizard's final post.
func adoptPaired(ctx context.Context, kv Settings, replica bool, newID, storeID, merchantID, token string) {
	log := logging.L()
	setAutoRegistered(ctx, kv, false) // ADR-0200: the operator paired this till
	adoptOwnCredential(ctx, kv, token, storeID)
	persist := [][2]string{
		{keyEnrolledAt, time.Now().UTC().Format(time.RFC3339)},
		{keyPairedAt, time.Now().UTC().Format(time.RFC3339)}, // ut-docs#4836
		{keyDeviceRegistered, newID},                         // /pair recorded this device under the store
	}
	if !replica {
		persist = append(persist, [2]string{keyStoreID, storeID}, [2]string{keyMerchantID, merchantID})
	}
	for _, kvp := range persist {
		if err := kv.Set(ctx, kvp[0], kvp[1]); err != nil {
			log.Warnf("enrolment: pair: persist %s: %v", kvp[0], err)
		}
	}
	if !replica {
		mu.Lock()
		cur.StoreID = storeID
		cur.MerchantID = merchantID
		displayStoreID = storeID
		mu.Unlock()
	}
}

// pairAnswer is a successful /pair answer: the credential plus, from a
// cloud that knows ADR-0166, the store profile block (nil otherwise).
type pairAnswer struct {
	storeID, merchantID, token string
	deviceID                   string // data.device_id, "" from a cloud that names none
	store                      *PairProfile
	replaced                   *ReplacedTill // a confirmed replace's old till (ut-docs#5058)
	rejoined                   *RejoinedTill // a confirmed takeover's identity (ADR-0248)
}

// PairProfile is the cloud's data.store block (ADR-0166 §3). Empty strings
// and a nil CurrencyDecimals mean "the cloud has none": the wizard then
// asks locally.
type PairProfile struct {
	Name             string `json:"name"`
	Country          string `json:"country"`
	Currency         string `json:"currency"`
	CurrencyDecimals *int   `json:"currency_decimals"`
	CatalogMaster    string `json:"catalog_master"`
	// ShopType is the ADR-0026 type chosen on my. (ADR-0171 §3): one of
	// shoptype.List, else "" (old cloud, unknown or mistyped value).
	// Validated on parse by UnmarshalJSON, never taken raw.
	ShopType string `json:"-"`
	// HadMainTill is the cloud's had_main_till (ADR-0166 amendment
	// 2026-11-04, ut-docs#5332): the shop had a main till before this
	// pairing. Only a JSON true counts; absent (older cloud) or a non-bool
	// is false. Set by UnmarshalJSON, never taken raw.
	HadMainTill bool `json:"-"`
	// ReceiptPrefix is the cloud-issued receipt prefix of a replacement main
	// till (ut-docs#6663, ADR-0166 amendment 2026-11-18): 1 to 3 letters and
	// "-", e.g. "A-". "" when the cloud sent none (older cloud) or anything
	// that is not exactly such a prefix; the till then falls back to the
	// locally derived M<8hex>-. Set by UnmarshalJSON, never taken raw.
	ReceiptPrefix string `json:"-"`
}

// UnmarshalJSON reads the store block and keeps shop_type only when it is a
// string naming a known ADR-0026 shop type; anything else is "" (ADR-0171 §4).
func (p *PairProfile) UnmarshalJSON(b []byte) error {
	type plain PairProfile
	aux := struct {
		*plain
		ShopType      json.RawMessage `json:"shop_type"`
		HadMainTill   json.RawMessage `json:"had_main_till"`
		ReceiptPrefix json.RawMessage `json:"receipt_prefix"`
	}{plain: (*plain)(p)}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	p.ShopType = ""
	var st string
	if json.Unmarshal(aux.ShopType, &st) == nil && shoptype.IsKnown(st) {
		p.ShopType = st
	}
	var h bool
	p.HadMainTill = json.Unmarshal(aux.HadMainTill, &h) == nil && h
	p.ReceiptPrefix = ""
	var rp string
	if json.Unmarshal(aux.ReceiptPrefix, &rp) == nil && data.IsCloudSeriesPrefix(rp) {
		p.ReceiptPrefix = rp
	}
	return nil
}

// StoreHasTillError: a first_till pairing for a shop that already has a
// till that has talked to the cloud (409 store_has_till). The code stays
// usable. Name and LastUsedAt (RFC 3339) describe that till.
type StoreHasTillError struct {
	Name       string
	LastUsedAt string
}

func (e *StoreHasTillError) Error() string { return "pair: the shop already has a till" }

// ut-docs#5058 (ADR-0166 §3 amendment 2026-10-26): a replace code, minted by
// the owner's "Replace this till" on my., is bound to the shop's dead main
// till. The wire names mirror ut-cloud's internal/paircontract.
const (
	replaceDeviceIDField       = "replace_device_id"
	replaceConfirmRequiredCode = "replace_confirm_required"
	mainTillOnlineCode         = "main_till_online"
	// maxReplaceDeviceID is the cloud's limit on replace_device_id.
	maxReplaceDeviceID = 200
)

// ReplaceConfirmError: a first_till pairing with a replace code that the
// till has not confirmed yet (409 replace_confirm_required). The code stays
// usable. DeviceID is the till the code replaces (send it back to confirm),
// Name its fleet-row name ("" when unnamed), LastUsedAt its credential's
// last use (RFC 3339, "" when never used), Store the shop block a 200 sends.
type ReplaceConfirmError struct {
	DeviceID, Name, LastUsedAt string
	Store                      *PairProfile
}

func (e *ReplaceConfirmError) Error() string {
	return "pair: confirm replacing the shop's main till"
}

// MainTillOnlineError: the till a replace code replaces was seen within the
// cloud's offline threshold (409 main_till_online). LastSeen is RFC 3339.
type MainTillOnlineError struct{ LastSeen string }

func (e *MainTillOnlineError) Error() string { return "pair: the main till is still online" }

// ADR-0248 (ut-docs#7913): an owner rejoin code, minted on my. from a dead
// till's row, makes the installing device that same till again. The wire names
// mirror ut-cloud's internal/paircontract.
const (
	rejoinDeviceIDField       = "rejoin_device_id"
	rejoinConfirmRequiredCode = "rejoin_confirm_required"
)

// ErrRejoinNoKey: a takeover needs this install's own approval key (the cloud
// pins it as the till's new key); without one nothing is sent.
var ErrRejoinNoKey = errors.New("this install has no approval key yet; restart and try again")

// ErrRejoinReplica: a replica (additional or satellite till) cannot take a
// main till's identity (ADR-0248 slice 1).
var ErrRejoinReplica = errors.New("a satellite or additional till cannot take over a main till's identity")

// RejoinedTill is the identity a takeover gives this install: the cloud's
// row, whose name and role win over anything typed here.
type RejoinedTill struct {
	DeviceID string `json:"device_id"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	MainTill bool   `json:"main_till"`
	LastSeen string `json:"last_seen,omitempty"`
}

// RejoinConfirmError: the code is an owner rejoin code that the till has not
// confirmed yet (409 rejoin_confirm_required). The code stays usable. Till is
// the identity it would take (send Till.DeviceID back as rejoin_device_id),
// Store the shop block a 200 sends.
type RejoinConfirmError struct {
	Till  RejoinedTill
	Store *PairProfile
}

func (e *RejoinConfirmError) Error() string { return "pair: confirm rejoining as the shop's till" }

// answerDeviceOK is ADR-0222 §5 as relaxed by ADR-0248 §5: an answer naming
// another device than the one asked for is refused, except a confirmed
// takeover whose answer names, three times and identically, the device the
// operator confirmed (rejoin_device_id, data.device_id, data.rejoined). A
// confirmed request needs that answer; an unconfirmed one never gets it.
func answerDeviceOK(a pairAnswer, askedID, rejoinID string) bool {
	if rejoinID != "" {
		return a.rejoined != nil && a.deviceID != "" &&
			a.rejoined.DeviceID == a.deviceID && a.deviceID == rejoinID
	}
	return a.deviceID == "" || a.deviceID == askedID
}

// adoptRejoinedName gives the till the cloud's name for the identity (a
// main or standalone till's name is till.name; the caller never runs this
// for a replica).
func adoptRejoinedName(ctx context.Context, kv Settings, r *RejoinedTill) {
	if name := clampText(r.Name, 80); name != "" {
		if err := kv.Set(ctx, keyTillName, name); err != nil {
			logging.L().Warnf("enrolment: rejoin: persist the till name: %v", err)
		}
	}
}

// ReplacedTill is a confirmed replace's data.replaced: the till this one
// took over from.
type ReplacedTill struct {
	DeviceID string `json:"device_id"`
	Name     string `json:"name"`
}

// pairOpts are the optional parts of a /pair request.
type pairOpts struct {
	firstTill       bool
	replaceDeviceID string // only with firstTill
	rejoin          *rejoinBlock
	// releaseOld proves the device id this till held BEFORE this pairing
	// (ut-cloud paircontract.ReleaseOldField): the rejoin proof for that old
	// id. Sent only when the pairing itself uses another id.
	releaseOld *rejoinBlock
	// rejoinDeviceID confirms an owner rejoin code (ADR-0248); needs the key.
	rejoinDeviceID string
	// bearer is this install's current device token, the cloud's proof of the
	// old identity for a takeover's release_old (ut-cloud rejoin_code.go,
	// like a move's). Never logged.
	bearer string
}

// rejoinBlock is the request's "rejoin" object (ADR-0222 §9; ut-cloud
// paircontract.RejoinField): the same-device proof. The cloud checks
// public_key and sig; kid is informational.
type rejoinBlock struct {
	DeviceID    string `json:"device_id"`
	ApprovalKey struct {
		KID       string `json:"kid"`
		PublicKey string `json:"public_key"`
	} `json:"approval_key"`
	Sig string `json:"sig"`
}

// Wire names of the same-device pairing, mirroring ut-cloud's
// internal/paircontract (ut-docs#7098).
const (
	rejoinField       = "rejoin"         // paircontract.RejoinField
	releaseOldField   = "release_old"    // paircontract.ReleaseOldField (ADR-0234 section 6)
	rejoinRefusedCode = "rejoin_refused" // paircontract.RejoinRefusedCode
	deviceRevokedCode = "device_revoked" // 409, the code is unspent
	rejoinCapability  = "v1"             // GET /version "rejoin" (paircontract.RejoinCapabilityVersion)
	maxPairDeviceID   = 200              // the cloud's maxDeviceIDLen
)

// currentDeviceID is the device id this till holds now: the live identity,
// else the persisted one.
func currentDeviceID(ctx context.Context, kv Settings) string {
	mu.RLock()
	id := cur.DeviceID
	mu.RUnlock()
	if id = strings.TrimSpace(id); id != "" {
		return id
	}
	id, _, _ = kv.Get(ctx, keyDeviceID)
	return strings.TrimSpace(id)
}

// rejoinProof builds the §9 block for deviceID and code, or nil when the
// till cannot prove itself: no or unusable device id, a code the cloud
// cannot normalise, or no usable approval key (SignRejoin never creates
// one). It never logs the code, its hash or the signature.
func rejoinProof(deviceID, code string) *rejoinBlock {
	if deviceID == "" || len(deviceID) > maxPairDeviceID || strings.ContainsAny(deviceID, "\n\r") {
		return nil
	}
	hash, ok := approvalkey.RejoinCodeHash(code)
	if !ok {
		return nil
	}
	kid, pub, sig, err := approvalkey.Shared().SignRejoin(deviceID, hash)
	if err != nil {
		return nil
	}
	rj := &rejoinBlock{DeviceID: deviceID, Sig: sig}
	rj.ApprovalKey.KID, rj.ApprovalKey.PublicKey = kid, pub
	return rj
}

// rejoinFallsBack reports a refusal of the rejoin attempt that leaves the
// code unspent and means "pair as a new device": 409 rejoin_refused,
// device_exists or device_revoked. Anything else goes back to the operator.
func rejoinFallsBack(err error) bool {
	var he *RegisterHTTPError
	if !errors.As(err, &he) || he.Status != http.StatusConflict {
		return false
	}
	switch he.Code {
	case rejoinRefusedCode, deviceExistsCode, deviceRevokedCode:
		return true
	}
	return false
}

// postPairOpts is postPair with the optional first_till flag, the rejoin
// proof and the whole answer.
func postPairOpts(ctx context.Context, endpoint, code, deviceID, deviceName, version string, o pairOpts) (pairAnswer, error) {
	none := pairAnswer{}
	firstTill, replaceDeviceID := o.firstTill, o.replaceDeviceID
	if o.rejoin != nil && o.rejoin.DeviceID != deviceID {
		return none, errors.New("pair: the rejoin proof is for another device")
	}
	body := map[string]any{"code": code, "device_id": deviceID, "device_name": deviceName, "version": version}
	// ut-docs#5127: the cloud pins the till's approval key in the transaction
	// that mints the credential. No key (unusable file) never blocks pairing.
	if ak := approvalkey.Shared().Report(deviceID, ""); ak != nil {
		body["approval_key"] = ak
	}
	if o.rejoin != nil {
		body[rejoinField] = o.rejoin
	}
	if o.releaseOld != nil && o.releaseOld.DeviceID != deviceID {
		body[releaseOldField] = o.releaseOld
	}
	if o.rejoinDeviceID != "" {
		if _, ok := body["approval_key"]; !ok {
			return none, ErrRejoinNoKey
		}
		body[rejoinDeviceIDField] = o.rejoinDeviceID
	}
	if firstTill {
		body["first_till"] = true
		if replaceDeviceID != "" {
			body[replaceDeviceIDField] = replaceDeviceID
		}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return none, err
	}
	url := strings.TrimRight(endpoint, "/") + "/v1/stores/pair"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return none, err
	}
	req.Header.Set("Content-Type", "application/json")
	if o.bearer != "" && o.releaseOld != nil {
		req.Header.Set("Authorization", "Bearer "+o.bearer)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return none, fmt.Errorf("pair request: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode != http.StatusOK {
		var fail struct {
			Data struct {
				ExistingTill struct {
					DeviceID   string `json:"device_id"`
					Name       string `json:"name"`
					LastUsedAt string `json:"last_used_at"`
				} `json:"existing_till"`
				Store    *PairProfile `json:"store"`
				LastSeen string       `json:"last_seen"`
				Till     RejoinedTill `json:"till"`
			} `json:"data"`
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &fail)
		// Typed like an explicit operator registration / claim (ut-docs#4058) so the Settings
		// handler can branch on Status/Code. Only the sanitised code is
		// kept: the raw body (which could echo the pairing code or a
		// token) never enters the error.
		errCode := fail.Error.Code
		msg := errCode
		if !redeemErrCodeRe.MatchString(errCode) {
			errCode, msg = "", "(no error code)"
		}
		if firstTill && resp.StatusCode == http.StatusConflict && errCode == "store_has_till" {
			et := fail.Data.ExistingTill
			return none, &StoreHasTillError{Name: clampText(et.Name, 80), LastUsedAt: clampText(et.LastUsedAt, 40)}
		}
		if firstTill && resp.StatusCode == http.StatusConflict && errCode == replaceConfirmRequiredCode {
			et := fail.Data.ExistingTill
			id := strings.TrimSpace(et.DeviceID)
			if id == "" || len(id) > maxReplaceDeviceID {
				// No till to confirm: nothing the wizard can send back.
				return none, &RegisterHTTPError{Op: "pair", Status: resp.StatusCode, Code: errCode, Body: msg}
			}
			return none, &ReplaceConfirmError{DeviceID: id, Name: clampText(et.Name, 80), LastUsedAt: clampText(et.LastUsedAt, 40), Store: fail.Data.Store}
		}
		if resp.StatusCode == http.StatusConflict && errCode == rejoinConfirmRequiredCode {
			t := fail.Data.Till
			t.DeviceID = strings.TrimSpace(t.DeviceID)
			if t.DeviceID == "" || len(t.DeviceID) > maxReplaceDeviceID {
				return none, &RegisterHTTPError{Op: "pair", Status: resp.StatusCode, Code: errCode, Body: msg}
			}
			t.Name, t.Role, t.LastSeen = clampText(t.Name, 80), clampText(t.Role, 40), clampText(t.LastSeen, 40)
			return none, &RejoinConfirmError{Till: t, Store: fail.Data.Store}
		}
		if firstTill && resp.StatusCode == http.StatusConflict && errCode == mainTillOnlineCode {
			return none, &MainTillOnlineError{LastSeen: clampText(fail.Data.LastSeen, 40)}
		}
		return none, &RegisterHTTPError{Op: "pair", Status: resp.StatusCode, Code: errCode, Body: msg}
	}
	var ok struct {
		Data struct {
			StoreID     string        `json:"store_id"`
			MerchantID  string        `json:"merchant_id"`
			DeviceID    string        `json:"device_id"`
			DeviceToken string        `json:"device_token"`
			Store       *PairProfile  `json:"store"`
			Replaced    *ReplacedTill `json:"replaced"`
			Rejoined    *RejoinedTill `json:"rejoined"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &ok); err != nil {
		return none, fmt.Errorf("%w: not valid JSON", errPairAnswerRejected)
	}
	d := ok.Data
	switch {
	case strings.TrimSpace(d.StoreID) == "":
		return none, fmt.Errorf("%w: no store", errPairAnswerRejected)
	case strings.TrimSpace(d.MerchantID) == "":
		return none, fmt.Errorf("%w: no merchant", errPairAnswerRejected)
	case !validRotatedToken(d.DeviceToken):
		return none, fmt.Errorf("%w: malformed credential (length %d)", errPairAnswerRejected, len(d.DeviceToken))
	}
	a := pairAnswer{storeID: d.StoreID, merchantID: d.MerchantID, deviceID: strings.TrimSpace(d.DeviceID), token: d.DeviceToken, store: d.Store}
	if r := d.Replaced; r != nil && strings.TrimSpace(r.DeviceID) != "" {
		a.replaced = &ReplacedTill{DeviceID: clampText(r.DeviceID, maxReplaceDeviceID), Name: clampText(r.Name, 80)}
	}
	if r := d.Rejoined; r != nil && strings.TrimSpace(r.DeviceID) != "" {
		a.rejoined = &RejoinedTill{DeviceID: clampText(r.DeviceID, maxReplaceDeviceID), Name: clampText(r.Name, 80), Role: clampText(r.Role, 40), MainTill: r.MainTill}
	}
	return a, nil
}

// clampText bounds a cloud-supplied string that is later shown to the
// operator.
func clampText(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// FirstTillPairing is a pairing made by the setup wizard (ADR-0166 §2, §4):
// held in memory by the caller and persisted only by Commit, so no check-in
// or sync can run on a wizard that never finished. The token is a secret:
// never log or render it. Store is nil for a cloud that sent no profile.
type FirstTillPairing struct {
	DeviceID, Token, StoreID, MerchantID string
	Store                                *PairProfile
	// Replaced is the main till this pairing replaced (a confirmed replace
	// code, ut-docs#5058); nil for an ordinary pairing.
	Replaced *ReplacedTill
	// Rejoined is the identity an owner rejoin code gave this install
	// (ADR-0248); DeviceID is then the cloud's, not a fresh one. Nil otherwise.
	Rejoined *RejoinedTill
}

// PairFirstTillRejoin posts the owner's code with first_till:true under a fresh
// device id and returns the answer. It writes no setting and adopts nothing.
// The refusals match Pair's: no endpoint (ErrNotConfigured) and an
// environment-pinned identity (ErrPairIdentityPinned) before the code is
// sent, so neither burns it. tillName is the name the cloud shows for the
// till.
//
// replaceDeviceID confirms a replace code (ut-docs#5058): the device id from
// the ReplaceConfirmError an unconfirmed attempt returned; "" for an
// ordinary pairing.
//
// rejoinDeviceID, when set, is the owner-rejoin confirmation (ADR-0248): the
// device id the till showed the operator. The held pairing then carries the
// cloud's device id and identity; Commit persists it instead of a fresh one.
func PairFirstTillRejoin(ctx context.Context, cfg *config.Config, code, tillName, replaceDeviceID, rejoinDeviceID string) (*FirstTillPairing, error) {
	replaceDeviceID = strings.TrimSpace(replaceDeviceID)
	rejoinDeviceID = strings.TrimSpace(rejoinDeviceID)
	if len(rejoinDeviceID) > maxReplaceDeviceID {
		return nil, fmt.Errorf("pair: rejoin target too long")
	}
	if len(replaceDeviceID) > maxReplaceDeviceID {
		return nil, fmt.Errorf("pair: replace target too long")
	}
	code = strings.TrimSpace(code)
	if code == "" || len(code) > maxRedeemCode {
		return nil, fmt.Errorf("enter the pairing code from the shop's cloud account")
	}
	m := Effective(cfg).Marketplace
	if strings.TrimSpace(m.EndpointURL) == "" {
		return nil, ErrNotConfigured
	}
	mu.RLock()
	pinned := tokenExplicit || explicitConfigured || deviceIDExplicit || storeIDExplicit
	mu.RUnlock()
	if pinned {
		return nil, ErrPairIdentityPinned
	}
	newID := "till-" + uuid.NewString()
	a, err := postPairOpts(ctx, m.EndpointURL, code, newID, tillName, buildinfo.Version,
		pairOpts{firstTill: true, replaceDeviceID: replaceDeviceID, rejoinDeviceID: rejoinDeviceID})
	if err != nil {
		var confirm *ReplaceConfirmError
		var rjConfirm *RejoinConfirmError
		if !errors.As(err, &confirm) && !errors.As(err, &rjConfirm) && !errors.Is(err, ErrRejoinNoKey) { // the expected first half of a replace / rejoin
			logging.L().WarnProblemf(ProblemKeyPairFailed, "enrolment: pair-first setup failed: %v (ADR-0166)", err)
		}
		return nil, err
	}
	// The wizard never checked the answered id of an ordinary pairing (its
	// fixtures answer "x"); a takeover is checked strictly.
	if rejoinDeviceID != "" && !answerDeviceOK(a, newID, rejoinDeviceID) {
		err := fmt.Errorf("%w: answered for another device", errPairAnswerRejected)
		logging.L().WarnProblemf(ProblemKeyPairFailed, "enrolment: pair-first setup failed: %v (ADR-0222 §5)", err)
		return nil, err
	}
	p := &FirstTillPairing{DeviceID: newID, Token: a.token, StoreID: a.storeID, MerchantID: a.merchantID, Store: a.store, Replaced: a.replaced}
	if rejoinDeviceID != "" {
		p.DeviceID, p.Rejoined = a.rejoined.DeviceID, a.rejoined
	}
	return p, nil
}

// Commit makes the held pairing this till's cloud identity, exactly as
// Settings pairing does (ADR-0166 §4 step 6). Call it only after the
// wizard's seed is written, so the first pull comes after it.
func (p *FirstTillPairing) Commit(ctx context.Context, cfg *config.Config, kv Settings) (Status, error) {
	if !acquireAttempt(ctx) {
		return CurrentStatus(), fmt.Errorf("%w: %w", ErrAttemptBusy, ctx.Err())
	}
	defer releaseAttempt()
	oldStore := resetIdentityForPair(ctx, kv, false, p.DeviceID)
	adoptPaired(ctx, kv, false, p.DeviceID, p.StoreID, p.MerchantID, p.Token)
	if p.Rejoined != nil {
		adoptRejoinedName(ctx, kv, p.Rejoined)
	}
	storeLeft(ctx, kv, oldStore, p.StoreID)
	logging.ResolveProblems(ProblemKeyPairFailed)
	logging.L().Infof("enrolment: this till is now paired with store %s as device %s (ADR-0166)", p.StoreID, p.DeviceID)
	return CurrentStatus(), nil
}
