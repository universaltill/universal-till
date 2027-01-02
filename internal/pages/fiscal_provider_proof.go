package pages

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// How a shop with a cloud signing account earns
// fiscal.signing_device_configured (ADR-0226 Decision 4, ut-docs#8922): the
// provider's queue is in service (an accepted start receipt), then one
// ordinary sale comes back signed with complete evidence. Both with the
// account stored on this main till; a sandbox account is recorded for display
// and never marks the shop configured. The policy is internal/fiscal
// provider_proof.go.

// fiscalProofMu serialises every read-modify-write of the proof. Never held
// across an ask.
var fiscalProofMu sync.Mutex

// tillOwnedFiscalKey: settings only the till itself writes (provider page,
// connect screen, setup wizard, signing service). A free-text edit could pick
// a provider without the clean-boundary check or forge a proof.
func tillOwnedFiscalKey(key string) bool {
	for _, p := range []string{
		"fiscal.signing_provider.", "fiscal.signing_provider_env.", "fiscal.signing_provider_status.",
		"fiscal.signing_provider_proof.", "fiscal.signing_device.", "fiscal.day_close.",
		signingMarkKey, easyFromMyKey, // a prefix: signingSettledKey too
		"entitlement.", // the cloud's answers, real signing among them (ut-docs#8924)
	} {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// cloudSignerOnMainTill reports whether this is an additional till of a shop
// whose cloud account signs, which only the main till can.
func cloudSignerOnMainTill(ctx context.Context, d *common.Deps) bool {
	if !signingProviderMarket(d) || !tillFollowsMain(ctx, d) {
		return false
	}
	provider, err := fiscal.ActiveProvider(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
	return err == nil && fiscal.IsCloudAccountProvider(provider)
}

// signingAccount is the cloud account this till signs with right now, without
// its token. ok=false on an additional till, in a market without provider
// choice, with another provider, or with nothing readable stored.
func signingAccount(ctx context.Context, d *common.Deps) (fiscal.CloudAccount, bool) {
	if d == nil || d.Settings == nil || !signingProviderMarket(d) || tillFollowsMain(ctx, d) {
		return fiscal.CloudAccount{}, false
	}
	provider, err := fiscal.ActiveProvider(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
	if err != nil || !fiscal.IsCloudAccountProvider(provider) {
		return fiscal.CloudAccount{}, false
	}
	a, ok, err := fiscal.NewCloudAccountCredentialStore().Load()
	if err != nil || !ok || a.Provider != provider {
		return fiscal.CloudAccount{}, false
	}
	a.AccessToken = ""
	return a, true
}

// noteProviderAnswer applies the answer of a connection test or a recovery (op).
// asked is the account stored when it was sent; if another one is stored now the answer says
// nothing about it.
func noteProviderAnswer(ctx context.Context, d *common.Deps, op string, asked fiscal.CloudAccount, actor string, res providerStatusResult) {
	fiscalProofMu.Lock()
	defer fiscalProofMu.Unlock()
	if now, ok := signingAccount(ctx, d); !ok || now != asked {
		return
	}
	country := d.CurrentState().Country
	p, err := fiscal.ReadProviderProof(ctx, fiscalSettingsReader(d), country)
	if err != nil {
		logging.L().Errorf("signing proof: %v", err)
		return
	}
	inService := queueInService(res)
	if inService && (!p.SameAccount(asked) || p.StartReceiptAt == "") {
		p = fiscal.ProofFor(asked)
		p.StartReceiptAt = time.Now().UTC().Format(time.RFC3339)
		if writeProof(ctx, d, p, nil) {
			connectAudit(ctx, d, actor, "start_receipt_accepted", map[string]any{"provider": p.Provider, "environment": p.Environment, "queue_state": res.QueueState})
		}
		return
	}
	if !p.SameAccount(asked) || p.Environment != fiscal.CloudEnvProduction || !p.Complete() || !signingDeviceConfigured(ctx, d) {
		return // nothing is configured, so nothing can be failing
	}
	// Only the provider's own answer counts: a refused credential, or a queue
	// out of service right after a recovery receipt it answered. A test shows
	// the last known queue state, which may be old. A timeout, a missing
	// connection or a server error is an outage: a proven shop goes on selling
	// (ADR-0241 Decision 4.1, ADR-0048 Decision 1).
	refused := !res.OK && res.Step == "auth"
	stopped := op == fiscalStatusOpRecover && res.HTTPStatus/100 == 2 && !res.FailedMode && res.QueueState == QueueOutOfService
	switch {
	case refused || stopped:
		why := "credential_refused"
		if stopped {
			why = "queue_out_of_service"
		}
		setSignerFailing(ctx, d, actor, why)
	case inService:
		clearSignerFailing(ctx, d, actor)
	}
}

func setSignerFailing(ctx context.Context, d *common.Deps, actor, why string) {
	key := fiscal.SigningDeviceFailingSinceKey(d.CurrentState().Country)
	if sdGet(ctx, d, key) != "" {
		return // keep the first moment
	}
	if err := sdSet(ctx, d, map[string]string{key: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		logging.L().Errorf("signing proof: mark the signer failing: %v", err)
		return
	}
	connectAudit(ctx, d, actor, "signer_failing", map[string]any{"reason": why})
}

func clearSignerFailing(ctx context.Context, d *common.Deps, actor string) {
	key := fiscal.SigningDeviceFailingSinceKey(d.CurrentState().Country)
	if sdGet(ctx, d, key) == "" {
		return
	}
	if err := sdSet(ctx, d, map[string]string{key: ""}); err != nil {
		logging.L().Errorf("signing proof: clear the failing mark: %v", err)
		return
	}
	connectAudit(ctx, d, actor, "signer_healthy", nil)
}

// completeEvidence: everything a signed German sale must carry. A bare
// "approved" is not a proof that anything was signed.
func (e *fiscalTSEEvidence) completeEvidence() bool {
	return e.hasSignature() && e.TransactionNumber > 0 && e.SignatureCounter > 0 && e.LogTime != "" && e.SignatureAlgorithm != "" && e.SerialNumber != ""
}

// noteSignedSale applies a committed, approved sale: the first one after the
// start receipt is the self-test. asked is the account stored when the sale
// was sent to the signer. Best effort: a failed write leaves the shop
// unproven, and the next signed sale tries again.
func noteSignedSale(ctx context.Context, d *common.Deps, asked fiscal.CloudAccount, saleID, actor string, res fiscalSignResult) {
	if !isSelfTest(res) {
		return
	}
	fiscalProofMu.Lock()
	defer fiscalProofMu.Unlock()
	if now, ok := signingAccount(ctx, d); !ok || now != asked {
		return
	}
	country := d.CurrentState().Country
	p, err := fiscal.ReadProviderProof(ctx, fiscalSettingsReader(d), country)
	if err != nil {
		logging.L().Errorf("signing proof: %v", err)
		return
	}
	if !p.SameAccount(asked) || p.StartReceiptAt == "" {
		return
	}
	if p.Complete() {
		clearSignerFailing(ctx, d, actor) // it signs, so it works
		return
	}
	p.SelfTestAt, p.SelfTestSale = time.Now().UTC().Format(time.RFC3339), saleID
	var mark map[string]string
	if p.Environment == fiscal.CloudEnvProduction {
		mark = map[string]string{
			fiscal.SigningDeviceConfiguredKey(country):   "true",
			fiscal.SigningDeviceFailingSinceKey(country): "",
			// The mark no longer stands for a provisioned device credential
			// (ut-docs#7050), so the boot check must not look for one.
			tseCredentialHeldKey: "false",
		}
	}
	if writeProof(ctx, d, p, mark) {
		connectAudit(ctx, d, actor, "self_test_passed", map[string]any{"provider": p.Provider, "environment": p.Environment, "sale": saleID, "configured": mark != nil})
	}
}

// writeProof stores p together with extra, in one write.
func writeProof(ctx context.Context, d *common.Deps, p fiscal.ProviderProof, extra map[string]string) bool {
	b, err := json.Marshal(p)
	if err != nil {
		return false
	}
	kv := map[string]string{fiscal.SigningProviderProofKey(d.CurrentState().Country): string(b)}
	for k, v := range extra {
		kv[k] = v
	}
	if err := sdSet(ctx, d, kv); err != nil {
		logging.L().Errorf("signing proof: store: %v", err)
		return false
	}
	return true
}

// clearSigningProof drops the proof, and with a cloud account in use also the
// mark that rests on it. An error means nothing was changed: the caller stops,
// because the old proof must not outlive its account.
func clearSigningProof(ctx context.Context, d *common.Deps, actor, reason string) error {
	fiscalProofMu.Lock()
	defer fiscalProofMu.Unlock()
	return clearSigningProofLocked(ctx, d, actor, reason)
}

func clearSigningProofLocked(ctx context.Context, d *common.Deps, actor, reason string) error {
	country := d.CurrentState().Country
	proofKey, markKey := fiscal.SigningProviderProofKey(country), fiscal.SigningDeviceConfiguredKey(country)
	proof, _, err := d.Settings.Get(ctx, proofKey)
	if err != nil {
		return err
	}
	provider, err := fiscal.ActiveProvider(ctx, fiscalSettingsReader(d), country)
	if err != nil {
		return err
	}
	kv := map[string]string{}
	if proof != "" {
		kv[proofKey] = ""
	}
	marked := false
	// A mark another provider earned stays while the new account is only being
	// prepared (ADR-0226 Decision 5 step 1).
	if fiscal.IsCloudAccountProvider(provider) {
		mark, _, err := d.Settings.Get(ctx, markKey)
		if err != nil {
			return err
		}
		if marked = settingIsTrue(mark); marked {
			kv[markKey] = "false"
		}
		if key := fiscal.SigningDeviceFailingSinceKey(country); sdGet(ctx, d, key) != "" {
			kv[key] = ""
		}
	}
	if len(kv) == 0 {
		return nil
	}
	if err := sdSet(ctx, d, kv); err != nil {
		return err
	}
	connectAudit(ctx, d, actor, "proof_cleared", map[string]any{"reason": reason, "was_configured": marked})
	return nil
}

// reconcileSigningProof runs at start and when this till becomes the main
// till: a proof is worth nothing without its account on this disk (a restored
// backup, a new main till). The account is read from the disk only; a disk
// error proves nothing and changes nothing.
func reconcileSigningProof(ctx context.Context, d *common.Deps) {
	if d == nil || d.Settings == nil || !signingProviderMarket(d) || tillFollowsMain(ctx, d) {
		return
	}
	country := d.CurrentState().Country
	provider, err := fiscal.ActiveProvider(ctx, fiscalSettingsReader(d), country)
	if err != nil || !fiscal.IsCloudAccountProvider(provider) {
		return
	}
	fiscalProofMu.Lock()
	defer fiscalProofMu.Unlock()
	a, stored, lerr := fiscal.NewCloudAccountCredentialStore().Load()
	if lerr != nil && !credentialStoreUndecodable(lerr) {
		logging.L().Warnf("signing proof: account unreadable, leaving the state as it is: %v", lerr)
		return
	}
	p, err := fiscal.ReadProviderProof(ctx, fiscalSettingsReader(d), country)
	if err != nil {
		logging.L().Warnf("signing proof: %v", err)
		return
	}
	if lerr == nil && stored && p.SameAccount(a) {
		return
	}
	if err := clearSigningProofLocked(ctx, d, "", "account_not_on_this_till"); err != nil {
		logging.L().Errorf("signing proof: clear: %v", err)
	}
}

// The first real sale of a new account (ADR-0241 point 5(a)): a shop that
// already takes real sales proves a new account with one sale that is paid in
// cash, by staff, at the main till. Nothing else is open before it.

type firstSaleState int

const (
	firstSaleCashOnly  firstSaleState = iota + 1 // the account waits, but this sale does not qualify
	firstSaleNotSigned                           // it was tried and is not proven to be signed
	firstSaleTip
	firstSaleVoucher
)

var errFirstSaleNotSigned = errors.New("the first sale of a new signing account came back without a complete signature")

// firstSaleProblem says why this is not a plain cash sale by staff on the
// cashier's own basket; 0 when it is one.
func firstSaleProblem(d *common.Deps, engine *pos.Service, in pos.SaleInput, payments []pos.PaymentInput, actorID string) firstSaleState {
	if engine != d.Engine || actorID == "kiosk" || in.Offline || defaultedSaleType(in.SaleType) != "sale" || len(payments) == 0 {
		return firstSaleCashOnly
	}
	if len(in.VoucherIssues) > 0 {
		return firstSaleVoucher
	}
	var problem firstSaleState
	for _, p := range payments {
		switch {
		case p.VoucherID != "":
			return firstSaleVoucher
		case p.MethodID != "cash":
			problem = firstSaleCashOnly
		case !p.TipAmount.IsZero() && problem == 0:
			problem = firstSaleTip
		}
	}
	return problem
}

// waitsForFirstSale: the shop's production account has its start receipt, and
// only the first signed sale is missing.
func waitsForFirstSale(ctx context.Context, d *common.Deps) bool {
	account, ok := signingAccount(ctx, d)
	if !ok || account.Environment != fiscal.CloudEnvProduction {
		return false
	}
	p, err := fiscal.ReadProviderProof(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
	return err == nil && p.SameAccount(account) && p.StartReceiptAt != "" && !p.Complete()
}

// beginFirstSale decides what a closed gate means for this sale. refused is
// the gate's own error; it stays unless only the first signed sale is missing. The connection is
// checked here, before anything is signed.
func beginFirstSale(ctx context.Context, d *common.Deps, engine *pos.Service, in pos.SaleInput, payments []pos.PaymentInput, actorID string, refused error) (bool, error) {
	var closed *fiscalNeverConfiguredError
	if !errors.As(refused, &closed) || !closed.waiting {
		return false, refused
	}
	if problem := firstSaleProblem(d, engine, in, payments, actorID); problem != 0 {
		return false, &fiscalNeverConfiguredError{first: problem}
	}
	// A customer waits: the limit of a signature, not the longer one of a test.
	checkCtx, cancel := context.WithTimeout(ctx, fiscalSignAskBudget)
	defer cancel()
	res := askFiscalProviderStatus(checkCtx, d, fiscalStatusOpTest)
	if !queueInService(res) {
		logging.L().Warnf("signing proof: the first sale was refused, the connection check failed (step %q, queue %q)", res.Step, res.QueueState)
		return false, &fiscalNeverConfiguredError{first: firstSaleNotSigned}
	}
	return true, nil
}

// provesAccount: the sale came back signed, complete, from the account that is
// still in use.
func provesAccount(ctx context.Context, d *common.Deps, asked fiscal.CloudAccount, known bool, res fiscalSignResult) bool {
	if !known || !isSelfTest(res) {
		return false
	}
	now, ok := signingAccount(ctx, d)
	return ok && now == asked
}

// isSelfTest: an approved answer that proves a signature.
func isSelfTest(res fiscalSignResult) bool {
	return res.Outcome == fiscalSignApproved && res.Evidence.completeEvidence() && res.AskTotal > 0
}

func queueInService(res providerStatusResult) bool {
	return res.OK && !res.FailedMode && (res.QueueState == QueueReady || res.QueueState == QueueInitialOperationSent)
}

// errRealSalesNotAllowed: the cloud's switch for real signing is not on for
// this shop, or it is not known to be a live shop (ADR-0241, ut-docs#8924).
var errRealSalesNotAllowed = errors.New("real sales cannot be turned on: real signing is not switched on for this shop")

// rejectRealSalesOn is the one check of every writer of "real sales"
// (settings page, additional till, cloud directive). Only turning it on is
// checked; every other key and value passes.
func rejectRealSalesOn(ctx context.Context, d *common.Deps, key, value string) error {
	if key == keyInvoiceSellerName || key == keyInvoiceSellerAddress {
		return rejectEmptyShopDetails(ctx, d, value)
	}
	if key != fiscal.KeySystemOfRecord || !fiscal.Truthy(value) {
		return nil
	}
	ok, err := fiscal.RealSalesAllowed(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
	if err != nil {
		return err
	}
	if !ok {
		return errRealSalesNotAllowed
	}
	if seller, _ := sellerConfig(ctx, d); fiscal.SupportsSigningProviderChoice(d.CurrentState().Country) && (seller.Name == "" || seller.Address == "") {
		return errShopDetailsMissing
	}
	return nil
}

// errShopDetailsMissing: a receipt of a real sale must carry the seller's full
// name and address (KassenSichV section 6 number 1).
var errShopDetailsMissing = errors.New("real sales need the shop's full name and address on the receipt")

// rejectEmptyShopDetails keeps name and address while the shop sells for real.
func rejectEmptyShopDetails(ctx context.Context, d *common.Deps, value string) error {
	if strings.TrimSpace(value) != "" || !fiscal.SupportsSigningProviderChoice(d.CurrentState().Country) {
		return nil
	}
	if on, err := fiscal.IsSystemOfRecord(ctx, fiscalSettingsReader(d)); err != nil || !on {
		return err
	}
	return errShopDetailsMissing
}
