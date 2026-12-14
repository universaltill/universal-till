package paybroker

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
)

// The Stripe App access token (ADR-0260, card #8204). A shop that installed
// the Universal Till Stripe App has no secret key on the till: the main (or
// standalone) till asks the cloud for a short-lived token with its ADR-0116
// device credential (POST .../payments/stripe/credential) and hands it, per
// call, to the payment plugin as `host_credential` plus `host_mode`.
//
// Rules, all pinned by credential_test.go:
//   - the token lives in this process's memory only: never written to disk,
//     never logged, never in a page or an error (Credential prints redacted);
//   - it is refetched when less than RefetchMargin is left, or on demand
//     after the plugin answered invalid_host_credential;
//   - 429 and 403 back off (the cloud allows 30 pulls per device per hour),
//     an unreachable cloud blocks for a short while, so a sale never waits
//     twice;
//   - one call is bounded by CredentialTimeout: the sale never blocks on it;
//   - only a till with no sync primary (main or standalone) ever asks; a
//     replica or additional till never holds a token.

const (
	// CredentialTimeout bounds the one cloud call a sale may wait for.
	CredentialTimeout = 5 * time.Second
	// RefetchMargin: a token with less than this left is replaced.
	RefetchMargin = 2 * time.Minute

	maxTokenLen = 2048
	maxLabelLen = 80

	backoffForbidden = 15 * time.Minute
	backoffRate      = 5 * time.Minute
	backoffMax       = time.Hour
	backoffOffline   = 30 * time.Second
	backoffOther     = time.Minute
)

var (
	// ErrCredentialRole: this till is not a main or standalone till (or no
	// gate is wired): it never asks for a token.
	ErrCredentialRole = errors.New("paybroker: this till does not hold a host credential")
	// ErrCredentialBackoff: a recent refusal or outage; no request was made.
	ErrCredentialBackoff = errors.New("paybroker: host credential is backing off")
	// ErrCredentialUnavailable: the request was made and gave no usable token.
	ErrCredentialUnavailable = errors.New("paybroker: host credential unavailable")
)

// Credential is one pulled token. Its token is reachable only through
// Token(); every formatting verb prints a redacted value.
type Credential struct {
	token        string
	ExpiresAt    time.Time
	LiveMode     bool
	AccountLabel string
}

// Token is the access token. Hand it to the plugin call and nothing else.
func (c Credential) Token() string { return c.token }

// Mode is "live" or "test", the plugin's host_mode.
func (c Credential) Mode() string {
	if c.LiveMode {
		return "live"
	}
	return "test"
}

// String, GoString and MarshalJSON keep the token out of every formatter.
func (c Credential) String() string   { return "paybroker.Credential{redacted}" }
func (c Credential) GoString() string { return c.String() }
func (c Credential) MarshalJSON() ([]byte, error) {
	return []byte(`{"redacted":true}`), nil
}

var (
	credMu      sync.Mutex // one fetch at a time; also guards the fields below
	credCur     Credential
	credHave    bool
	credBlocked time.Time
	credStrikes int
	credNow     = time.Now
	credGate    func(context.Context) bool
	credSeenGen uint64 // the credGen the held token and backoff belong to
)

// credGen is the generation of the shop's credential source (ADR-0260 s3,
// ut-docs#8214). ForgetHostCredential bumps it lock-free; HostCredential
// notices the move and starts clean.
var credGen atomic.Uint64

// ForgetHostCredential drops the held token and any backoff, effective on the
// next HostCredential call: the shop's credential source was written, so the
// token belongs to a source that may no longer apply. Never blocks (it runs on
// settings write paths, some inside a transaction), so it takes no lock: a
// fetch already in flight finishes, answers its one caller and is not kept.
func ForgetHostCredential() { credGen.Add(1) }

// SetCredentialGate installs the role check (internal/pages wires it at
// boot): true only on a main or standalone till. nil refuses everything.
func SetCredentialGate(fn func(context.Context) bool) {
	credMu.Lock()
	defer credMu.Unlock()
	credGate = fn
	// A new gate starts a new session: forget the token and any backoff.
	credCur, credHave = Credential{}, false
	credBlocked, credStrikes = time.Time{}, 0
	credSeenGen = credGen.Load()
}

// InvalidateHostCredential drops the held token (the plugin answered
// invalid_host_credential); the next HostCredential fetches a new one.
func InvalidateHostCredential() {
	credMu.Lock()
	defer credMu.Unlock()
	credCur, credHave = Credential{}, false
}

// HostCredential returns a token with at least RefetchMargin left, asking the
// cloud only when it must, with one bounded call.
func HostCredential(ctx context.Context) (Credential, error) {
	credMu.Lock()
	defer credMu.Unlock()
	if credGate == nil || !credGate(ctx) {
		credCur, credHave = Credential{}, false
		return Credential{}, ErrCredentialRole
	}
	g := credGen.Load()
	if g != credSeenGen {
		credCur, credHave = Credential{}, false
		credBlocked, credStrikes = time.Time{}, 0
		credSeenGen = g
	}
	now := credNow()
	if credHave && credCur.ExpiresAt.Sub(now) >= RefetchMargin {
		return credCur, nil
	}
	if now.Before(credBlocked) {
		// A token that has not actually expired still beats no token.
		if credHave && now.Before(credCur.ExpiresAt) {
			return credCur, nil
		}
		return Credential{}, ErrCredentialBackoff
	}
	cctx, cancel := context.WithTimeout(ctx, CredentialTimeout)
	defer cancel()
	out, err := Call(cctx, CallerCore, "stripe", "credential", []byte(`{}`)) // core-neutral:allow ADR-0260 the credential op is a Stripe broker op; the allow-list in Allowed() keys on provider
	if err != nil {
		var he *HTTPError
		switch {
		case errors.As(err, &he) && he.Status == 429:
			credBlocked = now.Add(backoffRate)
		case errors.As(err, &he) && he.Status == 403:
			credStrikes++
			d := backoffForbidden << uint(min(credStrikes-1, 3))
			credBlocked = now.Add(minDur(d, backoffMax))
		case errors.As(err, &he):
			credBlocked = now.Add(backoffOther)
		default:
			credBlocked = now.Add(backoffOffline)
		}
		logging.L().Warnf("paybroker: host credential not pulled: %s", credReason(err))
		return Credential{}, ErrCredentialUnavailable
	}
	c, ok := parseCredential(out, now)
	if !ok {
		credBlocked = now.Add(backoffOther)
		logging.L().Warnf("paybroker: host credential answer unusable")
		return Credential{}, ErrCredentialUnavailable
	}
	credCur, credHave, credStrikes, credBlocked = c, true, 0, time.Time{}
	return c, nil
}

func minDur(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

func credReason(err error) string {
	var he *HTTPError
	if errors.As(err, &he) {
		return "status " + strconv.Itoa(he.Status) + " " + he.Code
	}
	return "cloud unreachable"
}

func parseCredential(raw []byte, now time.Time) (Credential, bool) {
	var a struct {
		Token        string `json:"token"`
		ExpiresAt    string `json:"expires_at"`
		LiveMode     bool   `json:"livemode"`
		AccountLabel string `json:"account_label"`
	}
	if json.Unmarshal(raw, &a) != nil {
		return Credential{}, false
	}
	if a.Token == "" || len(a.Token) > maxTokenLen {
		return Credential{}, false
	}
	for _, r := range a.Token {
		if r <= ' ' || r == 0x7f {
			return Credential{}, false
		}
	}
	exp, err := time.Parse(time.RFC3339, a.ExpiresAt)
	if err != nil || !exp.After(now) {
		return Credential{}, false
	}
	label := strings.TrimSpace(a.AccountLabel)
	if rs := []rune(label); len(rs) > maxLabelLen {
		label = string(rs[:maxLabelLen])
	}
	return Credential{token: a.Token, ExpiresAt: exp, LiveMode: a.LiveMode, AccountLabel: label}, true
}
