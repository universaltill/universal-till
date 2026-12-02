package signingdevice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"math/big"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// Wizard errors. None carries a PIN or PUK.
var (
	ErrNotAcknowledged = errors.New("signingdevice: the warning was not acknowledged")
	ErrNotNeedsSetup   = errors.New("signingdevice: the card is not waiting for setup")
	ErrOtherShop       = errors.New("signingdevice: the card belongs to another shop")
	ErrSessionBusy     = errors.New("signingdevice: another setup is in progress")
	ErrNoSession       = errors.New("signingdevice: no such setup session (expired or finished)")
	ErrBadPIN          = errors.New("signingdevice: an Admin PIN is 8 digits")
	ErrPINMismatch     = errors.New("signingdevice: the two PIN entries differ")
	ErrSheetShown      = errors.New("signingdevice: the record sheet was already shown")
	ErrSheetNotShown   = errors.New("signingdevice: show the record sheet first")
	ErrConfirmWrong    = errors.New("signingdevice: the digits do not match the record sheet")
	ErrNotConfirmed    = errors.New("signingdevice: confirm the record sheet first")
	ErrWriting         = errors.New("signingdevice: the card is being written; it cannot be cancelled now")
	ErrSelfTestNeeded  = errors.New("signingdevice: a live shop needs a self-test and this card cannot report one")
	ErrSamePIN         = errors.New("signingdevice: the new PIN must differ from the previous one")
)

// DefaultSessionTTL is the idle lifetime of a wizard session.
const DefaultSessionTTL = 10 * time.Minute

// WizardDeps connects the wizard to the till.
type WizardDeps struct {
	Svc *Service
	// SaveCredential persists the TimeAdmin PIN (the only secret kept).
	SaveCredential func(serial string, timeAdminPIN tse.Secret) error
	// MarkConfigured sets fiscal.signing_device_configured.<cc> and records the
	// card's serial (hex) as fiscal.signing_device.serial.
	MarkConfigured func(ctx context.Context, serial string) error
	// SystemOfRecord reports fiscal.system_of_record.
	SystemOfRecord func(ctx context.Context) bool
	// OtherShop reports a serial recorded for another shop on this till.
	OtherShop func(serial string) bool
	// RecordPinStates stores the raw GetPinStates bytes (never interpreted).
	RecordPinStates func(raw [4]byte)
	Guard           *PinGuard
	Audit           func(action string, payload map[string]any)
	Now             func() time.Time
	Rand            io.Reader // default crypto/rand
	TTL             time.Duration
}

// Check is the pre-check result (screen W1).
type Check struct {
	Serial       string
	AlreadySetUp bool // the card is initialised: take the W8 path
}

// Sheet is the record sheet, readable exactly once. The strings are the only
// copy of the PUKs the till ever makes in clear; they live here until the
// caller has rendered them.
type Sheet struct {
	AdminPUK, TimeAdminPUK, TimeAdminPIN, Serial string
	At                                           time.Time
}

// Result is the outcome of a completed run.
type Result struct {
	Serial              string
	SelfTestUnavailable bool
	ClientID            string
	TimeSet             bool
}

type session struct {
	id      string
	owner   string
	touched time.Time
	check   Check

	adminPIN, adminPUK, timeAdminPUK, timeAdminPIN tse.Secret
	pinSet, shown, confirmed, writing              bool
	step                                           string
}

func (s *session) zero() {
	s.adminPIN.Zero()
	s.adminPUK.Zero()
	s.timeAdminPUK.Zero()
	s.timeAdminPIN.Zero()
}

// Wizard is the in-memory setup session (design 2.1/2.2). One session at a
// time. It holds PINs and PUKs as tse.Secret only for the session and zeroes
// them after the card step that uses them, on cancel and on idle expiry.
type Wizard struct {
	d  WizardDeps
	mu sync.Mutex
	s  *session
}

// NewWizard builds a wizard.
func NewWizard(d WizardDeps) *Wizard {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Rand == nil {
		d.Rand = rand.Reader
	}
	if d.TTL <= 0 {
		d.TTL = DefaultSessionTTL
	}
	return &Wizard{d: d}
}

func (w *Wizard) setStep(s *session, v string) {
	w.mu.Lock()
	s.step = v
	w.mu.Unlock()
}

func (w *Wizard) audit(action string, p map[string]any) {
	if w.d.Audit != nil {
		w.d.Audit(action, p)
	}
}

// expireLocked drops an idle session (secrets zeroed).
func (w *Wizard) expireLocked() {
	if w.s != nil && !w.s.writing && w.d.Now().Sub(w.s.touched) > w.d.TTL {
		w.s.zero()
		w.s = nil
	}
}

// Expire applies the idle TTL now, zeroing the secrets of an abandoned session
// without waiting for the next request. The boot wiring calls it on a timer.
func (w *Wizard) Expire() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.expireLocked()
}

func (w *Wizard) get(id string) (*session, error) {
	w.expireLocked()
	if w.s == nil || w.s.id != id {
		return nil, ErrNoSession
	}
	w.s.touched = w.d.Now()
	return w.s, nil
}

// Owner returns the owner bound to the session, "" when none (handlers
// compare it with the auth session id).
func (w *Wizard) Owner(id string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if s, err := w.get(id); err == nil {
		return s.owner
	}
	return ""
}

// Start runs the pre-checks (nothing is written to the card) and opens the
// session bound to owner (the auth session id).
func (w *Wizard) Start(ctx context.Context, owner string, acknowledged bool) (string, Check, error) {
	if !acknowledged {
		return "", Check{}, ErrNotAcknowledged
	}
	w.mu.Lock()
	w.expireLocked()
	if w.s != nil && w.s.owner != owner {
		w.mu.Unlock()
		return "", Check{}, ErrSessionBusy
	}
	if w.s != nil {
		if w.s.writing {
			w.mu.Unlock()
			return "", Check{}, ErrWriting
		}
		w.s.zero()
		w.s = nil
	}
	w.mu.Unlock()

	if st := w.d.Svc.Status().State; st != StateNeedsSetup {
		return "", Check{}, ErrNotNeedsSetup
	}
	var chk Check
	err := w.d.Svc.Maintenance(ctx, "setup", func(ctx context.Context, dev tse.Device) error {
		h, err := dev.Health(ctx)
		if err != nil {
			return err
		}
		chk.AlreadySetUp = h.LifeCycle != tse.LifeCycleNotInitialized
		if ps, err := dev.GetPinStates(ctx); err == nil && w.d.RecordPinStates != nil {
			w.d.RecordPinStates(ps.Raw) // stored raw, never interpreted
		}
		if _, ser, ok := infoOf(dev); ok {
			chk.Serial = hex.EncodeToString(ser)
		}
		return nil
	})
	if err != nil {
		return "", Check{}, err
	}
	if w.d.OtherShop != nil && w.d.OtherShop(chk.Serial) {
		return "", chk, ErrOtherShop
	}
	id, err := randHex(w.d.Rand, 16)
	if err != nil {
		return "", chk, err
	}
	w.mu.Lock()
	// The checks above ran unlocked: another owner may have opened a session
	// meanwhile. It is never dropped (its secrets would stay un-zeroed).
	if w.s != nil {
		if w.s.owner != owner || w.s.writing {
			w.mu.Unlock()
			return "", Check{}, ErrSessionBusy
		}
		w.s.zero()
	}
	w.s = &session{id: id, owner: owner, touched: w.d.Now(), check: chk, step: "check"}
	w.mu.Unlock()
	w.audit("fiscal_device_setup_started", map[string]any{"serial": chk.Serial, "already_set_up": chk.AlreadySetUp})
	return id, chk, nil
}

func randHex(r io.Reader, n int) (string, error) {
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func digits(r io.Reader, n int) (tse.Secret, error) {
	b := make([]byte, n)
	ten := big.NewInt(10)
	for i := range b {
		v, err := rand.Int(r, ten)
		if err != nil {
			return tse.Secret{}, err
		}
		b[i] = byte('0' + v.Int64())
	}
	s := tse.NewSecret(b)
	for i := range b {
		b[i] = 0
	}
	return s, nil
}

func allDigits(b []byte, n int) bool {
	if len(b) != n {
		return false
	}
	for _, c := range b {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// SetAdminPIN takes the owner's Admin PIN twice, then generates both PUKs
// and the TimeAdmin PIN. The inputs are zeroed by the caller's secrets; the
// session keeps its own copy.
func (w *Wizard) SetAdminPIN(id string, pin, repeat tse.Secret) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	s, err := w.get(id)
	if err != nil {
		return err
	}
	if !allDigits(pin.Reveal(), 8) {
		return ErrBadPIN
	}
	if string(pin.Reveal()) != string(repeat.Reveal()) {
		return ErrPINMismatch
	}
	apuk, err := digits(w.d.Rand, 10)
	if err != nil {
		return err
	}
	tpuk, err := digits(w.d.Rand, 10)
	if err != nil {
		return err
	}
	var tpin tse.Secret
	for { // the two PINs must differ
		if tpin, err = digits(w.d.Rand, 8); err != nil {
			return err
		}
		if string(tpin.Reveal()) != string(pin.Reveal()) {
			break
		}
	}
	s.zero()
	s.adminPIN, s.adminPUK, s.timeAdminPUK, s.timeAdminPIN = tse.NewSecret(pin.Reveal()), apuk, tpuk, tpin
	s.pinSet, s.shown, s.confirmed, s.step = true, false, false, "admin_pin"
	return nil
}

// Sheet returns the record sheet exactly once; a second call fails.
func (w *Wizard) Sheet(id string) (Sheet, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s, err := w.get(id)
	if err != nil {
		return Sheet{}, err
	}
	if !s.pinSet {
		return Sheet{}, ErrNoSession
	}
	if s.shown {
		return Sheet{}, ErrSheetShown
	}
	s.shown, s.step = true, "record"
	return Sheet{AdminPUK: string(s.adminPUK.Reveal()), TimeAdminPUK: string(s.timeAdminPUK.Reveal()),
		TimeAdminPIN: string(s.timeAdminPIN.Reveal()), Serial: s.check.Serial, At: w.d.Now()}, nil
}

func last4(b []byte) string {
	if len(b) < 4 {
		return ""
	}
	return string(b[len(b)-4:])
}

// Confirm checks the last four digits of each PUK. Nothing has been written
// to the card yet; a wrong answer writes nothing and changes nothing.
func (w *Wizard) Confirm(id, adminLast4, timeAdminLast4 string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	s, err := w.get(id)
	if err != nil {
		return err
	}
	if !s.shown {
		return ErrSheetNotShown
	}
	if adminLast4 != last4(s.adminPUK.Reveal()) || timeAdminLast4 != last4(s.timeAdminPUK.Reveal()) {
		return ErrConfirmWrong
	}
	s.confirmed, s.step = true, "confirm"
	return nil
}

// Cancel zeroes the secrets and ends the session. Refused once the first
// card write started.
func (w *Wizard) Cancel(id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	s, err := w.get(id)
	if err != nil {
		return err
	}
	if s.writing {
		return ErrWriting
	}
	s.zero()
	w.s = nil
	w.audit("fiscal_device_setup_aborted", map[string]any{"serial": s.check.Serial})
	return nil
}

// Run writes the card (steps 4-9). The sheet must have been shown and
// confirmed, so the owner already holds the PUKs.
func (w *Wizard) Run(ctx context.Context, id string) (Result, error) {
	w.mu.Lock()
	s, err := w.get(id)
	if err != nil {
		w.mu.Unlock()
		return Result{}, err
	}
	if !s.confirmed {
		w.mu.Unlock()
		return Result{}, ErrNotConfirmed
	}
	if s.writing {
		w.mu.Unlock()
		return Result{}, ErrWriting
	}
	s.writing = true
	in := secrets{adminPIN: s.adminPIN, adminPUK: s.adminPUK, timeAdminPUK: s.timeAdminPUK, timeAdminPIN: s.timeAdminPIN}
	w.mu.Unlock()
	res, err := w.execute(ctx, s, in, false, false)
	w.mu.Lock()
	// Success or failure, the secrets are dropped: after a failure the owner
	// resumes from the record sheet by typing what the remaining steps need.
	s.zero()
	if w.s == s {
		w.s = nil
	}
	w.mu.Unlock()
	return res, err
}

// ResumeInput is what the owner types back from the record sheet after an
// interruption (design 2.2 "Resume", and path W8 for an already set-up
// card). PUKs may be empty for a user whose PIN is already set on the card.
type ResumeInput struct {
	AdminPIN, AdminPUK, TimeAdminPUK, TimeAdminPIN tse.Secret
	Sure                                           bool
}

// Resume completes the remaining steps from typed secrets. It probes each
// PIN first, so a step that already happened is skipped.
func (w *Wizard) Resume(ctx context.Context, owner string, in ResumeInput) (Result, error) {
	w.mu.Lock()
	w.expireLocked()
	if w.s != nil && w.s.owner != owner {
		w.mu.Unlock()
		return Result{}, ErrSessionBusy
	}
	s := &session{id: "resume", owner: owner, touched: w.d.Now(), writing: true, step: "resume"}
	w.mu.Unlock()
	res, err := w.execute(ctx, s, secrets{adminPIN: in.AdminPIN, adminPUK: in.AdminPUK,
		timeAdminPUK: in.TimeAdminPUK, timeAdminPIN: in.TimeAdminPIN}, true, in.Sure)
	return res, err
}

type secrets struct {
	adminPIN, adminPUK, timeAdminPUK, timeAdminPIN tse.Secret
}

// execute is steps 4-9. resume=true probes before each step.
func (w *Wizard) execute(ctx context.Context, s *session, in secrets, resume, sure bool) (res Result, err error) {
	defer func() {
		in.adminPUK.Zero()
		in.timeAdminPUK.Zero()
		if err != nil {
			w.audit("fiscal_device_setup_failed", map[string]any{"step": s.step, "kind": string(tse.KindOf(err))})
		}
	}()
	if resume {
		for _, u := range []tse.UserID{tse.UserAdmin, tse.UserTimeAdmin} {
			if gerr := w.d.Guard.Check(u, sure); gerr != nil {
				return res, gerr
			}
		}
	}
	err = w.d.Svc.Maintenance(ctx, "setup", func(ctx context.Context, dev tse.Device) error {
		type user struct {
			id       tse.UserID
			puk, pin tse.Secret
		}
		// A live shop is refused at step 9 when the card cannot report a
		// self-test. Where that is already known, refuse before the first
		// write: setting a PUK cannot be undone.
		if w.d.SystemOfRecord != nil && w.d.SystemOfRecord(ctx) {
			if _, serr := dev.SelfTest(ctx); errors.Is(serr, tse.ErrNotImplemented) {
				return ErrSelfTestNeeded
			}
		}
		users := []user{{tse.UserAdmin, in.adminPUK, in.adminPIN}, {tse.UserTimeAdmin, in.timeAdminPUK, in.timeAdminPIN}}
		// Steps 4 and 5: PUK then first PIN, per user.
		for _, u := range users {
			w.setStep(s, "writing")
			if resume {
				// A PIN that already works means this user is done.
				_, aerr := dev.AuthenticateUser(ctx, u.id, u.pin)
				w.d.Guard.Note(u.id, aerr)
				if aerr == nil {
					_ = dev.LogOut(ctx, u.id)
					continue
				}
			}
			if ierr := dev.InitializePuk(ctx, u.id, u.puk); ierr != nil && !(resume && tse.KindOf(ierr) == tse.KindNotAuthorized) {
				return ierr // a PUK already set is tolerated only when resuming
			}
			if u.puk.IsZero() {
				return &tse.Error{Kind: tse.KindInvalidRequest, Op: "UnblockPin", RemainingTries: -1, Detail: "PUK required"}
			}
			if uerr := dev.UnblockPin(ctx, u.id, u.puk, u.pin); uerr != nil {
				w.d.Guard.Note(u.id, uerr)
				return uerr
			}
		}
		in.adminPUK.Zero()
		in.timeAdminPUK.Zero()

		// Step 6: Initialize (skipped when the card already left not_initialized).
		h, herr := dev.Health(ctx)
		if herr != nil {
			return herr
		}
		if h.LifeCycle == tse.LifeCycleNotInitialized {
			if err := tse.WithAuth(ctx, dev, tse.UserAdmin, in.adminPIN, func() error { return dev.Initialize(ctx) }); err != nil {
				w.d.Guard.Note(tse.UserAdmin, err)
				return err
			}
		}
		// Step 7: set the time as TimeAdmin.
		w.setStep(s, "time")
		if err := tse.WithAuth(ctx, dev, tse.UserTimeAdmin, in.timeAdminPIN, func() error { return dev.UpdateTime(ctx, w.d.Now()) }); err != nil {
			w.d.Guard.Note(tse.UserTimeAdmin, err)
			return err
		}
		// Step 8: register this till as a client.
		w.setStep(s, "client")
		clients, err := dev.GetRegisteredClients(ctx)
		if err != nil {
			return err
		}
		have := false
		for _, c := range clients {
			have = have || c == w.d.Svc.deps.ClientID
		}
		if !have {
			if err := tse.WithAuth(ctx, dev, tse.UserAdmin, in.adminPIN, func() error { return dev.RegisterClient(ctx, w.d.Svc.deps.ClientID) }); err != nil {
				w.d.Guard.Note(tse.UserAdmin, err)
				return err
			}
		}
		in.adminPIN.Zero()

		// Step 9: verify.
		w.setStep(s, "verify")
		st, serr := dev.SelfTest(ctx)
		switch {
		case serr == nil && (!st.Completed || st.ErrorsFound):
			return &tse.Error{Kind: tse.KindSelfTestFailed, Op: "SelfTest", RemainingTries: -1}
		case serr != nil && errors.Is(serr, tse.ErrNotImplemented):
			res.SelfTestUnavailable = true
		case serr != nil:
			return serr
		}
		h, herr = dev.Health(ctx)
		if herr != nil {
			return herr
		}
		if h.LifeCycle != tse.LifeCycleActive {
			return &tse.Error{Kind: tse.KindNotInitialized, Op: "verify", RemainingTries: -1}
		}
		if _, ser, ok := infoOf(dev); ok {
			res.Serial = hex.EncodeToString(ser)
		}
		res.ClientID, res.TimeSet = w.d.Svc.deps.ClientID, true
		return nil
	})
	if err != nil {
		return res, err
	}
	// Real sales are never opened on an unverified self-test.
	if res.SelfTestUnavailable && w.d.SystemOfRecord != nil && w.d.SystemOfRecord(ctx) {
		in.timeAdminPIN.Zero()
		return res, ErrSelfTestNeeded
	}
	if w.d.SaveCredential != nil {
		if err := w.d.SaveCredential(res.Serial, in.timeAdminPIN); err != nil {
			in.timeAdminPIN.Zero()
			return res, err
		}
	}
	in.timeAdminPIN.Zero()
	if w.d.MarkConfigured != nil {
		if err := w.d.MarkConfigured(ctx, res.Serial); err != nil {
			return res, err
		}
	}
	w.d.Svc.Reload(ctx)
	w.setStep(s, "done")
	w.audit("fiscal_device_setup_completed", map[string]any{"serial": res.Serial, "client_id": res.ClientID, "self_test_unavailable": res.SelfTestUnavailable})
	return res, nil
}

// Unblock sets a new PIN with the PUK (screen U1). The new PIN is entered
// twice and must differ from the previous one. A TimeAdmin unblock persists
// the new TimeAdmin PIN so the clock keeps syncing.
func (w *Wizard) Unblock(ctx context.Context, user tse.UserID, puk, newPIN, repeat tse.Secret, sure bool) error {
	defer puk.Zero()
	if !allDigits(newPIN.Reveal(), 8) {
		return ErrBadPIN
	}
	if string(newPIN.Reveal()) != string(repeat.Reveal()) {
		return ErrPINMismatch
	}
	if err := w.d.Guard.Check(user, sure); err != nil {
		return err
	}
	if user == tse.UserTimeAdmin && w.d.Svc.deps.TimeAdminPIN != nil {
		if old, ok := w.d.Svc.deps.TimeAdminPIN(); ok && string(old.Reveal()) == string(newPIN.Reveal()) {
			return ErrSamePIN
		}
	}
	err := w.d.Svc.Maintenance(ctx, "unblock", func(ctx context.Context, dev tse.Device) error {
		return dev.UnblockPin(ctx, user, puk, newPIN)
	})
	if err != nil {
		w.d.Guard.Note(user, err)
		var te *tse.Error
		if errors.As(err, &te) && te.Kind == tse.KindDeviceError && te.Code == 4 {
			return ErrSamePIN // card-reported "same as previous" (simulator code; real code UNVERIFIED)
		}
		return err
	}
	w.d.Guard.Note(user, nil)
	if user == tse.UserTimeAdmin && w.d.SaveCredential != nil {
		// The serial of the card just written, not the cached status (empty
		// until the first healthy poll): the credential is bound to it.
		serial := w.d.Svc.Status().Serial
		if _, ser, ok := infoOf(w.d.Svc.deps.Dev); ok && len(ser) > 0 {
			serial = hex.EncodeToString(ser)
		}
		if err := w.d.SaveCredential(serial, newPIN); err != nil {
			return err
		}
	}
	w.d.Svc.Reload(ctx)
	w.audit("fiscal_device_pin_unblocked", map[string]any{"user": string(user)})
	return nil
}
