package paybroker

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

// Relay leg of payment_provider_call (ADR-0265 s1, custody relay; card 8548).
// For a provider whose payment entry declares connect.custody "relay" the
// cloud keeps the shop's credential and makes the provider calls itself. The
// plugin builds the provider's own request (its business protocol stays in the
// plugin) and core forwards it:
//
//	POST <enrolment endpoint>/v1/integrations/{provider}/relay/{op}
//	{params, query, body, idempotency_key, binding}  ->  {status, body}
//
// Core knows no provider and no op by name. What it adds or checks:
//   - the binding: from core's own payment dispatch (Binding), never from the
//     plugin ({amount_minor, currency} on an authorize, {max_refund_minor,
//     currency} on a refund); the cloud checks it against the op's amount;
//   - the refund reference: the op and JSON pointer the entry declares
//     (connect.relay_refund {op, ref}) must name the tender's own payment, and
//     that op runs only inside a refund dispatch. The pointer reads the body;
//     "/params/<name>" reads the call's path parameter (ut-docs#8587);
//   - the shape: op name, an envelope with only the four keys, a JSON object
//     body, the request cap.
//
// The answer is the cloud's {status, body}, bounded by MaxResponseBytes and
// otherwise unchanged (the cloud already drops a card-number-shaped body and
// never puts a credential in it). A cloud refusal is an *HTTPError with its
// code: provider_unavailable (502) means the request may have reached the
// provider, so the plugin settles it by status, never by guess.

var relayOpRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// relayEnvelope is what a plugin may send; anything else is refused.
type relayEnvelope struct {
	Params         map[string]string `json:"params,omitempty"`
	Query          map[string]string `json:"query,omitempty"`
	Body           json.RawMessage   `json:"body,omitempty"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
}

type relayBinding struct {
	AmountMinor    int64  `json:"amount_minor,omitempty"`
	Currency       string `json:"currency,omitempty"`
	MaxRefundMinor int64  `json:"max_refund_minor,omitempty"`
}

type relayWire struct {
	relayEnvelope
	Binding *relayBinding `json:"binding,omitempty"`
}

var (
	relayRefundMu     sync.RWMutex
	relayRefundSource func(provider string) (op, ref string)
)

// SetRelayRefundSource installs how a relay provider's refund op and the JSON
// pointer of its payment reference are read (the entry's connect.relay_refund;
// internal/pages wires it at boot). nil = no relay provider can refund.
func SetRelayRefundSource(fn func(provider string) (op, ref string)) {
	relayRefundMu.Lock()
	defer relayRefundMu.Unlock()
	relayRefundSource = fn
}

func relayRefundOf(provider string) (string, string) {
	relayRefundMu.RLock()
	fn := relayRefundSource
	relayRefundMu.RUnlock()
	if fn == nil {
		return "", ""
	}
	return fn(provider)
}

// relayCall is Call for a plugin of a relay provider.
func relayCall(ctx context.Context, provider, op string, plugin []byte) ([]byte, error) {
	if !relayOpRe.MatchString(op) {
		return nil, ErrNotAllowed
	}
	var env relayEnvelope
	if t := bytes.TrimSpace(plugin); len(t) > 0 {
		dec := json.NewDecoder(bytes.NewReader(t))
		dec.DisallowUnknownFields()
		if t[0] != '{' || dec.Decode(&env) != nil || dec.More() {
			return nil, ErrBadBody
		}
	}
	if b := bytes.TrimSpace(env.Body); len(b) > 0 && string(b) != "null" && b[0] != '{' {
		return nil, ErrBadBody
	}
	wire := relayWire{relayEnvelope: env}
	b, bound := BindingFrom(ctx)
	bound = bound && b.Provider == provider
	refundOp, refPtr := relayRefundOf(provider)
	if refundOp != "" && op == refundOp {
		if !bound || b.Kind != BindRefund {
			return nil, ErrNoDispatch
		}
		if b.PI == "" || refundReference(env, refPtr) != b.PI {
			return nil, ErrForeignPI
		}
	}
	if bound {
		switch b.Kind {
		case BindAuthorize:
			wire.Binding = &relayBinding{AmountMinor: b.AmountMinor, Currency: strings.ToUpper(b.Currency)}
		case BindRefund:
			wire.Binding = &relayBinding{MaxRefundMinor: b.MaxRefundMinor, Currency: strings.ToUpper(b.Currency)}
		}
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return nil, ErrBadBody
	}
	// CallerCore: the answer is the cloud's {status, body}, not the tap
	// neutral envelope (FilterForWASM would drop every provider field).
	return send(ctx, CallerCore, http.MethodPost, "/v1/integrations/"+provider+"/relay/"+op, "relay "+provider+"/"+op, body)
}

// refundReference is the payment a refund envelope names: the path parameter
// for a ref of exactly "/params/<name>" (a provider that carries it in the URL,
// ut-docs#8587), else the string at that pointer of the body. "" = none named.
func refundReference(env relayEnvelope, ptr string) string {
	if name, ok := strings.CutPrefix(ptr, "/params/"); ok && name != "" && !strings.Contains(name, "/") {
		return env.Params[name]
	}
	return pointerString(env.Body, ptr)
}

// pointerString reads the string at an RFC 6901 pointer of a JSON object
// ("" when absent, not a string, or the pointer is malformed).
func pointerString(doc json.RawMessage, ptr string) string {
	if !strings.HasPrefix(ptr, "/") || len(doc) == 0 {
		return ""
	}
	var cur any
	if json.Unmarshal(doc, &cur) != nil {
		return ""
	}
	for _, part := range strings.Split(ptr[1:], "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = m[part]
	}
	s, _ := cur.(string)
	return s
}
