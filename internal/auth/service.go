package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

const (
	// CookieName carries the opaque session token. No Secure flag: tills
	// serve plain HTTP on localhost/LAN.
	CookieName = "ut_session"

	SessionTTL = 12 * time.Hour

	maxFailedAttempts = 5

	// lockoutDuration is the first lockout; every further lockout in a row
	// doubles it (30 s, 60 s, 2 min, 4 min, 8 min...) up to
	// maxLockoutDuration. A flat 30 s allowed ~600 guesses an hour, so a
	// 4-digit PIN fell in ~17 h; at the 15 min cap the steady rate is ~20
	// guesses an hour (~500 h for the 10 000-PIN space) (ut-docs#5141).
	lockoutDuration    = 30 * time.Second
	maxLockoutDuration = 15 * time.Minute

	// lockoutWindow is the sliding window failed guesses are counted in when
	// auth.lockout_sliding_window is on (ut-docs#7601).
	lockoutWindow = 10 * time.Minute

	// lockoutQuietReset is how long without a single failed guess drops the
	// escalation back to lockoutDuration. It must stay >= maxLockoutDuration
	// so waiting the level out is never cheaper than just sitting out the cap.
	lockoutQuietReset = time.Hour
)

var (
	ErrInvalidPIN       = errors.New("invalid pin")
	ErrPINNotAuthorized = fmt.Errorf("pin belongs to a person who cannot authorize managers: %w", ErrInvalidPIN)
	ErrLockedOut        = errors.New("too many failed attempts")
	ErrPINTaken         = errors.New("pin already in use")
)

// User is the authenticated operator attached to a request.
type User struct {
	ID          string
	Username    string
	DisplayName string
	Role        string
}

// IsManager reports whether the user can approve manager-gated actions.
// super_admin is included (ut-docs#761 review finding 2) — it's the top of
// the role hierarchy (canManage in users_page.go already treats it that
// way), so it must never be a role that grants LESS than manager/admin.
func (u User) IsManager() bool {
	return u.Role == "manager" || u.Role == "admin" || u.Role == "super_admin"
}

// Service owns login, session resolution and the failed-attempt lockout.
type Service struct {
	repo *data.AuthRepo

	// idleLockMinutes > 0 revokes sessions idle for longer than the window
	// (docs: pos-auth.md idle auto-lock). 0 = disabled.
	idleLockMinutes atomic.Int64
	// onIdleLock is the audit seam (set by pages.Init; auth stays SQL-free).
	onIdleLock atomic.Value // func(ctx context.Context, userID string)
	// anonymousRootRedirect is the ut-docs#1259 seam (set by pages.Init;
	// auth stays SQL-free) — lets Middleware send an unauthenticated "/"
	// somewhere other than /login (the self-order kiosk landing, when
	// display.mode=self_order). Returns "" for the ordinary case.
	anonymousRootRedirect atomic.Value // func(ctx context.Context) string
	// cspReportSink is the ut-docs#2913 seam (set by pages.Init only when
	// UT_CSP_REPORT_ONLY is on): while false, POST /csp-report is not
	// auth-exempt, so with the flag off the chain is exactly as before.
	cspReportSink atomic.Bool
	// boardOnly holds the token hashes of sessions that went idle on a
	// display board (ut-docs#2935): still served for board requests, revoked
	// by anything else. In memory on purpose — after a restart the next
	// board request narrows an idle session again, so nothing is lost.
	// Entries for sessions revoked elsewhere (RevokeUserSessions, expiry)
	// stay until that token is presented again: bounded by logins, 64 B each.
	boardOnly sync.Map // token hash -> struct{}

	// tenders counts each session's own running POST /api/pos/tender requests
	// (ut-docs#8740), by token hash. Guarded by tenderMu; an entry lives only
	// as long as the handler runs (beginTender).
	tenderMu sync.Mutex
	tenders  map[string]int

	// slidingLockout is the ut-docs#7601 seam (set by pages.Init; auth stays
	// SQL-free): reports whether the auth.lockout_sliding_window flag is on.
	// Not installed = off.
	slidingLockout atomic.Value // func() bool

	mu       sync.Mutex
	failures int
	// failTimes holds the in-window failed guesses while the sliding window
	// is on (len <= maxFailedAttempts).
	failTimes []time.Time
	lockedTo  time.Time
	// lockouts is the consecutive-lockout level (the next lockout lasts
	// lockoutDuration<<lockouts). A successful PIN does not reset it, or an
	// attacker could hand the 30 s rate back by letting a real login through
	// between rounds; only lockoutQuietReset of silence does (ut-docs#5141).
	lockouts    int
	lastFailure time.Time
	// inFlight counts guesses between beginAttempt and endAttempt.
	inFlight int
	// now is the clock; nil means time.Now. Tests inject one to skip waits.
	now func() time.Time
}

func NewService(db *sql.DB) *Service {
	return &Service{repo: data.NewAuthRepo(db)}
}

func (s *Service) Repo() *data.AuthRepo { return s.repo }

// SetSlidingLockoutCheck installs the reader of the dark flag
// auth.lockout_sliding_window (ut-docs#7601).
func (s *Service) SetSlidingLockoutCheck(fn func() bool) {
	if fn != nil {
		s.slidingLockout.Store(fn)
	}
}

// SlidingLockoutEnabled reports whether the sliding lockout window is on.
func (s *Service) SlidingLockoutEnabled() bool {
	fn, _ := s.slidingLockout.Load().(func() bool)
	return fn != nil && fn()
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// clock returns the current time (the injectable now, else time.Now).
func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// recordFailure counts a wrong PIN. The 5th in a row locks the device for
// lockoutDuration<<lockouts, capped at maxLockoutDuration (ut-docs#5141).
func (s *Service) recordFailure() {
	sliding := s.SlidingLockoutEnabled() // read before s.mu: the check may touch the DB
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failLocked(sliding)
}

// beginAttempt checks the lockout and reserves a slot for this guess in one
// step, before the (slow) PIN comparison: guesses still being verified
// count against maxFailedAttempts, so concurrent guesses can't all pass the
// check before any of them is recorded. false = locked out; true must be
// followed by exactly one endAttempt (ut-docs#5141 review).
func (s *Service) beginAttempt() bool {
	sliding := s.SlidingLockoutEnabled()
	s.mu.Lock()
	defer s.mu.Unlock()
	failures := s.failures
	if sliding {
		s.pruneFailTimesLocked(s.clock())
		failures = len(s.failTimes)
	}
	if s.clock().Before(s.lockedTo) || failures+s.inFlight >= maxFailedAttempts {
		return false
	}
	s.inFlight++
	return true
}

// endAttempt releases beginAttempt's slot and records the outcome. A guess
// that errored before verifying counts as a failure (fail closed).
func (s *Service) endAttempt(ok bool) {
	sliding := s.SlidingLockoutEnabled()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inFlight--
	if ok {
		if sliding {
			// ut-docs#7601: a right PIN proves nothing about the guesses
			// before it; the in-window failures (and any lock) stand.
			return
		}
		s.failures = 0
		s.lockedTo = time.Time{}
		return
	}
	s.failLocked(sliding)
}

// pruneFailTimesLocked drops failures older than lockoutWindow; s.mu held.
func (s *Service) pruneFailTimesLocked(now time.Time) {
	cutoff := now.Add(-lockoutWindow)
	kept := s.failTimes[:0]
	for _, t := range s.failTimes {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	s.failTimes = kept
}

// failLocked is recordFailure's body; s.mu must be held. sliding selects the
// ut-docs#7601 window counting (failTimes) over the consecutive counter.
func (s *Service) failLocked(sliding bool) {
	now := s.clock()
	if !s.lastFailure.IsZero() && now.Sub(s.lastFailure) > lockoutQuietReset {
		s.lockouts = 0
		s.failures = 0
		s.failTimes = nil
	}
	s.lastFailure = now
	if sliding {
		s.pruneFailTimesLocked(now)
		s.failTimes = append(s.failTimes, now)
		s.failures = len(s.failTimes)
	} else {
		s.failures++
	}
	if s.failures >= maxFailedAttempts {
		d := lockoutDuration << s.lockouts
		if d < maxLockoutDuration {
			s.lockouts++
		} else {
			// Capped: stop incrementing so the shift can never overflow.
			d = maxLockoutDuration
		}
		s.lockedTo = now.Add(d)
		s.failures = 0
		s.failTimes = nil
	}
}

// FindUserByPIN identifies the operator a PIN belongs to (PIN-only login).
// It does NOT touch the lockout counters — Login does.
func (s *Service) FindUserByPIN(ctx context.Context, pin string) (data.UserRow, bool, error) {
	if err := ValidatePINFormat(pin); err != nil {
		return data.UserRow{}, false, nil
	}
	users, err := s.repo.ListActiveUsersWithPIN(ctx)
	if err != nil {
		return data.UserRow{}, false, err
	}
	for _, u := range users {
		if VerifyPIN(pin, u.PinHash) {
			return u, true, nil
		}
	}
	return data.UserRow{}, false, nil
}

// checkPIN verifies a PIN under the device-wide lockout: every failed check
// (keypad login or manager approval) counts against the same limiter, so no
// endpoint is a brute-force oracle. Lockouts escalate from 30 s to a 15 min
// cap and only decay after an hour without failures (ut-docs#5141).
func (s *Service) checkPIN(ctx context.Context, pin string) (data.UserRow, error) {
	if !s.beginAttempt() {
		return data.UserRow{}, ErrLockedOut
	}
	u, ok, err := s.FindUserByPIN(ctx, pin)
	s.endAttempt(err == nil && ok)
	if err != nil {
		return data.UserRow{}, err
	}
	if !ok {
		return data.UserRow{}, ErrInvalidPIN
	}
	return u, nil
}

// Login verifies the PIN and creates a session, enforcing the lockout.
// The returned token goes into the cookie; only its hash is stored.
func (s *Service) Login(ctx context.Context, pin string) (User, string, error) {
	u, err := s.checkPIN(ctx, pin)
	if err != nil {
		return User{}, "", err
	}
	token, err := s.CreateSession(ctx, u.ID)
	if err != nil {
		return User{}, "", err
	}
	return User{ID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Role: u.Role}, token, nil
}

// AuthorizeManager verifies a manager/admin PIN for a gated action (no
// session is created). Shares the login lockout; a wrong PIN of any role
// counts as a failure.
func (s *Service) AuthorizeManager(ctx context.Context, pin string) (User, error) {
	if !s.beginAttempt() {
		return User{}, ErrLockedOut
	}
	if err := ValidatePINFormat(pin); err != nil {
		s.endAttempt(false)
		return User{}, ErrInvalidPIN
	}
	users, err := s.repo.ListActiveUsersWithPIN(ctx)
	if err != nil {
		s.endAttempt(false)
		return User{}, err
	}
	var found bool
	for _, u := range users {
		if !VerifyPIN(pin, u.PinHash) {
			continue
		}
		found = true
		if u.Role == "manager" || u.Role == "admin" || u.Role == "super_admin" {
			s.endAttempt(true)
			return User{ID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Role: u.Role}, nil
		}
	}
	s.endAttempt(false)
	if found {
		return User{}, ErrPINNotAuthorized
	}
	return User{}, ErrInvalidPIN
}

// CreateSession issues a fresh session token for a user (login, first-boot setup).
func (s *Service) CreateSession(ctx context.Context, userID string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	if _, err := s.repo.InsertSession(ctx, hashToken(token), userID, time.Now().Add(SessionTTL)); err != nil {
		return "", err
	}
	// Best-effort housekeeping: drop revoked/week-old-expired sessions.
	_ = s.repo.PurgeDeadSessions(ctx, time.Now().Add(-7*24*time.Hour))
	return token, nil
}

// SetIdleLockMinutes applies the auth.idle_lock_minutes setting (0 disables).
func (s *Service) SetIdleLockMinutes(minutes int) {
	if minutes < 0 {
		minutes = 0
	}
	s.idleLockMinutes.Store(int64(minutes))
}

// IdleLockMinutes returns the active idle window (0 = disabled).
func (s *Service) IdleLockMinutes() int { return int(s.idleLockMinutes.Load()) }

// SetIdleLockAudit installs the callback fired when a session is idle-locked.
func (s *Service) SetIdleLockAudit(fn func(ctx context.Context, userID string)) {
	if fn != nil {
		s.onIdleLock.Store(fn)
	}
}

// SetAnonymousRootRedirect installs the callback Middleware consults for an
// unauthenticated request to "/" (ut-docs#1259). Returning a non-empty path
// sends the browser there instead of /login — used to route a self-order-
// mode till's anonymous "/" straight to the (already auth-exempt) kiosk
// landing, since every kiosk launcher (unitill-kiosk-launch.sh, the desktop
// shell, the Android app) opens "/", not /self-order directly, and this is
// also what keeps a self-order kiosk usable across a reboot once its own
// display-mode switch has revoked the acting browser's session.
func (s *Service) SetAnonymousRootRedirect(fn func(ctx context.Context) string) {
	if fn != nil {
		s.anonymousRootRedirect.Store(fn)
	}
}

// EnableCSPReportSink makes POST /csp-report auth-exempt (ut-docs#2913).
// pages.Init calls it only when UT_CSP_REPORT_ONLY is on, the same moment
// it registers the route; without it the path gets the session check like
// any other.
func (s *Service) EnableCSPReportSink() {
	s.cspReportSink.Store(true)
}

// anonymousRootDest returns SetAnonymousRootRedirect's answer for this
// request, or "" if none was installed or it declined to redirect.
func (s *Service) anonymousRootDest(ctx context.Context) string {
	if fn, ok := s.anonymousRootRedirect.Load().(func(context.Context) string); ok && fn != nil {
		return fn(ctx)
	}
	return ""
}

// touchInterval keeps last_seen_at fresh enough for the idle window without
// a SQLite write per request: well under the window, at most once a minute.
func touchInterval(window time.Duration) time.Duration {
	interval := time.Minute
	if window > 0 && window/4 < interval {
		interval = window / 4
	}
	return interval
}

// Resolve returns the operator for a session token, if the session is live.
// A session idle for longer than the configured window is revoked here. The
// till's own timer (app.js) also revokes on its verdict via IdleLock, because
// this clock trails it after a page load (ut-docs#3005); either one locks.
func (s *Service) Resolve(ctx context.Context, token string) (User, bool) {
	return s.ResolveFor(ctx, token, true, false)
}

// ResolveNoTouch is Resolve for requests nobody made by touching the till:
// background polls (ut-docs#2901) and /login's "already signed in?" check.
// It revokes an idle session exactly like Resolve, but never refreshes
// last_seen_at — otherwise a sale screen polling every few seconds keeps
// its session alive forever and the idle auto-lock never fires.
func (s *Service) ResolveNoTouch(ctx context.Context, token string) (User, bool) {
	return s.ResolveFor(ctx, token, false, false)
}

// ResolveFor is the middleware's resolve. touch=false never refreshes
// last_seen_at (background polls). board=true marks a display-board
// request (ut-docs#2935): a session idle past the window is narrowed to
// board-only and served, instead of revoked, so an untouched kitchen
// display keeps running. A board-only session is served only for board
// requests, never touched, and revoked by any other request — including
// Resolve and ResolveNoTouch, so no handler ever sees it as signed in.
func (s *Service) ResolveFor(ctx context.Context, token string, touch, board bool) (User, bool) {
	if token == "" {
		return User{}, false
	}
	return s.resolveHash(ctx, hashToken(token), touch, board)
}

// SessionCheck returns a check of token's session for work that outlives
// the request (an AI-agent job, ut-docs#4143): it resolves like
// ResolveNoTouch — so an idle session is revoked and idle-lock audited by
// the check itself — but keeps only the token's hash, never the token.
func (s *Service) SessionCheck(token string) func(ctx context.Context) (User, bool) {
	if token == "" {
		return func(context.Context) (User, bool) { return User{}, false }
	}
	hash := hashToken(token)
	return func(ctx context.Context) (User, bool) { return s.resolveHash(ctx, hash, false, false) }
}

// beginTender marks that the session behind token has its own tender request
// running; the returned func ends the mark. Until then the session does not
// idle-lock: the customer may take minutes on the card machine, and a till
// that went to the keypad meanwhile would come back to a basket that looks
// unpaid (ut-docs#8740). The mark never counts as activity by itself. Its end
// does, once, so the window starts again when the cashier gets the till back;
// a session revoked meanwhile (Lock, a changed PIN) stays revoked.
func (s *Service) beginTender(token string) func(ctx context.Context) {
	hash := hashToken(token)
	s.tenderMu.Lock()
	if s.tenders == nil {
		s.tenders = map[string]int{}
	}
	s.tenders[hash]++
	s.tenderMu.Unlock()
	return func(ctx context.Context) {
		// Touch BEFORE the mark goes, and on a context the client cannot
		// cancel: no poll may see an old last_seen_at with no tender running.
		_ = s.repo.TouchSession(context.WithoutCancel(ctx), hash)
		s.tenderMu.Lock()
		defer s.tenderMu.Unlock()
		if s.tenders[hash]--; s.tenders[hash] <= 0 {
			delete(s.tenders, hash)
		}
	}
}

func (s *Service) tenderRunning(hash string) bool {
	s.tenderMu.Lock()
	defer s.tenderMu.Unlock()
	return s.tenders[hash] > 0
}

func (s *Service) resolveHash(ctx context.Context, hash string, touch, board bool) (User, bool) {
	// Read before the row: a tender that ends in between has touched the
	// session first (beginTender), so the row read after it is fresh.
	paying := s.tenderRunning(hash)
	row, ok, err := s.repo.LookupSession(ctx, hash)
	if err != nil || !ok {
		if err == nil {
			s.boardOnly.Delete(hash)
		}
		return User{}, false
	}
	u := User{ID: row.UserID, Username: row.Username, DisplayName: row.DisplayName, Role: row.Role}
	window := time.Duration(s.idleLockMinutes.Load()) * time.Minute
	if _, narrowed := s.boardOnly.Load(hash); narrowed {
		switch {
		case window == 0:
			// Auto-lock was switched off since: nothing to narrow for.
			s.boardOnly.Delete(hash)
		case board:
			return u, true
		default:
			s.boardOnly.Delete(hash)
			_ = s.repo.RevokeSession(ctx, hash)
			return User{}, false
		}
	}
	idle := time.Since(row.LastSeenAt)
	if window > 0 && idle > window && !paying {
		if board {
			// Audit once, even when several board polls cross the window
			// together. A restart forgets the map, so a still-idle board
			// is narrowed (and audited) once more after it — accepted.
			if _, already := s.boardOnly.LoadOrStore(hash, struct{}{}); !already {
				s.auditIdleLock(ctx, row.UserID)
			}
			return u, true
		}
		_ = s.repo.RevokeSession(ctx, hash)
		s.auditIdleLock(ctx, row.UserID)
		return User{}, false
	}
	if touch && idle >= touchInterval(window) {
		_ = s.repo.TouchSession(ctx, hash)
	}
	return u, true
}

func (s *Service) auditIdleLock(ctx context.Context, userID string) {
	if fn, k := s.onIdleLock.Load().(func(context.Context, string)); k {
		fn(ctx, userID)
	}
}

// IdleLock revokes the session behind the token on the client's idle verdict
// and records it as an idle lock (ut-docs#3005). The till's own idle timer
// counts from the last real input, but the server's LastSeenAt is also moved
// by a page load's own requests, so after any navigation the server trails
// the client by a moment: resolve's "idle > window" check then said "still
// fresh" and GET /login bounced the till back to "/" every 10 min, forever.
// Signing yourself out never raises privilege, so trusting the client here
// is safe. A missing, unknown or already-revoked token is a no-op.
//
// It reports whether the session is locked now. false = kept, because the
// session's own tender is still running (ut-docs#8740): another window of the
// same browser saw no input, but the till is busy with a customer.
func (s *Service) IdleLock(ctx context.Context, token string) bool {
	if token == "" {
		return true
	}
	hash := hashToken(token)
	if s.tenderRunning(hash) {
		return false
	}
	s.boardOnly.Delete(hash)
	row, ok, err := s.repo.LookupSession(ctx, hash)
	if err != nil || !ok {
		return true
	}
	_ = s.repo.RevokeSession(ctx, hash)
	if fn, k := s.onIdleLock.Load().(func(context.Context, string)); k {
		fn(ctx, row.UserID)
	}
	return true
}

// Logout revokes the session behind the token (lock / sign out).
func (s *Service) Logout(ctx context.Context, token string) {
	if token == "" {
		return
	}
	s.boardOnly.Delete(hashToken(token))
	_ = s.repo.RevokeSession(ctx, hashToken(token))
}

// ChangeOwnPIN lets an operator change their own PIN: current PIN proves
// identity (wrong attempts count against the shared device lockout), the
// new PIN must be valid and unique (login is PIN-only), and all the user's
// sessions are revoked — a changed credential invalidates sessions, so the
// operator signs back in with the new PIN.
func (s *Service) ChangeOwnPIN(ctx context.Context, userID, currentPIN, newPIN string) error {
	return s.ChangeOwnPINVia(ctx, userID, currentPIN, newPIN, nil)
}

// ChangeOwnPINVia is ChangeOwnPIN with the persistence step handed to
// persist (ADR-0115 §1): an additional till verifies the current PIN and
// the new PIN's format/uniqueness locally, exactly as ChangeOwnPIN does,
// then persist writes the new HASH through to the main till (and mirrors
// it locally) instead of the local SetUserPIN. persist's error is returned
// unchanged, and sessions are revoked only after it succeeded. A nil
// persist is the local SetUserPIN.
func (s *Service) ChangeOwnPINVia(ctx context.Context, userID, currentPIN, newPIN string, persist func(ctx context.Context, hash string) error) error {
	local := persist == nil
	if persist == nil {
		persist = func(ctx context.Context, hash string) error { return s.repo.SetUserPIN(ctx, userID, hash) }
	}
	// ut-docs#7417: a local write (this till is the main till) holds the
	// PIN-write lock from the uniqueness check to the write, so a sealed
	// apply from an additional till cannot slip between them. Taken BEFORE
	// the attempt slot so a waiter never holds a lockout slot (review L3).
	// A write through to a main till (persist != nil) never takes it.
	if local {
		unlockWrite, lerr := LockPINWriteCtx(ctx)
		if lerr != nil {
			return lerr
		}
		defer unlockWrite()
	}
	// ut-docs#7600: ONE attempt slot covers the current-PIN check AND the
	// "taken" answer. "That PIN belongs to someone else" is an oracle for
	// other users' PINs, so each such answer counts as a failed guess (a
	// success resets the count, so the page layer also caps changes per day).
	if !s.beginAttempt() {
		return ErrLockedOut
	}
	u, found, err := s.repo.GetUser(ctx, userID)
	verified := err == nil && found && VerifyPIN(currentPIN, u.PinHash)
	if err != nil || !verified {
		s.endAttempt(false)
		if err != nil {
			return err
		}
		return ErrInvalidPIN
	}
	if err := ValidatePINFormat(newPIN); err != nil {
		s.endAttempt(true) // a format error reveals nothing about other PINs
		return err
	}
	owner, taken, err := s.FindUserByPIN(ctx, newPIN)
	if err != nil {
		s.endAttempt(false)
		return err
	}
	if taken && owner.ID != userID {
		s.endAttempt(false)
		return ErrPINTaken
	}
	s.endAttempt(true)
	hash, err := HashPIN(newPIN)
	if err != nil {
		return err
	}
	if err := persist(ctx, hash); err != nil {
		return err
	}
	return s.repo.RevokeUserSessions(ctx, userID)
}

// Can reports whether u's role is granted the given action, per
// role_permissions. This is additive groundwork (#554, split of #520):
// no call site consumes it yet, so it can't yet change any till's
// behavior — the seed data exactly mirrors today's IsManager gate until
// a later card (#555) points real call sites at it.
func (s *Service) Can(ctx context.Context, u User, action string) (bool, error) {
	return s.repo.HasPermission(ctx, u.Role, action)
}

// NeedsFirstBoot reports whether no operator can log in yet, which switches
// /login into the one-time "set admin PIN" flow.
func (s *Service) NeedsFirstBoot(ctx context.Context) (bool, error) {
	users, err := s.repo.ListActiveUsersWithPIN(ctx)
	if err != nil {
		return false, err
	}
	return len(users) == 0, nil
}
