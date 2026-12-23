package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/tetratelabs/wazero/api"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paybroker"
)

// payment_connect(provider, op, json): the plugin's route to the cloud's
// app-till connect flow (ADR-0198 s3.2 amendment, ADR-0260 amendment 2b). A
// payment plugin draws the "connect my account" screen itself (a view in the
// payments.providers slot); everything with an effect stays in core:
//
//   - Needs net:payment_broker, checked on every call, like
//     payment_provider_call. A plugin may connect only its OWN provider (the
//     key of one of its payment entries, ConnectBackend.OwnsProvider). Core
//     knows no provider by name: the op and JSON pass through to one generic
//     cloud route family with the provider id in the path, the credential-source
//     setting is the one the plugin's payment entry declares (in the plugin's
//     own settings namespace), and a provider the cloud does not support
//     answers {"error":{"code":"not_supported"}}.
//   - start, confirm and disconnect run only inside a ui.action.ask whose
//     button/form was approve:"manager" and whose PIN core accepted (the
//     approval travels on the call context, never in anything the plugin
//     sends). status and cancel run without (cancel only ends the till's own
//     pending flow: owner, 2026-12-15).
//   - Core keeps the credential_source setting, the token (loaded, forgotten,
//     never returned) and the audit row, through ConnectBackend.
//   - Refused with no request (-2): no permission, provider or op unknown, no
//     approval, a till that may not hold the connection (additional till,
//     kiosk, reader app).
//
// A broker failure is an answer, {"error":{"code":"..."}}, never a host error.

// ConnectApproval is the manager who approved the action (G3). Zero = none.
type ConnectApproval struct {
	By    string // user id of the approver (the PIN's owner)
	Actor string // the signed-in user the action ran under
	Role  string
}

type connectApprovalKey struct{}

// WithConnectApproval marks ctx as the context of an action a manager
// approved with their PIN. Only core's page layer calls it, after the PIN.
func WithConnectApproval(ctx context.Context, a ConnectApproval) context.Context {
	return context.WithValue(ctx, connectApprovalKey{}, a)
}

// ConnectApprovalFrom returns the approval WithConnectApproval stamped.
func ConnectApprovalFrom(ctx context.Context) (ConnectApproval, bool) {
	a, ok := ctx.Value(connectApprovalKey{}).(ConnectApproval)
	return a, ok && a.By != ""
}

// ConnectBackend is core's side of the connection: what only core may do.
// Every method is keyed by the calling plugin and the provider id it declares
// (a payment entry key); the setting name and namespace come from that entry.
type ConnectBackend interface {
	// OwnsProvider: pluginID declares provider (a payment entry with that key).
	OwnsProvider(ctx context.Context, pluginID, provider string) bool
	// Declared: that entry declares a connect flow (connect.source_setting).
	Declared(ctx context.Context, pluginID, provider string) bool
	// Available: this till may hold a provider connection (main or standalone,
	// not the reader app, not a kiosk).
	Available(ctx context.Context) bool
	// CredentialSource is the plugin's source setting ("app", "key", "none" or "").
	CredentialSource(ctx context.Context, pluginID, provider string) string
	SetCredentialSource(ctx context.Context, pluginID, provider, source string) error
	// Audit writes the payment_connection row; by.By "" or "system" for a
	// change nobody typed a PIN for.
	Audit(ctx context.Context, by ConnectApproval, provider, action string, payload map[string]any)
	// Health reads the held token's state (never the token), LoadToken pulls
	// the first one, ForgetToken drops it.
	Health(ctx context.Context, pluginID, provider string) paybroker.Health
	LoadToken(ctx context.Context, pluginID, provider string) error
	ForgetToken(pluginID, provider string)
}

var (
	connectMu      sync.RWMutex
	connectBackend ConnectBackend
)

// SetConnectBackend installs core's side (internal/pages wires it at boot);
// nil removes it, after which every payment_connect call is refused.
func SetConnectBackend(b ConnectBackend) {
	connectMu.Lock()
	defer connectMu.Unlock()
	connectBackend = b
}

var (
	errConnectDenied     = errors.New("payment_connect: not permitted here")
	errConnectBadRequest = errors.New("payment_connect: unreadable request")
	errConnectSave       = errors.New("payment_connect: could not save the credential source")
)

const connectCallTimeout = 5 * time.Second

// connectReplyMargin is how long before its caller's deadline a status look
// gives up, so the plugin still has time to draw what it knows ("still
// waiting") instead of being cut off mid-call with nothing on screen.
const connectReplyMargin = 400 * time.Millisecond

// errConnectTimeout: the status look did not finish inside its budget. An
// answer ({"error":{"code":"timeout"}}), never a host error: nothing is known
// to have failed and the plugin simply looks again.
var errConnectTimeout = errors.New("payment_connect: status look timed out")

// connectBudget is how long one op may take. Only the read-only status look is
// fitted inside the caller's deadline (a view ask is bounded by its screen);
// an op that changes the connection keeps the full budget, so it is never
// abandoned half-way by a budget of ours.
func connectBudget(ctx context.Context, op string) time.Duration {
	budget := connectCallTimeout
	if op != "status" {
		return budget
	}
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl) - connectReplyMargin; rem < budget {
			budget = max(rem, 50*time.Millisecond)
		}
	}
	return budget
}

// connectErrorAnswer is the JSON a plugin reads for a failed op.
func connectErrorAnswer(err error) []byte {
	code := paybroker.ErrorCode(err)
	switch {
	case errors.Is(err, errConnectSave):
		code = "save_failed"
	case errors.Is(err, errConnectBadRequest):
		code = "bad_request"
	case errors.Is(err, errConnectTimeout):
		code = "timeout"
	}
	b, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code}})
	return b
}

// connectNeedsApproval: the ops that change the connection.
func connectNeedsApproval(op string) bool {
	return op == "start" || op == "confirm" || op == "disconnect"
}

func loadFirstToken(ctx context.Context, be ConnectBackend, pluginID, provider string) {
	if paybroker.IsRelay(provider) {
		return // a relay provider's token never reaches the till: nothing to pull
	}
	if err := be.LoadToken(ctx, pluginID, provider); err != nil {
		logging.L().Warnf("payment_connect: first token not loaded yet")
	}
}

func healthJSON(h paybroker.Health) map[string]any {
	exp := ""
	if !h.ExpiresAt.IsZero() {
		exp = h.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return map[string]any{"held": h.Held, "expires_at": exp, "mode": h.Mode, "account_label": h.AccountLabel, "failure": h.Failure}
}

// runPaymentConnect is payment_connect without the wasm plumbing. approval is
// nil unless the call is inside a PIN-approved action. A nil error carries the
// answer; errConnectDenied means "refuse with -2".
func runPaymentConnect(ctx context.Context, pluginID string, approval *ConnectApproval, provider, op string, body []byte) ([]byte, error) {
	connectMu.RLock()
	be := connectBackend
	connectMu.RUnlock()
	switch op {
	case "start", "status", "confirm", "cancel", "disconnect":
	default:
		return nil, errConnectDenied
	}
	if be == nil || !be.OwnsProvider(ctx, pluginID, provider) || !be.Available(ctx) {
		return nil, errConnectDenied
	}
	if !paybroker.ValidProvider(provider) || !be.Declared(ctx, pluginID, provider) {
		return nil, paybroker.ErrNotSupported
	}
	if connectNeedsApproval(op) && (approval == nil || approval.By == "") {
		return nil, errConnectDenied
	}
	var req struct {
		FlowID    string `json:"flow_id"`
		HasOwnKey bool   `json:"has_own_key"`
	}
	if len(body) > 0 {
		if json.Unmarshal(body, &req) != nil || len(req.FlowID) > 128 {
			return nil, errConnectBadRequest
		}
	}
	if (op == "confirm" || op == "cancel") && req.FlowID == "" {
		return nil, errConnectBadRequest
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, connectBudget(ctx, op))
	defer cancel()
	by := ConnectApproval{By: "system"}
	if approval != nil {
		by = *approval
	}

	switch op {
	case "start":
		a, err := paybroker.TillStart(ctx, provider)
		if err != nil {
			return nil, err
		}
		be.Audit(ctx, by, provider, "connection_started", map[string]any{})
		ans := map[string]any{"flow_id": a.FlowID}
		if a.InstallURL != "" {
			ans["install_url"] = a.InstallURL
		}
		if a.UserCode != "" {
			ans["user_code"] = a.UserCode
		}
		if a.ExpiresIn > 0 {
			ans["expires_in"] = a.ExpiresIn
		}
		if !a.ExpiresAt.IsZero() {
			ans["expires_at"] = a.ExpiresAt.UTC().Format(time.RFC3339)
		}
		return json.Marshal(ans)

	case "status":
		out := map[string]any{"state": "none"}
		if req.FlowID != "" {
			st, err := paybroker.TillStatus(ctx, provider, req.FlowID)
			if err != nil {
				if ctx.Err() != nil && parent.Err() == nil {
					return nil, errConnectTimeout // our budget ran out, the caller still has time to draw
				}
				return nil, err
			}
			exp := ""
			if !st.ExpiresAt.IsZero() {
				exp = st.ExpiresAt.UTC().Format(time.RFC3339)
			}
			out = map[string]any{"state": st.State, "account_label": st.AccountLabel, "account_suffix": st.AccountSuffix,
				"mode": st.Mode, "expires_at": exp, "install_state": st.InstallState}
			if st.State == "connected" && be.CredentialSource(ctx, pluginID, provider) != "app" {
				// The cloud holds this flow's connection (the answer of a
				// PIN-gated confirm was lost): idempotent, adopt it.
				if err := be.SetCredentialSource(ctx, pluginID, provider, "app"); err != nil {
					logging.L().Errorf("payment_connect: could not save the credential source: %v", err)
					return nil, errConnectSave
				}
				// Audited as system with the original approver the cloud
				// echoes (ADR-0266 E266-4): the cloud reports a till flow
				// connected only after a confirm from this same device, and
				// that confirm needed an accepted manager PIN here.
				approver := st.ConfirmedBy
				if approver == "" {
					approver = "unknown"
				}
				be.Audit(ctx, ConnectApproval{By: "system"}, provider, "connection_made",
					map[string]any{"mode": st.Mode, "account_suffix": st.AccountSuffix, "recovered": true, "approved_by": approver})
				loadFirstToken(ctx, be, pluginID, provider)
			}
		}
		out["credential_source"] = be.CredentialSource(ctx, pluginID, provider)
		out["health"] = healthJSON(be.Health(ctx, pluginID, provider))
		return json.Marshal(out)

	case "confirm":
		a, err := paybroker.TillConfirm(ctx, provider, req.FlowID, by.By)
		if err != nil {
			return nil, err
		}
		if err := be.SetCredentialSource(ctx, pluginID, provider, "app"); err != nil {
			logging.L().Errorf("payment_connect: could not save the credential source: %v", err)
			return nil, errConnectSave // the flow stays open: the next status says connected and retries the save
		}
		replaced := ""
		if req.HasOwnKey {
			replaced = "key"
		}
		be.Audit(ctx, by, provider, "connection_made", map[string]any{"mode": a.Mode, "account_suffix": a.AccountSuffix, "replaced_source": replaced})
		loadFirstToken(ctx, be, pluginID, provider)
		return json.Marshal(map[string]any{"account_label": a.AccountLabel, "account_suffix": a.AccountSuffix, "mode": a.Mode, "livemode": a.Livemode, "replaced_source": replaced})

	case "cancel":
		if err := paybroker.TillCancel(ctx, provider, req.FlowID); err != nil {
			return nil, err
		}
		return []byte(`{}`), nil

	default: // disconnect
		// The cloud first: the sealed token must be gone before the till
		// forgets the connection, or it would stay there unnoticed.
		if err := paybroker.TillDisconnect(ctx, provider); err != nil {
			return nil, err
		}
		after := "none"
		if req.HasOwnKey {
			after = "key"
		}
		if err := be.SetCredentialSource(ctx, pluginID, provider, after); err != nil {
			logging.L().Errorf("payment_connect: could not save the credential source: %v", err)
			return nil, errConnectSave
		}
		be.ForgetToken(pluginID, provider)
		be.Audit(ctx, by, provider, "connection_ended", map[string]any{"source_after": after})
		return json.Marshal(map[string]any{"credential_source": after})
	}
}

func hostPaymentConnect(ctx context.Context, m api.Module, pPtr, pLen, oPtr, oLen, rPtr, rLen, dstPtr, dstCap uint32) int32 {
	s, ok := stateFrom(ctx)
	if !ok {
		return stateErr(ctx)
	}
	if code := brokerAllowed(ctx, s, "payment_connect", BrokerNetPermission); code != 0 {
		return code
	}
	provider, ok1 := readGuest(m, pPtr, pLen)
	op, ok2 := readGuest(m, oPtr, oLen)
	body, ok3 := readGuest(m, rPtr, rLen)
	if !ok1 || !ok2 || !ok3 || len(body) > paybroker.MaxRequestBytes {
		return hostErrInvalid
	}
	var approval *ConnectApproval
	if s.connectApproved {
		a := s.connectApproval
		approval = &a
	}
	out, err := runPaymentConnect(ctx, s.pluginID, approval, string(provider), string(op), body)
	if err != nil {
		if errors.Is(err, errConnectDenied) {
			logging.L().Warnf("[wasm:%s] payment_connect %s/%s refused", s.pluginID, provider, op)
			return hostErrDenied
		}
		return writeGuest(m, dstPtr, dstCap, connectErrorAnswer(err))
	}
	return writeGuest(m, dstPtr, dstCap, out)
}
