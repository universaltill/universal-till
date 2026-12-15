package pages

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Operator proof on POST /api/sync/users/apply (ut-docs#7416, ADR-0115 §1
// amendment 2026-12-04). With users.apply_elevation_required on, the main
// till verifies the acting operator's PIN (actor_pin) itself: the paired
// till's bearer alone no longer lets it name any actor. One round trip, the
// PIN inline, over pinned TLS only (an additional till never sends it
// otherwise; r.TLS is checked here). Failures are throttled per paired till
// -- never through auth.Service, so a hostile till cannot lock operators out
// of the main till's own login.

// The numbers mirror internal/auth/service.go's login lockout.
const (
	proofMaxFailures = 5
	proofWindow      = 10 * time.Minute
	proofLockBase    = 30 * time.Second
	proofLockMax     = 15 * time.Minute
	proofQuietReset  = time.Hour
)

// Refusal codes on the wire.
const (
	proofCodeTLSRequired = "tls_required"
	proofCodeRequired    = "operator_proof_required"
	proofCodeLocked      = "operator_proof_locked"
	proofCodeInvalid     = "operator_proof_invalid"
)

type proofBucket struct {
	fails       []time.Time
	inflight    int
	lockouts    int
	lockedTo    time.Time
	lastFailure time.Time
}

// proofLimiter counts failed operator proofs per paired till. Its map is
// bounded by the number of paired tills: a key exists only after the bearer
// authenticated.
type proofLimiter struct {
	mu  sync.Mutex
	m   map[string]*proofBucket
	now func() time.Time
}

func newProofLimiter(now func() time.Time) *proofLimiter {
	return &proofLimiter{m: map[string]*proofBucket{}, now: now}
}

// userApplyProofLimiter is the main till's limiter (tests swap it). It is
// shared with POST /api/sync/settings/apply (ut-docs#7905): one bucket per
// paired till across users and settings, so splitting guesses between the
// two endpoints never buys extra attempts.
var userApplyProofLimiter = newProofLimiter(time.Now)

// begin reserves one guess for tillID. In-flight guesses count against the
// cap, so a concurrent burst cannot out-run it.
func (l *proofLimiter) begin(tillID string) (ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.m[tillID]
	if b == nil {
		b = &proofBucket{}
		l.m[tillID] = b
	}
	if !b.lastFailure.IsZero() && now.Sub(b.lastFailure) > proofQuietReset {
		b.lockouts, b.fails = 0, nil
	}
	kept := b.fails[:0]
	for _, f := range b.fails {
		if now.Sub(f) <= proofWindow {
			kept = append(kept, f)
		}
	}
	b.fails = kept
	if now.Before(b.lockedTo) {
		return false, b.lockedTo.Sub(now)
	}
	if len(b.fails)+b.inflight >= proofMaxFailures {
		return false, proofLockBase
	}
	b.inflight++
	return true, 0
}

// end settles a guess begin admitted. A success changes nothing else (it
// never clears the window); a failure that fills the window locks the till
// for base<<lockouts, capped, and reports lockedNow.
func (l *proofLimiter) end(tillID string, success bool) (lockedNow bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.m[tillID]
	if b == nil {
		return false
	}
	if b.inflight > 0 {
		b.inflight--
	}
	if success {
		return false
	}
	now := l.now()
	b.fails = append(b.fails, now)
	b.lastFailure = now
	if len(b.fails) < proofMaxFailures {
		return false
	}
	lock := proofLockMax
	if b.lockouts < 6 {
		if d := proofLockBase << b.lockouts; d < proofLockMax {
			lock = d
			b.lockouts++
		}
	}
	b.lockedTo = now.Add(lock)
	b.fails = nil
	return true
}

// maxAuditEntityIDLen caps a caller-supplied user id used as audit entity.
const maxAuditEntityIDLen = 64

// proofRefusal is a refused operator proof; nil = proven.
type proofRefusal struct {
	Status     int
	Code       string
	RetryAfter time.Duration // only for operator_proof_locked
	Counted    bool          // a PIN guess was consumed
	LockedNow  bool          // this guess tipped the till into a lockout
}

// checkOperatorProof decides; pure apart from the limiter. The order is
// binding: transport first (the PIN is never looked at over plain HTTP),
// then presence (a PIN-less old till never needs the limiter), then the
// limiter (a locked till is refused before any PBKDF2), then the PIN.
func checkOperatorProof(isTLS bool, tillID string, actor data.UserRow, pin string, lim *proofLimiter) *proofRefusal {
	if !isTLS {
		return &proofRefusal{Status: http.StatusForbidden, Code: proofCodeTLSRequired}
	}
	if pin == "" {
		return &proofRefusal{Status: http.StatusForbidden, Code: proofCodeRequired}
	}
	if ok, retry := lim.begin(tillID); !ok {
		return &proofRefusal{Status: http.StatusTooManyRequests, Code: proofCodeLocked, RetryAfter: retry}
	}
	// system and kiosk are never operators, whatever hash they hold.
	proven := actor.ID != "system" && actor.ID != "kiosk" && actor.IsActive && actor.PinHash != "" &&
		auth.ValidatePINFormat(pin) == nil && auth.VerifyPIN(pin, actor.PinHash)
	locked := lim.end(tillID, proven)
	if proven {
		return nil
	}
	return &proofRefusal{Status: http.StatusForbidden, Code: proofCodeInvalid, Counted: true, LockedNow: locked}
}

// enforceOperatorProof answers a refused proof and reports whether the
// request may go on. It never logs or audits the PIN or the body.
func enforceOperatorProof(w http.ResponseWriter, r *http.Request, d *common.Deps, posRepo *data.POSRepo,
	till data.TillRow, actor data.UserRow, in syncUserApplyRequest) bool {
	ref := checkOperatorProof(r.TLS != nil, till.ID, actor, in.ActorPIN, userApplyProofLimiter)
	if ref == nil {
		return true
	}
	ctx := r.Context()
	now := time.Now().UTC().Format(time.RFC3339)
	if ref.Counted {
		entity := in.UserID
		// User ids are UUIDs (36 chars) or short seeded ids; the id is
		// caller-supplied and unvalidated here, so cap it at 64 and fall back
		// to the actor rather than store up to 16 KB as the entity.
		if in.Op == "create" || entity == "" || len(entity) > maxAuditEntityIDLen {
			entity = actor.ID
		}
		_ = posRepo.InsertAudit(ctx, nil, actor.ID, "user", entity, "user_apply_proof_refused",
			map[string]any{"via": "till-sync", "till": till.Name, "op": in.Op, "code": ref.Code}, now, "")
	}
	if ref.LockedNow {
		_ = posRepo.InsertAudit(ctx, nil, "system", "user", actor.ID, "user_apply_proof_locked_out",
			map[string]any{"via": "till-sync", "till": till.Name}, now, "")
		logging.L().Warnf("sync users: till %s locked out of operator proofs after repeated wrong PINs", till.Name)
	}
	logging.L().Infof("sync users: %s by %s refused (%s), from %s", in.Op, actor.ID, ref.Code, till.Name)
	writeProofRefusal(w, ref)
	return false
}

// writeProofRefusal answers a refused operator proof: Retry-After (whole
// seconds, at least 1) on a lockout, the code and its message. Shared by
// users/apply and settings/apply (ut-docs#7905).
func writeProofRefusal(w http.ResponseWriter, ref *proofRefusal) {
	msg := map[string]string{
		proofCodeTLSRequired: "operator proof needs pinned TLS",
		proofCodeRequired:    "operator proof required",
		proofCodeLocked:      "too many failed operator proofs from this till",
		proofCodeInvalid:     "operator proof invalid",
	}[ref.Code]
	if ref.Code == proofCodeLocked {
		secs := int(math.Ceil(ref.RetryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
	}
	writeSyncUserError(w, ref.Status, ref.Code, msg)
}
