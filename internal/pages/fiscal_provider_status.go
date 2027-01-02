package pages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netreach"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// fiscal.provider.status.ask (ADR-0226 amendment 2026-12-03, contract
// fiscal-sign-ask.md section fiscal.provider.status.ask; ut-docs#7296): the
// owner-fired test and recovery seam of the connect screen. Provider-neutral:
// it asks the ACTIVE signer (the holder of the fiscal.sign.ask group) and
// reads back a handful of documented fields. Germany is shadow/test only
// (ADR-0040): nothing here is a compliance feature.

const fiscalProviderStatusAskEvent = plugins.FiscalProviderStatusAskEvent

// fiscalProviderStatusBudget bounds the blocking ask an owner waits for.
const fiscalProviderStatusBudget = plugins.FiscalStatusTimeout

// fiscalProviderStatusMaxAnswer caps the answer core will parse; a signer
// that prints more is treated as a parse failure. The signatures of the
// receipts it sent are in the answer (contract 1.27.0).
const fiscalProviderStatusMaxAnswer = 256 << 10

// fiscalStatusBusy allows one test or recover at a time: two presses (two
// tabs, a double tap) could otherwise hold both of the signer's WASM slots
// for 5 s, or send two recovery receipts.
var fiscalStatusBusy sync.Mutex

// Ops the screen may send. Nothing else ever reaches the plugin.
const (
	fiscalStatusOpTest    = "test"
	fiscalStatusOpRecover = "recover"
	fiscalStatusOpStart   = "start"
)

// Steps the screen can show. The plugin names the first six; core adds the
// four network steps by diagnosing a transport failure.
const stepTransport = "transport"

// stepRequestRefused: the service answered 400. fiskaltrust answers so when the
// account id or the token is not known, so the text names them.
const stepRequestRefused = "request_refused"

var fiscalPluginSteps = []string{"no_credential", "http_status", "auth", "parse", stepTransport, "not_permitted"}

// fiscalStatusDiagnose runs the neutral step diagnosis; the options are the
// test seam (production: port 443, system resolver and roots, 3 s per step).
var (
	fiscalStatusDiagnoseOpts netreach.DiagnoseOptions
	fiscalStatusDiagnose     = func(ctx context.Context, host string) netreach.DiagnoseResult {
		return netreach.Diagnose(ctx, host, fiscalStatusDiagnoseOpts)
	}
)

// providerStatusResult is everything core keeps of an answer: the documented
// fields only. The rest of the response is dropped on read; it is never
// stored, logged or rendered.
type providerStatusResult struct {
	// Available is false when nothing was asked (no signer, no subscriber,
	// unknown op).
	Available bool
	// Busy: another test or recover is running; nothing was asked.
	Busy         bool
	OK           bool
	Step         string // "" when OK; a plugin step or dns/connect/tls/timeout
	HTTPStatus   int
	Host         string // only a host the signer holds as a granted net: host
	Environments []string
	FailedMode   bool
	// QueueState / QueueReason: optional, plugin-supplied, sanitised on read.
	// "" = unknown (an older plugin; keep the old behaviour).
	QueueState  string
	QueueReason string
}

// Queue states a signer may report (ut-docs contract fiscal-sign-ask.md,
// fiscal.provider.status.ask). Anything else reads as unknown.
const (
	QueueOutOfService         = "out_of_service"
	QueueInitialOperationSent = "initial_operation_sent"
	QueueReady                = "ready"
)

const fiscalQueueReasonMax = 40

// cleanQueueState allows only the three documented states.
func cleanQueueState(s string) string {
	switch s {
	case QueueOutOfService, QueueInitialOperationSent, QueueReady:
		return s
	}
	return ""
}

// cleanQueueReason keeps a short code of [a-z0-9_] (plugin-supplied, so it is
// never trusted); anything else, or longer than 40 bytes, is dropped.
func cleanQueueReason(s string) string {
	if len(s) == 0 || len(s) > fiscalQueueReasonMax {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return ""
		}
	}
	return s
}

type rawProviderStatus struct {
	Status       string   `json:"status"`
	Step         string   `json:"step"`
	HTTPStatus   int      `json:"http_status"`
	Host         string   `json:"host"`
	Environments []string `json:"environments"`
	FailedMode   bool     `json:"failed_mode"`
	QueueState   string   `json:"queue_state"`
	QueueReason  string   `json:"queue_reason"`
	// Receipts are the signed receipts of this ask, for the till to keep.
	Receipts []rawOtherReceipt `json:"receipts"`
}

// fiscalStatusSigner is the active signer when it also answers the status
// ask: the active owner of fiscal.sign.ask AND a subscriber of the status
// event. Anyone else is never asked.
func fiscalStatusSigner(ctx context.Context, d *common.Deps) (string, bool) {
	return signerFor(ctx, d, fiscalProviderStatusAskEvent)
}

// signerFor is the active signer when it also subscribes to event.
func signerFor(ctx context.Context, d *common.Deps, event string) (string, bool) {
	if d == nil || d.Db == nil {
		return "", false
	}
	id, _, found, err := data.NewPluginRepo(d.Db).ActiveHookOwner(ctx, nil, plugins.FiscalSignAskEvent, "")
	if err != nil || !found {
		return "", false
	}
	if !slices.Contains(plugins.SharedBus(d.Db).SubscriberIDs(event), id) {
		return "", false
	}
	return id, true
}

// fiscalStatusAvailable: a status-ask subscriber that is the active signer exists.
func fiscalStatusAvailable(ctx context.Context, d *common.Deps) bool {
	_, ok := fiscalStatusSigner(ctx, d)
	return ok
}

// fiscalStatusHosts are the net: hosts the signer is granted (probeable
// public names only).
func fiscalStatusHosts(ctx context.Context, d *common.Deps, signer string) []string {
	needs, err := plugins.PluginNetworkNeeds(ctx, d.Db, signer)
	if err != nil {
		logging.L().Warnf("fiscal provider status: read permissions of %s: %v", signer, err)
		return nil
	}
	return needs.Hosts
}

// fiscalStatusCanTest: the Test button exists only when it can work, i.e. a
// status-ask signer exists and holds at least one granted host.
func fiscalStatusCanTest(ctx context.Context, d *common.Deps) bool {
	id, ok := fiscalStatusSigner(ctx, d)
	return ok && len(fiscalStatusHosts(ctx, d, id)) > 0
}

// askFiscalProviderStatus sends {"op":op} to the active signer (blocking,
// 5000 ms) and returns the sanitised answer. On step "transport" it runs the
// step diagnosis, but only for a host that is one of the signer's granted
// net: hosts. A test also records the non-secret last result for display.
func askFiscalProviderStatus(ctx context.Context, d *common.Deps, op string) providerStatusResult {
	if op != fiscalStatusOpTest && op != fiscalStatusOpRecover && op != fiscalStatusOpStart {
		return providerStatusResult{}
	}
	signer, ok := fiscalStatusSigner(ctx, d)
	if !ok {
		return providerStatusResult{}
	}
	if !fiscalStatusBusy.TryLock() {
		return providerStatusResult{Available: true, Busy: true}
	}
	defer fiscalStatusBusy.Unlock()
	res := providerStatusResult{Available: true}
	asked, _ := signingAccount(ctx, d)
	askCtx, cancel := context.WithTimeout(ctx, fiscalProviderStatusBudget)
	defer cancel()
	raw, answered, err := plugins.SharedBus(d.Db).AskPlugin(askCtx, signer, fiscalProviderStatusAskEvent, map[string]string{"op": op})
	switch {
	case err != nil && (errors.Is(askCtx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)):
		res.Step = "timeout"
	case err != nil || !answered:
		res.Step = "parse"
	case len(raw) > fiscalProviderStatusMaxAnswer:
		res.Step = "parse"
	default:
		var in rawProviderStatus
		if json.Unmarshal(raw, &in) != nil || (in.Status != "ok" && in.Status != "failed") {
			res.Step = "parse"
			break
		}
		keepOtherReceipts(ctx, d, asked, in.Receipts)
		res.OK = in.Status == "ok"
		res.FailedMode = in.FailedMode
		res.QueueState = cleanQueueState(in.QueueState)
		res.QueueReason = cleanQueueReason(in.QueueReason)
		if in.HTTPStatus >= 100 && in.HTTPStatus <= 599 {
			res.HTTPStatus = in.HTTPStatus
		}
		for _, e := range in.Environments {
			if (e == fiscal.CloudEnvSandbox || e == fiscal.CloudEnvProduction) && !slices.Contains(res.Environments, e) {
				res.Environments = append(res.Environments, e)
			}
		}
		granted := fiscalStatusHosts(ctx, d, signer)
		host := strings.ToLower(strings.TrimSpace(in.Host))
		if host != "" && slices.Contains(granted, host) {
			res.Host = host
		}
		if !res.OK {
			res.Step = in.Step
			if !slices.Contains(fiscalPluginSteps, res.Step) {
				res.Step = "parse"
			}
			if res.Step == "http_status" && res.HTTPStatus == http.StatusBadRequest {
				res.Step = stepRequestRefused
			}
			if res.Step == stepTransport && res.Host != "" {
				dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				res.Step = diagnosisStep(fiscalStatusDiagnose(dctx, res.Host))
				cancel()
			}
		}
	}
	if op == fiscalStatusOpTest {
		recordFiscalStatus(ctx, d, res)
	}
	return res
}

// diagnosisStep maps the diagnosis to a screen step. A full pass after the
// plugin reported a transport failure means the service answers now: the
// plugin's own 5 s budget is the likely cause, shown as "timeout".
func diagnosisStep(r netreach.DiagnoseResult) string {
	switch r {
	case netreach.DiagnoseDNS, netreach.DiagnoseConnect, netreach.DiagnoseTLS, netreach.DiagnoseTimeout:
		return string(r)
	}
	return "timeout"
}

// providerStatusLast is the stored, non-secret last-test outcome.
type providerStatusLast struct {
	At           time.Time `json:"at"`
	Status       string    `json:"status"`
	Step         string    `json:"step,omitempty"`
	Host         string    `json:"host,omitempty"`
	Environments []string  `json:"environments,omitempty"`
	FailedMode   bool      `json:"failed_mode,omitempty"`
	QueueState   string    `json:"queue_state,omitempty"`
	QueueReason  string    `json:"queue_reason,omitempty"`
	// NeedsRecover is the staff "report the outage, then recover" flag
	// (ADR-0241 4.3): raised by an unsigned sale or by a test that reported a
	// failed mode; NEVER cleared by a test, only by an accepted recovery. It is
	// separate from the last-test fields so raising it neither invents nor
	// re-dates a test result (At is zero when no test was ever pressed).
	NeedsRecover   bool      `json:"needs_recover,omitempty"`
	NeedsRecoverAt time.Time `json:"needs_recover_at,omitempty"`
	// Recover is the outcome of the last recovery press ("ok" or "failed"),
	// RecoverStep its step; both cleared by the next test.
	StartStep   string `json:"start_step,omitempty"` // why the last start receipt was not accepted ("" = none, or accepted)
	Recover     string `json:"recover,omitempty"`
	RecoverStep string `json:"recover_step,omitempty"`
	// OtherAccount: another connection was typed since this test.
	OtherAccount bool `json:"other_account,omitempty"`
}

// fiscalStatusLastMu serialises every read-modify-write of the stored record
// (a test result, a raise by an unsigned sale, the recovery result), so a
// raise made while a test is finishing is never lost. Never held across an ask.
var fiscalStatusLastMu sync.Mutex

func recordFiscalStatus(ctx context.Context, d *common.Deps, res providerStatusResult) {
	if d.Settings == nil {
		return
	}
	fiscalStatusLastMu.Lock()
	defer fiscalStatusLastMu.Unlock()
	last := providerStatusLast{At: time.Now().UTC(), Status: "failed", Step: res.Step, Host: res.Host, Environments: res.Environments, FailedMode: res.FailedMode, QueueState: res.QueueState, QueueReason: res.QueueReason}
	last = keepNeedsRecover(ctx, d, last, res.FailedMode)
	if res.OK {
		last.Status, last.Step = "ok", ""
	}
	writeFiscalStatusLast(ctx, d, last)
}

// keepNeedsRecover carries the stored "needs recover" flag into a freshly
// built test record: a test never clears it (only an accepted recovery does),
// and a test that saw the provider's failed mode raises it.
func keepNeedsRecover(ctx context.Context, d *common.Deps, next providerStatusLast, providerFailed bool) providerStatusLast {
	prev, _ := fiscalStatusLast(ctx, d)
	next.NeedsRecover, next.NeedsRecoverAt = prev.NeedsRecover, prev.NeedsRecoverAt
	if providerFailed && !next.NeedsRecover {
		next.NeedsRecover, next.NeedsRecoverAt = true, time.Now().UTC()
	}
	return next
}

// needsRecover: staff still have to report the outage and recover.
func (l providerStatusLast) needsRecover() bool { return l.NeedsRecover || l.FailedMode }

func writeFiscalStatusLast(ctx context.Context, d *common.Deps, last providerStatusLast) {
	if err := storeFiscalStatusLast(ctx, d, last); err != nil {
		logging.L().Warnf("fiscal provider status: store last result: %v", err)
	}
}

func storeFiscalStatusLast(ctx context.Context, d *common.Deps, last providerStatusLast) error {
	b, err := json.Marshal(last)
	if err != nil {
		return err
	}
	return sdSet(ctx, d, map[string]string{fiscal.SigningProviderStatusKey(d.CurrentState().Country): string(b)})
}

// fiscalStatusLast reads the stored last-test outcome for display.
func fiscalStatusLast(ctx context.Context, d *common.Deps) (providerStatusLast, bool) {
	var last providerStatusLast
	if d.Settings == nil {
		return last, false
	}
	v, ok, err := d.Settings.Get(ctx, fiscal.SigningProviderStatusKey(d.CurrentState().Country))
	if err != nil || !ok || json.Unmarshal([]byte(v), &last) != nil || (last.At.IsZero() && !last.NeedsRecover && last.Recover == "") {
		return providerStatusLast{}, false
	}
	return last, true
}

// OK reports whether the stored last test passed.
func (l providerStatusLast) OK() bool { return l.Status == "ok" }

// fiscalRecoverReachable: the recover action can actually be reached and
// answered on this till: provider choice on, DE market, fiskaltrust is the
// active provider, this is the main till (not a satellite) and a status-ask
// signer exists. The banner and the flag are gated on exactly this, so a
// banner never shows where it could not be cleared (fiskaly, no provider,
// satellite, flag off): the receipt notice is the only signal there.
func fiscalRecoverReachable(ctx context.Context, d *common.Deps) bool {
	return d != nil && d.Db != nil && signingProviderFlagOn(d) && signingProviderMarket(d) &&
		activeProviderIs(ctx, d, fiscal.ProviderFiskaltrust) && !tillFollowsMain(ctx, d) &&
		fiscalStatusAvailable(ctx, d)
}

// noteFiscalSigningFailed raises the stored "needs recover" flag after a sale
// or refund completed unsigned (ADR-0241 Decision 4.3, ut-docs#7874), so the
// staff banner shows and the owner's recover button is offered. Only where
// recover is reachable (fiscalRecoverReachable). It never asks the provider:
// recover stays a human action and signing is never retried (ADR-0056). It
// touches no last-test field.
func noteFiscalSigningFailed(ctx context.Context, d *common.Deps) {
	if d == nil || d.Settings == nil || !fiscalRecoverReachable(ctx, d) {
		return
	}
	fiscalStatusLastMu.Lock()
	defer fiscalStatusLastMu.Unlock()
	last, _ := fiscalStatusLast(ctx, d)
	if last.NeedsRecover {
		return
	}
	last.NeedsRecover, last.NeedsRecoverAt = true, time.Now().UTC()
	writeFiscalStatusLast(ctx, d, last)
}
