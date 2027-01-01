package signingdevice

import (
	"context"
	"encoding/hex"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
	"github.com/universaltill/universal-till/internal/logging"
)

// BlockerExportRunning is the i18n key the pre-tender gate shows while a
// maintenance action (export) holds the card.
const BlockerExportRunning = "fiscal.device.blocked.export_running"

// ExportStaleAfter is how old the last export may be before the status page
// warns (proposal; the daily export is the vendor's advice, ADR-0229 D5).
const ExportStaleAfter = 48 * time.Hour

// Deps are the service's connections to the rest of the till. Every func is
// optional except Dev, Locator and ClientID.
type Deps struct {
	Dev      tse.Device
	Locator  VolumeLocator
	ClientID string
	// WantVolume is the persisted volume id ("" = none chosen).
	WantVolume func() string
	// TimeAdminPIN reads the persisted TimeAdmin PIN (never the PUK/Admin PIN).
	TimeAdminPIN func() (tse.Secret, bool)
	// CredentialSerial is the card serial (hex) the stored TimeAdmin PIN was
	// saved for; "" = unknown. The stored PIN is never sent to another card.
	CredentialSerial func() string
	// TimeAdminRefused / SetTimeAdminRefused persist "the card refused the
	// stored TimeAdmin PIN" across restarts (ADR-0229 D4 rule 5). The wiring
	// clears it when a new TimeAdmin credential is saved. Optional.
	TimeAdminRefused    func() bool
	SetTimeAdminRefused func()
	// Guard counts wrong TimeAdmin PINs of the unattended clock sync. Optional.
	Guard *PinGuard
	// Configured reports fiscal.signing_device_configured.<cc>.
	Configured func() bool
	// Enabled reports provider == hardware_tse and the flag, per call.
	Enabled func(ctx context.Context) bool
	// SetFailing / ClearFailing write fiscal.signing_device_failing_since.<cc>
	// and are called only on a transition (design D-7).
	SetFailing   func(since time.Time)
	ClearFailing func()
	// OnState is told about every state change (audit).
	OnState func(from, to State)
	// LastExport is the time of the last verified export (zero = never).
	LastExport func() time.Time

	Now          func() time.Time
	PollInterval time.Duration
	// LockPath is the process lock file (layer 1). Empty = no lock (tests).
	LockPath string
}

// Service is the one owner of the signing device in this process (design 1.1).
type Service struct {
	mu       sync.Mutex // guards the fields below
	deps     Deps
	started  bool
	permHint bool // next setState records a macOS permission hint
	prov     *tse.DeviceProvider
	sync     *tse.TimeSync
	st       Status
	opened   bool
	failing  bool
	lastSync time.Time
	lock     *fileLock
	pick     bool
	// sticky is a card-reported state the cheap poll cannot see (a refused
	// sign with an expired certificate); it holds until the card is re-opened
	// or Reload runs.
	sticky     State
	stickyKind tse.Kind
	// pinRefused: the card answered "wrong PIN" to the stored TimeAdmin PIN.
	// No unattended login is tried again until Reload (a person acted).
	pinRefused bool

	sem    chan struct{}
	maint  atomic.Bool
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New returns an unstarted service (state off).
func New() *Service {
	return &Service{sem: make(chan struct{}, 1), st: Status{State: StateOff}}
}

var (
	defMu sync.RWMutex
	def   = New()
)

// Default is the process-wide service the device_call host function uses.
func Default() *Service {
	defMu.RLock()
	defer defMu.RUnlock()
	return def
}

// SetDefault replaces the process-wide service (boot wiring and tests).
func SetDefault(s *Service) {
	defMu.Lock()
	def = s
	defMu.Unlock()
}

func (s *Service) now() time.Time {
	if s.deps.Now != nil {
		return s.deps.Now()
	}
	return time.Now()
}

// Start opens the card (once, at boot) and begins the poll. A service whose
// registry is empty or whose Deps lack a device stays off.
func (s *Service) Start(ctx context.Context, d Deps) error {
	if d.Dev == nil || d.Locator == nil || d.ClientID == "" {
		return errors.New("signingdevice: Start needs a device, a locator and a client id")
	}
	if d.PollInterval <= 0 {
		d.PollInterval = DefaultPollInterval
	}
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("signingdevice: already started")
	}
	s.deps, s.started = d, true
	s.st = Status{State: StateNoCard, ClientID: d.ClientID}
	s.rebuildLocked()
	s.mu.Unlock()

	if d.LockPath != "" {
		if l, err := acquireFileLock(d.LockPath); err != nil {
			s.setState(StateInUse, "", nil)
		} else {
			s.lock = l
		}
	}
	rctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.Refresh(rctx)
	s.wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("signingdevice.poll")
		defer s.wg.Done()
		t := time.NewTicker(d.PollInterval)
		defer t.Stop()
		for {
			select {
			case <-rctx.Done():
				return
			case <-t.C:
				// A panic in one poll must not end the loop for good.
				func() {
					defer logging.RecoverAndLog("signingdevice.refresh")
					s.Refresh(rctx)
				}()
			}
		}
	}()
	return nil
}

// Stop ends the poll, closes the card and releases the process lock.
func (s *Service) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()
	// Wait for an in-flight sale op, poll or maintenance: the card and the
	// process lock are not pulled from under it.
	s.sem <- struct{}{}
	defer s.release()
	s.closeHeld()
}

// closeHeld is the part of Stop that runs while it holds the card.
func (s *Service) closeHeld() {
	s.mu.Lock()
	dev, was := s.deps.Dev, s.opened
	s.opened, s.started = false, false
	s.st.State = StateOff
	s.mu.Unlock()
	if was && dev != nil {
		_ = dev.Close()
	}
	if s.lock != nil {
		s.lock.release()
		s.lock = nil
	}
}

// storedTimeAdminPIN is the persisted TimeAdmin PIN when it may be sent to the
// card now: it was saved for this card (or for no recorded serial) and the
// card has not refused it. ok=false means "ask a person", never "try anyway":
// three wrong PINs block the PIN (ADR-0229 Decision 4 rule 5).
func (s *Service) storedTimeAdminPIN() (pin tse.Secret, ok bool) {
	if s.deps.TimeAdminPIN == nil {
		return tse.Secret{}, false
	}
	s.mu.Lock()
	refused := s.pinRefused
	s.mu.Unlock()
	if refused || (s.deps.TimeAdminRefused != nil && s.deps.TimeAdminRefused()) || s.foreignCard() {
		return tse.Secret{}, false
	}
	pin, ok = s.deps.TimeAdminPIN()
	return pin, ok && !pin.IsZero()
}

// foreignCard reports that the stored credential names another card.
func (s *Service) foreignCard() bool {
	if s.deps.CredentialSerial == nil {
		return false
	}
	want := s.deps.CredentialSerial()
	_, ser, ok := infoOf(s.deps.Dev)
	return want != "" && ok && len(ser) > 0 && want != hex.EncodeToString(ser)
}

// wrongPIN: the card refused a login and reported the tries left. A
// not_authenticated answer to a later command (an expired session) carries no
// tries (-1) and is not a wrong PIN.
func wrongPIN(err error) bool {
	var e *tse.Error
	return errors.As(err, &e) && e.Kind == tse.KindNotAuthenticated && e.RemainingTries >= 0
}

// noteTimeAdminAuth records the outcome of an unattended TimeAdmin login.
func (s *Service) noteTimeAdminAuth(err error) {
	s.deps.Guard.Note(tse.UserTimeAdmin, err)
	if !wrongPIN(err) {
		return
	}
	s.mu.Lock()
	s.pinRefused = true
	s.mu.Unlock()
	if s.deps.SetTimeAdminRefused != nil {
		s.deps.SetTimeAdminRefused()
	}
}

// rebuildLocked rebuilds the provider and time sync from the current Deps.
func (s *Service) rebuildLocked() {
	var pin tse.Secret
	if s.deps.TimeAdminPIN != nil {
		if p, ok := s.deps.TimeAdminPIN(); ok {
			pin = p
		}
	}
	s.sync = nil
	if !pin.IsZero() {
		s.sync = tse.NewTimeSync(s.deps.Dev, tse.TimeSyncOptions{TimeAdminPIN: pin, Now: s.now})
	}
	s.prov = tse.NewDeviceProvider(s.deps.Dev, s.deps.ClientID, s.sync)
}

// Status is the cached snapshot (no I/O).
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	st.Warnings = append([]Warning(nil), st.Warnings...)
	if s.maint.Load() {
		st.State = StateExportRunning
	}
	return st
}

// Blocker is non-empty while a maintenance action holds the card.
func (s *Service) Blocker() string {
	if s.maint.Load() {
		return BlockerExportRunning
	}
	return ""
}

// Enabled is the per-call gate: the service is running and the shop's
// provider is the hardware one.
func (s *Service) Enabled(ctx context.Context) bool {
	s.mu.Lock()
	ok, f := s.started, s.deps.Enabled
	s.mu.Unlock()
	return ok && f != nil && f(ctx)
}

// Picker reports that more than one card volume was found and none is chosen.
func (s *Service) PickNeeded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pick
}

// setState records a state and warnings, handling the failing transition.
func (s *Service) setState(to State, kind tse.Kind, warns []Warning) {
	s.mu.Lock()
	from := s.st.State
	s.st.State, s.st.Warnings, s.st.Kind = to, warns, kind
	s.st.MacPermission, s.permHint = s.permHint, false
	s.st.CheckedAt = s.now()
	failing := to.Failing()
	configured := s.deps.Configured != nil && s.deps.Configured()
	wasFailing := s.failing
	var set, clear bool
	switch {
	case failing && configured && !wasFailing:
		s.failing, set = true, true
	case !failing && wasFailing && to != StateExportRunning:
		s.failing, clear = false, true
	}
	d := s.deps
	now := s.now()
	s.mu.Unlock()
	if set && d.SetFailing != nil {
		d.SetFailing(now)
	}
	if clear && d.ClearFailing != nil {
		d.ClearFailing()
	}
	if from != to && d.OnState != nil {
		d.OnState(from, to)
	}
}

// noteError turns a failed card call into a state (event-driven update).
func (s *Service) noteError(err error) (dropped bool) {
	k := tse.KindOf(err)
	st, ok := StateOfKind(k)
	if !ok {
		return false
	}
	switch k {
	case tse.KindDeviceNotFound, tse.KindDisconnected, tse.KindTransportFailure, tse.KindIOBlocked, tse.KindNoStartup:
		s.dropCard()
		dropped = true
	}
	s.mu.Lock()
	warns := s.st.Warnings
	switch k {
	case tse.KindCertificateExpired, tse.KindSelfTestFailed, tse.KindCountersExhausted:
		s.sticky, s.stickyKind = st, k
	}
	s.mu.Unlock()
	s.setState(st, k, warns)
	return dropped
}

// dropCard closes the device so the next poll re-locates and re-opens.
func (s *Service) dropCard() {
	s.mu.Lock()
	was, dev := s.opened, s.deps.Dev
	s.opened = false
	s.mu.Unlock()
	if was {
		_ = dev.Close()
	}
}

func (s *Service) tryAcquire() bool {
	if s.maint.Load() {
		return false
	}
	select {
	case s.sem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *Service) release() { <-s.sem }

// isStarted is asked again by everyone who got the card: Stop clears it while
// holding the card, so a true answer stays true until the card is released.
func (s *Service) isStarted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

// Refresh runs one poll now (skipped silently while a sale op or maintenance
// holds the card). The poll is the only place that opens the card.
func (s *Service) Refresh(ctx context.Context) {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if !s.tryAcquire() {
		return
	}
	defer s.release()
	s.refreshLocked(ctx)
}

func (s *Service) refreshLocked(ctx context.Context) {
	// Stop may have run between the caller's check and its turn on the card.
	if !s.isStarted() {
		return
	}
	if s.lock == nil && s.deps.LockPath != "" {
		l, err := acquireFileLock(s.deps.LockPath)
		if err != nil {
			s.setState(StateInUse, tse.KindBusy, nil)
			return
		}
		s.lock = l
	}
	s.mu.Lock()
	opened := s.opened
	s.mu.Unlock()
	if !opened {
		if !s.tryOpen(ctx) {
			return
		}
	}
	if dropped := s.poll(ctx); dropped {
		// A card that lost its session (power cycle, re-plug) is re-opened
		// once right away; the driver honours the close-to-open gap itself.
		if s.tryOpen(ctx) {
			s.poll(ctx)
		}
	}
}

// macPermissionDenied: EPERM from the volume or the open on macOS means the
// Removable Volumes consent is missing; the errno survives in tse.Error.Err.
var macPermissionDenied = func(err error) bool {
	return runtime.GOOS == "darwin" && errors.Is(err, syscall.EPERM)
}

func (s *Service) tryOpen(ctx context.Context) bool {
	want := ""
	if s.deps.WantVolume != nil {
		want = s.deps.WantVolume()
	}
	vol, err := s.deps.Locator.Locate(ctx, want)
	s.mu.Lock()
	s.pick = false
	s.mu.Unlock()
	if err != nil {
		if errors.Is(err, ErrAmbiguousVolume) {
			s.mu.Lock()
			s.pick = true
			s.mu.Unlock()
			s.setState(StateNoCard, tse.KindDeviceNotFound, nil)
			return false
		}
		k := tse.KindOf(err)
		if k == "" {
			k = tse.KindDeviceNotFound
		}
		s.mu.Lock()
		s.permHint = macPermissionDenied(err)
		s.mu.Unlock()
		st, _ := StateOfKind(k)
		if st == "" {
			st = StateNoCard
		}
		if st == StateNoCard && s.Status().State == StateCardRemoved {
			st = StateCardRemoved // still the pulled card, not a never-found one
		}
		s.setState(st, k, nil)
		return false
	}
	if err := s.deps.Dev.Open(ctx, vol.Path); err != nil {
		k := tse.KindOf(err)
		s.mu.Lock()
		s.permHint = macPermissionDenied(err)
		s.mu.Unlock()
		switch k {
		case tse.KindBusy:
			s.setState(StateInUse, k, nil)
		default:
			if st, ok := StateOfKind(k); ok {
				s.setState(st, k, nil)
			} else {
				s.setState(StateNoCard, k, nil)
			}
		}
		return false
	}
	s.mu.Lock()
	s.opened = true
	s.sticky = ""
	s.lastSync = time.Time{}
	s.rebuildLocked()
	s.mu.Unlock()
	return true
}

// poll reads the card and sets the state. Caller holds the semaphore.
func (s *Service) poll(ctx context.Context) (dropped bool) {
	dev := s.deps.Dev
	s.mu.Lock()
	prov, sticky, stickyKind := s.prov, s.sticky, s.stickyKind
	s.mu.Unlock()
	h, err := prov.Status(ctx)
	if err != nil {
		return s.noteError(err)
	}
	var warns []Warning
	if sticky != "" {
		s.setState(sticky, stickyKind, nil)
		return false
	}
	switch h.LifeCycle {
	case tse.LifeCycleNotInitialized:
		s.setState(StateNeedsSetup, tse.KindNotInitialized, nil)
		return false
	case tse.LifeCycleDisabled, tse.LifeCycleDeactivated:
		s.setState(StateLoggingLocked, tse.KindDisabled, nil)
		return false
	case tse.LifeCycleUnavailable:
		s.setState(StateCardRemoved, tse.KindDisconnected, nil)
		return false
	}
	configured := s.deps.Configured != nil && s.deps.Configured()
	// A card that is initialised but not yet configured by this till's wizard
	// is still being set up.
	if !configured {
		s.setState(StateNeedsSetup, tse.KindNeedsPinSetup, nil)
		return false
	}
	// Clock: sync after every open and every DefaultTimeSyncInterval.
	s.mu.Lock()
	sy, last := s.sync, s.lastSync
	s.mu.Unlock()
	if sy == nil || s.foreignCard() {
		// No stored TimeAdmin PIN, or it belongs to another card: the wizard's
		// "already set up" path adopts this one. The stored PIN is not tried.
		s.setState(StateNeedsSetup, tse.KindNeedsPinSetup, nil)
		return false
	}
	if _, ok := s.storedTimeAdminPIN(); !ok {
		// The card refused the stored TimeAdmin PIN. Trying it again on every
		// poll would block the PIN within three polls; a person must act.
		s.setState(StatePinLocked, tse.KindNotAuthenticated, nil)
		return false
	}
	if last.IsZero() || s.now().Sub(last) >= tse.DefaultTimeSyncInterval || h.LifeCycle == tse.LifeCycleNoTime {
		err := prov.SyncTime(ctx)
		s.noteTimeAdminAuth(err)
		if wrongPIN(err) {
			s.setState(StatePinLocked, tse.KindNotAuthenticated, nil)
			return false
		}
		if err != nil {
			// A transient failure leaves the previous state; retry next tick.
			return s.noteError(err)
		}
		s.mu.Lock()
		s.lastSync = s.now()
		s.st.LastTimeSync = s.lastSync
		s.mu.Unlock()
	}
	// Client registered?
	clients, err := dev.GetRegisteredClients(ctx)
	if err != nil {
		return s.noteError(err)
	}
	found := false
	for _, c := range clients {
		if c == s.deps.ClientID {
			found = true
		}
	}
	if !found {
		s.setState(StateNeedsSetup, tse.KindClientNotRegistered, nil)
		return false
	}
	// Storage.
	stg, err := dev.GetStorage(ctx)
	if err != nil {
		return s.noteError(err)
	}
	s.mu.Lock()
	s.st.StorageTotal, s.st.StorageAvail = stg.Total, stg.Available
	s.mu.Unlock()
	if stg.Total > 0 && stg.Available == 0 {
		s.setState(StateFull, tse.KindStorageFull, nil)
		return false
	}
	if stg.Total > 0 && stg.Available*100/stg.Total < NearlyFullFraction {
		warns = append(warns, WarnNearlyFull)
	}
	// Certificate end (date encoding on a real card is UNVERIFIED: a
	// not_implemented answer is ignored, never guessed).
	if end, err := dev.GetEndOfUsageDate(ctx); err == nil && !end.IsZero() {
		s.mu.Lock()
		s.st.CertEnd = end
		s.mu.Unlock()
		switch {
		case !s.now().Before(end):
			s.setState(StateCertExpired, tse.KindCertificateExpired, nil)
			return false
		case end.Sub(s.now()) < CertExpiringWindow:
			warns = append(warns, WarnCertExpiring)
		}
	}
	if s.deps.LastExport != nil {
		if le := s.deps.LastExport(); le.IsZero() || s.now().Sub(le) > ExportStaleAfter {
			warns = append(warns, WarnExportStale)
		}
	}
	caps := prov.Capabilities()
	s.mu.Lock()
	if _, ser, ok := infoOf(dev); ok {
		s.st.Serial = hex.EncodeToString(ser)
	}
	s.st.CanSignOffline, s.st.SupportsUpdate = caps.CanSignOffline.Effective(), caps.SupportsUpdate.Effective()
	if !caps.CanSignOffline.Effective() {
		warns = append(warns, WarnOfflineUnconfirmed)
	}
	s.mu.Unlock()
	s.setState(StateReady, "", warns)
	return false
}

// infoOf reads a driver's version and serial when it offers them.
func infoOf(d tse.Device) (string, []byte, bool) {
	if i, ok := d.(interface{ Info() (string, []byte) }); ok {
		v, s := i.Info()
		return v, s, true
	}
	return "", nil, false
}

// Reload rebuilds the provider and time sync (after the wizard stored the
// TimeAdmin PIN) and polls at once.
func (s *Service) Reload(ctx context.Context) {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	s.rebuildLocked()
	s.lastSync = time.Time{}
	s.sticky = ""
	s.pinRefused = false
	s.mu.Unlock()
	s.Refresh(ctx)
}

// Maintenance runs fn with exclusive use of the device. Whatever the reason
// (export, setup, unblock, counters: the name is for the reader), the state
// reads export_running and the pre-tender Blocker is set while it runs. Sale
// ops arriving meanwhile answer not_ready/busy at once. fn must not call back
// into the Service.
func (s *Service) Maintenance(ctx context.Context, _ string, fn func(context.Context, tse.Device) error) error {
	s.mu.Lock()
	ok, opened := s.started, s.opened
	s.mu.Unlock()
	if !ok {
		return &tse.Error{Kind: tse.KindDeviceNotFound, Op: "maintenance", RemainingTries: -1}
	}
	if !opened {
		// Let the wizard reach a card that is plugged in but not yet opened.
		if !s.tryAcquire() {
			return &tse.Error{Kind: tse.KindBusy, Op: "maintenance", RemainingTries: -1}
		}
		s.refreshLocked(ctx)
		s.release()
		s.mu.Lock()
		opened = s.opened
		s.mu.Unlock()
		if !opened {
			return &tse.Error{Kind: tse.KindDeviceNotFound, Op: "maintenance", RemainingTries: -1}
		}
	}
	if !s.maint.CompareAndSwap(false, true) {
		return &tse.Error{Kind: tse.KindBusy, Op: "maintenance", RemainingTries: -1}
	}
	defer s.maint.Store(false)
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer s.release()
	if !s.isStarted() {
		return &tse.Error{Kind: tse.KindDeviceNotFound, Op: "maintenance", RemainingTries: -1}
	}
	err := fn(ctx, s.deps.Dev)
	// A blocked PIN met by an admin action is not by itself a card that
	// cannot sign (the Admin PIN is not needed for a sale): the poll decides
	// pin_locked from the TimeAdmin login it needs.
	if err != nil && tse.KindOf(err) != tse.KindPinBlocked {
		s.noteError(err)
	}
	return err
}

// Counters are the card's transaction counter and highest signature counter.
type Counters struct {
	Tx, SignatureMax uint64
	OpenTransactions []uint64
}

// Counters reads them inside Maintenance (core-only, never on the seam). An
// error means the card cannot be read now.
func (s *Service) Counters(ctx context.Context) (Counters, error) {
	var c Counters
	err := s.Maintenance(ctx, "counters", func(ctx context.Context, dev tse.Device) error {
		var err error
		if c.Tx, err = dev.GetCurrentTransactionCounter(ctx); err != nil {
			return err
		}
		sc, err := dev.GetCurrentLoggingSignatureCounters(ctx)
		if err != nil {
			return err
		}
		c.SignatureMax = sc.Max
		c.OpenTransactions, err = dev.GetOpenTransactions(ctx)
		return err
	})
	return c, err
}
