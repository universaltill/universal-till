// Package paybroker is the till's neutral forwarder to ut-cloud's payment
// broker (ut-docs#3049, readiness doc ut-docs#6461 §3d, cloud side
// ut-docs#6454): POST <enrolment endpoint>/v1/payments/{provider}/{op}
// with this till's ADR-0116 device credential as the Bearer.
//
// Three callers share it, each with its own op set (Caller, ADR-0198 §3.2):
// the native shell (mobile.TapToPayCloud, in-process — never an HTTP route,
// so the 0.0.0.0-bound server exposes nothing new), the WASM host fn
// payment_provider_call (ut-docs#6455, only inside a bound payment dispatch)
// and core's own post-tap confirmation. Core never
// parses provider JSON beyond the cloud's error code, and never logs a
// body: bodies carry the Terminal connection-token secret and the
// PaymentIntent client secret. The cloud derives the store from the token,
// never from the body.
package paybroker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netaccess"
)

// Timeout bounds one broker call end to end.
const Timeout = 15 * time.Second

// MaxResponseBytes caps a broker response; anything larger is refused.
const MaxResponseBytes = 64 << 10

// MaxRequestBytes caps a request body; anything larger is refused with no
// request.
const MaxRequestBytes = 64 << 10

var (
	// ErrNotAllowed: the provider/op pair is not on the allow-list.
	ErrNotAllowed = errors.New("paybroker: provider/op not allowed")
	// ErrNotEnrolled: this till has no cloud enrolment (endpoint + device
	// credential) to call the broker with.
	ErrNotEnrolled = errors.New("paybroker: till not enrolled with the cloud")
	// ErrOffline: the cloud could not be reached.
	ErrOffline = errors.New("paybroker: cloud unreachable")
	// ErrResponseTooLarge: the response exceeded MaxResponseBytes.
	ErrResponseTooLarge = errors.New("paybroker: response too large")
	// ErrRequestTooLarge: the request body exceeded MaxRequestBytes.
	ErrRequestTooLarge = errors.New("paybroker: request too large")
	// ErrInsecureEndpoint: the enrolment's endpoint is not https. The
	// device credential and the provider secrets in broker bodies never
	// travel in the clear; only a loopback endpoint may be plain http.
	ErrInsecureEndpoint = errors.New("paybroker: cloud endpoint is not https")
)

// HTTPError is a non-2xx broker answer. Code is the cloud's
// {"error":{"code":…}} when it sent one (e.g. not_onboarded).
type HTTPError struct {
	Status int
	Code   string
}

func (e *HTTPError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("paybroker: cloud answered %d (%s)", e.Status, e.Code)
	}
	return fmt.Sprintf("paybroker: cloud answered %d", e.Status)
}

// Target is where the broker is and who this till is.
type Target struct {
	BaseURL string // the enrolment's cloud endpoint, e.g. https://cloud.universaltill.com/api
	Bearer  string // this till's ADR-0116 device credential
}

var (
	mu       sync.RWMutex
	resolver func(context.Context) (Target, bool)

	// Default TLS verification; a redirect is answered as an HTTPError,
	// never followed with the credential.
	client = func() *http.Client {
		c := netaccess.NewClient(Timeout)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return c
	}()
)

// SetTargetResolver installs how the broker target is read, per call (so a
// till that enrols or rotates its credential after boot needs no restart).
// internal/pages wires it at boot from the live enrolment; nil removes it.
func SetTargetResolver(fn func(context.Context) (Target, bool)) {
	mu.Lock()
	defer mu.Unlock()
	resolver = fn
	// A new (or removed) credential source starts with a clean slate: a refusal
	// of the previous credential says nothing about this one, and the
	// process-wide memory must not leak across tests (ut-docs#7303).
	noteRoleUnrecorded(false)
}

// Allowed reports whether caller may use provider/op (ADR-0198 §3.2). Any
// other caller, provider or op is refused with no request.
//
// The providers come from the installed plugins, never a list in core:
// internal/pages installs SetProviderSource, which answers true for a provider
// id that an active payment plugin declares as its payment entry key.
func Allowed(caller Caller, provider, op string) bool {
	if !matrix[op][caller] {
		return false
	}
	providerMu.RLock()
	known := providerSource
	providerMu.RUnlock()
	return known != nil && ValidProvider(provider) && known(provider)
}

var (
	providerMu     sync.RWMutex
	providerSource func(provider string) bool
)

// SetProviderSource installs how a provider id is recognised (nil refuses all).
func SetProviderSource(fn func(provider string) bool) {
	providerMu.Lock()
	defer providerMu.Unlock()
	providerSource = fn
}

// Call forwards body to the broker's provider/op and returns its 2xx
// response body unchanged, except to a plugin (CallerHostFn), which gets
// only the neutral fields and a body core built from its dispatch's
// Binding. A nil or empty body is sent as {}.
func Call(ctx context.Context, caller Caller, provider, op string, body []byte) ([]byte, error) {
	if caller == CallerHostFn && IsRelay(provider) {
		// A relay provider's plugin speaks its provider's own protocol through
		// the cloud relay (relay.go); the tap op matrix is not its op set.
		providerMu.RLock()
		known := providerSource
		providerMu.RUnlock()
		if known == nil || !known(provider) {
			return nil, ErrNotAllowed
		}
		return relayCall(ctx, provider, op, body)
	}
	if !Allowed(caller, provider, op) {
		return nil, ErrNotAllowed
	}
	switch {
	case caller == CallerHostFn:
		built, err := hostBody(ctx, provider, op, body)
		if err != nil {
			return nil, err
		}
		body = built
	case caller == CallerNative && op == "session_create":
		if err := checkCreate(ctx, provider, body); err != nil {
			return nil, err
		}
	}
	return send(ctx, caller, http.MethodPost, "/v1/payments/"+provider+"/"+op, provider+"/"+op, body)
}

// send is the one HTTP leg both the payment ops (Call) and the provider connect
// till routes (apptill.go) use: https (or loopback) only, the device Bearer,
// bounded body and response, the cloud's error code kept, no body ever logged.
// route is appended to the enrolment endpoint; label is what the log says.
func send(ctx context.Context, caller Caller, method, route, label string, body []byte) ([]byte, error) {
	mu.RLock()
	resolve := resolver
	mu.RUnlock()
	if resolve == nil {
		return nil, ErrNotEnrolled
	}
	t, ok := resolve(ctx)
	if !ok || t.BaseURL == "" || t.Bearer == "" {
		return nil, ErrNotEnrolled
	}
	// https only, or plain http to this machine's loopback (local tests,
	// an on-prem cloud on the same host): the request carries the device
	// Bearer and the reply provider secrets. Inline, not a helper: Call is
	// reached only through gomobile today, which deadcode does not root
	// (scripts/ci/deadcode-baseline.txt, ut-docs#3406).
	secure := false
	if u, err := url.Parse(t.BaseURL); err == nil && u.Host != "" {
		switch u.Scheme {
		case "https":
			secure = true
		case "http":
			host := u.Hostname()
			ip := net.ParseIP(host)
			secure = host == "localhost" || (ip != nil && ip.IsLoopback())
		}
	}
	if !secure {
		logging.L().Warnf("paybroker: %s refused: the cloud endpoint is not https", label)
		return nil, ErrInsecureEndpoint
	}
	if len(body) > MaxRequestBytes {
		return nil, ErrRequestTooLarge
	}
	if len(body) == 0 && method != http.MethodGet && method != http.MethodDelete {
		body = []byte(`{}`)
	}

	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	endpoint := strings.TrimRight(t.BaseURL, "/") + route
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, rdr)
	if err != nil {
		return nil, fmt.Errorf("paybroker: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+t.Bearer)
	if rdr != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		logging.L().Warnf("paybroker: %s unreachable after %s", label, time.Since(start).Round(time.Millisecond))
		return nil, fmt.Errorf("%w: %s", ErrOffline, label)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	took := time.Since(start).Round(time.Millisecond)
	if err != nil {
		logging.L().Warnf("paybroker: %s status=%d read failed after %s", label, resp.StatusCode, took)
		return nil, fmt.Errorf("%w: %s", ErrOffline, label)
	}
	if len(out) > MaxResponseBytes {
		logging.L().Warnf("paybroker: %s status=%d response over %d bytes, refused", label, resp.StatusCode, MaxResponseBytes)
		return nil, ErrResponseTooLarge
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		he := &HTTPError{Status: resp.StatusCode, Code: errorCode(out)}
		logging.L().Warnf("paybroker: %s status=%d code=%q in %s", label, resp.StatusCode, he.Code, took)
		if he.Code == CodeDeviceRoleUnrecorded || he.Code == CodeDeviceRoleUnconfirmed {
			noteRoleUnrecorded(true)
		}
		return nil, he
	}
	noteRoleUnrecorded(false)
	if label == "app_till_status" || strings.HasPrefix(label, "relay ") {
		// polled every 3 s while a connect screen waits, and a relay payment polls
		// about once a second: no INFO line per call
		logging.L().Debugf("paybroker: %s status=%d in %s", label, resp.StatusCode, took)
	} else {
		logging.L().Infof("paybroker: %s status=%d in %s", label, resp.StatusCode, took)
	}
	if caller == CallerHostFn {
		return FilterForWASM(out), nil
	}
	return out, nil
}

// errorCode reads the cloud's {"error":{"code":…}}, or "" — the only field
// of a broker body core ever reads. Only a short code-shaped value is kept,
// since it reaches the log.
func errorCode(body []byte) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	c := e.Error.Code
	if len(c) > 64 {
		return ""
	}
	for _, r := range c {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return ""
		}
	}
	return c
}

// CodeDeviceRoleUnrecorded is the cloud's refusal of a credential whose role
// was never recorded at issuance (ADR-0198 Amendment 2026-11-23, D4).
const CodeDeviceRoleUnrecorded = "device_role_unrecorded"

// CodeDeviceRoleUnconfirmed is the cloud's refusal of an additional credential
// whose role the till has not reported yet (it confirms on its next check-in).
const CodeDeviceRoleUnconfirmed = "device_role_unconfirmed"

// roleUnrecordedTTL is how long a refusal keeps the till saying "set this
// till up again".
const roleUnrecordedTTL = 10 * time.Minute

var (
	roleMu         sync.Mutex
	roleUnrecorded time.Time
)

func noteRoleUnrecorded(refused bool) {
	roleMu.Lock()
	defer roleMu.Unlock()
	if refused {
		roleUnrecorded = time.Now()
	} else {
		roleUnrecorded = time.Time{}
	}
}

// RoleUnrecordedRecently reports whether the cloud refused this till's
// credential as role-unrecorded within the last few minutes and no broker call
// has succeeded since.
func RoleUnrecordedRecently() bool {
	roleMu.Lock()
	defer roleMu.Unlock()
	return !roleUnrecorded.IsZero() && time.Since(roleUnrecorded) < roleUnrecordedTTL
}
