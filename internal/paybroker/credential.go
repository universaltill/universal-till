package paybroker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
)

// A provider's connection access token (ADR-0260, card #8204, provider
// framework card 6). A shop that connected a provider's app has no secret key
// on the till: the main (or standalone) till asks the cloud for a short-lived
// token with its ADR-0116 device credential
// (POST .../integrations/{provider}/credential, cloud contract 2026-12-16) and hands it, per call, to the payment plugin as
// `host_credential` plus `host_mode`. One slot per provider id.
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
	FetchedAt    time.Time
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

// slot is one provider's token state (ADR-0260, framework card 6). Slots are
// keyed by the provider id (a payment plugin's entry key); core carries no list
// of providers. The map is bounded.
type slot struct {
	mu      sync.Mutex // one fetch at a time; also guards the fields below
	gen     atomic.Uint64
	cur     Credential
	have    bool
	blocked time.Time
	strikes int
	seenGen uint64 // the gen the held token and backoff belong to
	fail    string // kind of the last failed pull ("" after a good one)
}

// MaxProviderSlots bounds how many providers may hold a token at once.
const MaxProviderSlots = 16

var (
	slotsMu  sync.Mutex // guards slots and credGate; never held across a fetch
	slots    = map[string]*slot{}
	credNow  = time.Now
	credGate func(context.Context) bool
)

// slotFor returns provider's slot; create=false never adds one.
func slotFor(provider string, create bool) (*slot, bool) {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	if s, ok := slots[provider]; ok {
		return s, true
	}
	if !create || !ValidProvider(provider) || len(slots) >= MaxProviderSlots {
		return nil, false
	}
	s := &slot{}
	slots[provider] = s
	return s, true
}

// ForgetHostCredential drops provider's held token and backoff, effective on
// the next HostCredential call (provider "" = every provider): the shop's
// credential source or account changed, so the token belongs to a source that
// may no longer apply (disconnect, reconnect). Never blocks on an in-flight
// fetch (it runs on settings write paths, some inside a transaction): that
// fetch finishes, answers its one caller and is not kept.
func ForgetHostCredential(provider string) {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	for id, s := range slots {
		if provider == "" || provider == id {
			s.gen.Add(1)
		}
	}
}

// SetCredentialGate installs the role check (internal/pages wires it at
// boot): true only on a main or standalone till. nil refuses everything.
func SetCredentialGate(fn func(context.Context) bool) {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	credGate = fn
	// A new gate starts a new session: forget every token and backoff.
	slots = map[string]*slot{}
}

// InvalidateHostCredential drops provider's held token (the plugin answered
// invalid_host_credential); the next HostCredential fetches a new one.
func InvalidateHostCredential(provider string) {
	s, ok := slotFor(provider, false)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cur, s.have = Credential{}, false
}

// HostCredential returns provider's token with at least RefetchMargin left,
// asking the cloud only when it must, with one bounded call.
func HostCredential(ctx context.Context, provider string) (Credential, error) {
	return hostCredential(ctx, provider, false)
}

// PrefetchHostCredential keeps provider's held token fresh in the background
// (ADR-0260 amendment 2b C.6): it fetches when nothing is held or when less
// than half of the token's life is left, and never otherwise. A failure keeps
// the held token (it serves until it expires) and is reported in
// CredentialHealth. Same role gate, backoff and bound as HostCredential.
func PrefetchHostCredential(ctx context.Context, provider string) error {
	_, err := hostCredential(ctx, provider, true)
	return err
}

func hostCredential(ctx context.Context, provider string, prefetch bool) (Credential, error) {
	slotsMu.Lock()
	gate := credGate
	slotsMu.Unlock()
	if gate == nil || !gate(ctx) {
		if s, ok := slotFor(provider, false); ok {
			s.mu.Lock()
			s.cur, s.have = Credential{}, false
			s.mu.Unlock()
		}
		return Credential{}, ErrCredentialRole
	}
	if !ValidProvider(provider) {
		return Credential{}, ErrNotAllowed
	}
	s, ok := slotFor(provider, true)
	if !ok {
		return Credential{}, ErrCredentialUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.gen.Load(); g != s.seenGen {
		s.cur, s.have = Credential{}, false
		s.blocked, s.strikes, s.fail = time.Time{}, 0, ""
		s.seenGen = g
	}
	g := s.seenGen
	now := credNow()
	margin := RefetchMargin
	if prefetch && s.have && !s.cur.FetchedAt.IsZero() {
		if half := s.cur.ExpiresAt.Sub(s.cur.FetchedAt) / 2; half > margin {
			margin = half
		}
	}
	if s.have && s.cur.ExpiresAt.Sub(now) >= margin {
		return s.cur, nil
	}
	if now.Before(s.blocked) {
		if prefetch {
			return Credential{}, ErrCredentialBackoff
		}
		// A token that has not actually expired still beats no token.
		if s.have && now.Before(s.cur.ExpiresAt) {
			return s.cur, nil
		}
		return Credential{}, ErrCredentialBackoff
	}
	cctx, cancel := context.WithTimeout(ctx, CredentialTimeout)
	defer cancel()
	out, err := send(cctx, CallerCore, http.MethodPost, "/v1/integrations/"+provider+"/credential", "app_till_credential", []byte(`{}`))
	if err != nil {
		var he *HTTPError
		switch {
		case errors.As(err, &he) && he.Status == 429:
			s.blocked = now.Add(backoffRate)
			s.fail = FailureOther
		case errors.As(err, &he) && he.Status == 403:
			s.fail = FailureRefused
			s.strikes++
			d := backoffForbidden << uint(min(s.strikes-1, 3))
			s.blocked = now.Add(minDur(d, backoffMax))
		case errors.As(err, &he):
			s.blocked = now.Add(backoffOther)
			s.fail = FailureOther
		default:
			s.blocked = now.Add(backoffOffline)
			s.fail = FailureOffline
		}
		logging.L().Warnf("paybroker: host credential not pulled: %s", credReason(err))
		return Credential{}, ErrCredentialUnavailable
	}
	c, ok := parseCredential(out, now)
	if !ok {
		s.blocked = now.Add(backoffOther)
		s.fail = FailureOther
		logging.L().Warnf("paybroker: host credential answer unusable")
		return Credential{}, ErrCredentialUnavailable
	}
	if s.gen.Load() != g {
		// Forgotten while the call was in flight: answer this caller, keep nothing.
		return c, nil
	}
	s.cur, s.have, s.strikes, s.blocked, s.fail = c, true, 0, time.Time{}, ""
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
	return Credential{token: a.Token, ExpiresAt: exp, LiveMode: a.LiveMode, AccountLabel: label, FetchedAt: now}, true
}

// Kinds of failed pull CredentialHealth reports.
const (
	FailureOffline = "offline" // the cloud could not be reached
	FailureRefused = "refused" // 403: the cloud refuses this till (reconnect needed)
	FailureOther   = "other"   // any other answer, or one that was unusable
)

// Health is what the connect screen shows about the held token. It never
// carries the token.
type Health struct {
	Held         bool
	ExpiresAt    time.Time
	Mode         string
	AccountLabel string
	Failure      string // kind of the last failed pull, "" after a good one
}

// CredentialHealth reads the held token's state without asking the cloud.
// An expired token is not held.
func CredentialHealth(provider string) Health {
	if IsRelay(provider) {
		return relayHealth(provider)
	}
	s, ok := slotFor(provider, false)
	if !ok {
		return Health{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen.Load() != s.seenGen {
		return Health{} // forgotten (source changed, Disconnect): nothing held, no old failure
	}
	h := Health{Failure: s.fail}
	if s.have && credNow().Before(s.cur.ExpiresAt) {
		h.Held, h.ExpiresAt, h.Mode, h.AccountLabel = true, s.cur.ExpiresAt, s.cur.Mode(), s.cur.AccountLabel
	}
	return h
}
