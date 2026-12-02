//go:build tsecryptovision

package cryptovision

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// Defaults. MinCallGap is inside the vendor's 500 to 1000 ms close-to-open
// window.
const (
	DefaultMinCallGap   = 750 * time.Millisecond
	DefaultTimeout      = 15 * time.Second
	DefaultPollInterval = 5 * time.Millisecond
	ioFileName          = "TSE-IO.bin"
)

// Config configures a Driver. The zero value is usable on a desktop or Pi.
type Config struct {
	IOMode IOMode
	// IOSize and MaxResult are the Android 11+ knobs of the vendor docs
	// (ioSize 7680, maxresult 4096). MaxResult is sent in the full Start
	// encoding. IOSize is passed to the opener; it is valid only in create
	// mode (0, 8192 or 7680 are accepted, anything else is refused at Open).
	IOSize    int
	MaxResult uint16
	// SkipIntegrityCheck sends integrityCheck=0 (v2.1 firmware). Setting
	// MaxResult or this selects the full Start encoding.
	SkipIntegrityCheck bool
	// AllowDisable permits DisableSecureElement (irreversible). Never set it
	// from a production UI.
	AllowDisable bool

	MinCallGap   time.Duration
	Timeout      time.Duration
	PollInterval time.Duration

	// Injection points for tests and the simulator.
	Opener BlockOpener
	Token  func() [4]byte
	Now    func() time.Time
	Sleep  func(ctx context.Context, d time.Duration) error
}

func (c *Config) defaults() {
	if c.MinCallGap <= 0 {
		c.MinCallGap = DefaultMinCallGap
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultTimeout
	}
	if c.PollInterval <= 0 {
		c.PollInterval = DefaultPollInterval
	}
	if c.Opener == nil {
		c.Opener = openFile
	}
	if c.Token == nil {
		c.Token = randomToken
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Sleep == nil {
		c.Sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
	}
}

// owners keeps one Driver per card path in this process: the card has one
// outstanding command block and forbids concurrent access.
//
// closedAts remembers, per card path, when the file was last closed, so the
// vendor's close-to-open gap holds for a NEW Driver on the same card too (an
// in-process restart builds one). One entry per card path ever used.
var (
	ownersMu  sync.Mutex
	owners    = map[string]*Driver{}
	closedAts = map[string]time.Time{}
)

// markClosed records the close time of the card this driver owns.
func (d *Driver) markClosed() {
	if d.owned == "" {
		return
	}
	ownersMu.Lock()
	closedAts[d.owned] = d.cfg.Now()
	ownersMu.Unlock()
}

func closedAtOf(file string) time.Time {
	ownersMu.Lock()
	defer ownersMu.Unlock()
	return closedAts[file]
}

// Driver implements tse.Device. All methods serialise on one mutex; there is
// exactly one owner of the card per path.
type Driver struct {
	cfg Config

	mu      sync.Mutex
	io      BlockIO
	readBuf []byte
	owned   string
	broken  *tse.Error
	version string
	serial  []byte
}

var _ tse.Device = (*Driver)(nil)

// New returns a closed Driver.
func New(cfg Config) *Driver {
	cfg.defaults()
	return &Driver{cfg: cfg, readBuf: make([]byte, BlockSize)}
}

// Capabilities reports the vendor-documented values. Everything not proven on
// a real card carries Verified=false and is treated as false by anything shown
// to a user (ADR-0226 Decision 3).
func (d *Driver) Capabilities() tse.Capabilities {
	return tse.Capabilities{
		CanSignOffline:       tse.Flag{Value: true},
		NeedsInternet:        tse.Flag{Value: false},
		SettableClock:        tse.Flag{Value: true},
		ExplicitPhases:       tse.Flag{Value: true},
		SupportsUpdate:       tse.Flag{Value: true}, // variant "signed"
		DeleteAfterExport:    tse.Flag{Value: true},
		NeedsExclusiveAccess: tse.Flag{Value: true},
		RemovableMedia:       tse.Flag{Value: true},
		MaxClients:           128,
		MaxOpenTransactions:  320,
		ExportFormats:        []string{"TR-03151-TAR"},
		MinCallGap:           d.cfg.MinCallGap,
		AuthTimeout:          map[tse.UserID]time.Duration{tse.UserTimeAdmin: 2 * time.Second, tse.UserAdmin: 10 * time.Minute},
		AuthTimeoutVerified:  false,
	}
}

// fail marks the driver broken for fail-closed kinds so the next call is
// refused until Open succeeds again.
func (d *Driver) fail(e *tse.Error) *tse.Error {
	switch e.Kind {
	case tse.KindDisconnected, tse.KindTransportFailure, tse.KindIOBlocked, tse.KindDeviceNotFound:
		d.broken = e
	}
	return e
}

// NotifyCardRemoved is the Kotlin shell's card_removed event (ADR-0229
// Decision 3): the file is closed at once and the next call fails with
// `disconnected` until Open succeeds.
func (d *Driver) NotifyCardRemoved() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.io != nil {
		_ = d.io.Close()
		d.io = nil
		d.markClosed()
	}
	d.release()
	d.broken = &tse.Error{Kind: tse.KindDisconnected, Op: "card_removed", RemainingTries: -1, Detail: "card removed"}
}

func (d *Driver) release() {
	if d.owned == "" {
		return
	}
	ownersMu.Lock()
	if owners[d.owned] == d {
		delete(owners, d.owned)
	}
	ownersMu.Unlock()
	d.owned = ""
}

func cardFile(path string) string {
	if filepath.Base(path) == ioFileName {
		return path
	}
	return filepath.Join(path, ioFileName)
}

// Open claims the card, enforces the close-to-open gap, opens TSE-IO.bin,
// clears it, wakes the card (suspend disable) and sends Start. The first
// exchange decides whether this is a TSE at all (device_not_found).
func (d *Driver) Open(ctx context.Context, path string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	const op = "Open"
	if d.io != nil {
		return &tse.Error{Kind: tse.KindInvalidRequest, Op: op, RemainingTries: -1, Detail: "already open"}
	}
	switch d.cfg.IOSize {
	case 0, BlockSize:
	case 7680:
		if d.cfg.IOMode != IOCreate {
			return tse.NotImplemented(op, "ioSize 7680 is only valid in create mode")
		}
	default:
		return tse.NotImplemented(op, "unsupported ioSize (only 0, 8192, or 7680 in create mode)")
	}
	file := cardFile(path)

	ownersMu.Lock()
	if o, ok := owners[file]; ok && o != d {
		ownersMu.Unlock()
		return &tse.Error{Kind: tse.KindBusy, Op: op, RemainingTries: -1, Detail: "another driver in this process owns this card"}
	}
	owners[file] = d
	ownersMu.Unlock()
	d.owned = file
	fail := func(err error) error { d.release(); return err }

	if closed := closedAtOf(file); !closed.IsZero() {
		if wait := closed.Add(d.cfg.MinCallGap).Sub(d.cfg.Now()); wait > 0 {
			if err := d.cfg.Sleep(ctx, wait); err != nil {
				return fail(&tse.Error{Kind: tse.KindTimeout, Op: op, RemainingTries: -1, Err: err})
			}
		}
	}
	f, err := d.cfg.Opener(file, FileConfig{Mode: d.cfg.IOMode, IOSize: d.cfg.IOSize})
	if err != nil {
		e := classifyIO(op, err)
		if e.Kind == tse.KindDisconnected {
			e.Kind = tse.KindDeviceNotFound // no volume / no TSE-IO.bin
		}
		d.broken = e
		return fail(e)
	}
	d.io, d.broken = f, nil
	// Known non-magic content, so a stale block is never mistaken for an
	// answer (vendor: "overwrite the entire 8 KiB").
	if err := d.io.WriteBlock(make([]byte, BlockSize)); err != nil {
		_ = d.io.Close()
		d.io = nil
		d.markClosed()
		return fail(d.fail(classifyIO(op, err)))
	}
	abort := func(err error) error {
		_ = d.io.Close()
		d.io = nil
		d.markClosed()
		return fail(err)
	}
	if _, err := d.exchange(ctx, op, modeSuspendDisable, []byte{0, 0}, true); err != nil {
		return abort(err)
	}
	start := cmdStartAlt()
	if d.cfg.MaxResult != 0 || d.cfg.SkipIntegrityCheck {
		mr := d.cfg.MaxResult
		if mr == 0 {
			mr = BlockSize
		}
		start = cmdStartFull(mr, !d.cfg.SkipIntegrityCheck)
	}
	res, err := d.callLocked(ctx, op, start)
	if err != nil {
		return abort(err)
	}
	if items, perr := parseTLVs(res); perr == nil && expect(items, op, tString, tByteArray) == nil {
		d.version, d.serial = string(items[0].data), append([]byte(nil), items[1].data...)
	}
	return nil
}

// Info returns the Start response (firmware version string and the TSE unique
// id) of the current session.
func (d *Driver) Info() (version string, serial []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.version, append([]byte(nil), d.serial...)
}

// Close shuts the TSE down (Shutdown, then suspend enable), closes the file
// and starts the close-to-open gap. It is best effort on a broken card.
func (d *Driver) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.io == nil {
		return nil
	}
	ctx := context.Background()
	var first error
	if d.broken == nil {
		if _, err := d.callLocked(ctx, "Close", EncodeCommand(cmdShutdown)); err != nil {
			first = err
		}
		if _, err := d.exchange(ctx, "Close", modeSuspendEnable, []byte{0, 0}, false); err != nil && first == nil {
			first = err
		}
	}
	if err := d.io.Close(); err != nil && first == nil {
		first = classifyIO("Close", err)
	}
	d.io = nil
	d.markClosed()
	d.release()
	return first
}

// ---- call plumbing --------------------------------------------------------

// precheck refuses a call on a closed or broken driver (fail closed).
func (d *Driver) precheck(op string) error {
	if d.broken != nil {
		e := *d.broken
		e.Op = op
		return &e
	}
	if d.io == nil {
		return &tse.Error{Kind: tse.KindDeviceNotFound, Op: op, RemainingTries: -1, Detail: "driver is not open"}
	}
	return nil
}

// callLocked sends one command and returns the general-response result bytes.
// A response that is fragmented is not supported for general commands (only
// export has multi-block output) and is reported, never guessed.
func (d *Driver) callLocked(ctx context.Context, op string, cmd []byte) ([]byte, error) {
	if err := d.precheck(op); err != nil && op != "Open" {
		return nil, err
	}
	frag, err := d.exchange(ctx, op, modeNormal, cmd, false)
	if err != nil {
		return nil, err
	}
	r, err := parseResponse(frag)
	if err != nil {
		return nil, d.fail(&tse.Error{Kind: tse.KindTransportFailure, Op: op, RemainingTries: -1, Err: err})
	}
	if r.errCode != 0 {
		return nil, tse.NewTransportError(op, r.errCode)
	}
	if r.export {
		return nil, &tse.Error{Kind: tse.KindTransportFailure, Op: op, RemainingTries: -1, Detail: "unexpected export response"}
	}
	if r.fragmented {
		_ = d.abortFragmented(ctx)
		return nil, tse.NotImplemented(op, "fragmented general response: continuation layout is not documented in the public pages")
	}
	return r.results, nil
}

func (d *Driver) abortFragmented(ctx context.Context) error {
	_, err := d.exchange(ctx, "abort", modeNormal, []byte{cmdAbortFrag}, false)
	return err
}

// call locks, runs callLocked and decodes the TLVs.
func (d *Driver) call(ctx context.Context, op string, cmd []byte) ([]item, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.callItems(ctx, op, cmd)
}

func (d *Driver) callItems(ctx context.Context, op string, cmd []byte) ([]item, error) {
	res, err := d.callLocked(ctx, op, cmd)
	if err != nil {
		return nil, err
	}
	items, perr := parseTLVs(res)
	if perr != nil {
		return nil, &tse.Error{Kind: tse.KindTransportFailure, Op: op, RemainingTries: -1, Err: perr}
	}
	return items, nil
}

func badShape(op string, err error) error {
	return &tse.Error{Kind: tse.KindTransportFailure, Op: op, RemainingTries: -1, Err: err}
}

// number runs a command whose answer is one big-endian byte-array number.
func (d *Driver) number(ctx context.Context, op string, cmd []byte) (uint64, error) {
	items, err := d.call(ctx, op, cmd)
	if err != nil {
		return 0, err
	}
	if err := expect(items, op, tByteArray); err != nil {
		return 0, badShape(op, err)
	}
	v, err := fromBE(items[0].data)
	if err != nil {
		return 0, badShape(op, err)
	}
	return v, nil
}

func pinCheck(op string, s tse.Secret, want int) error {
	if s.Len() != want {
		return &tse.Error{Kind: tse.KindInvalidRequest, Op: op, RemainingTries: -1,
			Detail: fmt.Sprintf("secret must be %d bytes", want)}
	}
	return nil
}

func userID(op string, u tse.UserID) (string, error) {
	if u != tse.UserAdmin && u != tse.UserTimeAdmin {
		return "", &tse.Error{Kind: tse.KindInvalidRequest, Op: op, RemainingTries: -1, Detail: "unknown user"}
	}
	return string(u), nil
}

// ---- lifecycle and admin ------------------------------------------------------

func (d *Driver) Initialize(ctx context.Context) error {
	_, err := d.call(ctx, "Initialize", EncodeCommand(cmdInitialize))
	return err
}

// authResultError maps the AuthenticateUser / UnblockUser result byte.
func authResultError(op string, res byte, tries int) error {
	switch res {
	case 0:
		return nil
	case 1:
		return &tse.Error{Kind: tse.KindNotAuthenticated, Op: op, Code: int(res), RemainingTries: tries, Detail: "wrong PIN or PUK"}
	case 2:
		return &tse.Error{Kind: tse.KindPinBlocked, Op: op, Code: int(res), RemainingTries: 0}
	case 3:
		return &tse.Error{Kind: tse.KindInvalidRequest, Op: op, Code: int(res), RemainingTries: -1, Detail: "unknown user id"}
	}
	return &tse.Error{Kind: tse.KindDeviceError, Op: op, Code: int(res), RemainingTries: -1, Detail: "unspecified authentication error"}
}

func (d *Driver) AuthenticateUser(ctx context.Context, user tse.UserID, pin tse.Secret) (tse.AuthResult, error) {
	const op = "AuthenticateUser"
	u, err := userID(op, user)
	if err != nil {
		return tse.AuthResult{}, err
	}
	if err := pinCheck(op, pin, pinLen); err != nil {
		return tse.AuthResult{}, err
	}
	items, err := d.call(ctx, op, cmdAuthenticate(u, pin.Reveal()))
	if err != nil {
		return tse.AuthResult{}, err
	}
	if err := expect(items, op, tByte, tShort); err != nil || len(items[0].data) != 1 || len(items[1].data) != 2 {
		return tse.AuthResult{}, badShape(op, fmt.Errorf("unexpected authentication response"))
	}
	tries := int(binary.BigEndian.Uint16(items[1].data))
	if err := authResultError(op, items[0].data[0], tries); err != nil {
		return tse.AuthResult{}, err
	}
	return tse.AuthResult{RemainingTries: tries}, nil
}

func (d *Driver) LogOut(ctx context.Context, user tse.UserID) error {
	u, err := userID("LogOut", user)
	if err != nil {
		return err
	}
	_, err = d.call(ctx, "LogOut", cmdLogoutUser(u))
	return err
}

func (d *Driver) InitializePuk(ctx context.Context, user tse.UserID, puk tse.Secret) error {
	const op = "InitializePuk"
	u, err := userID(op, user)
	if err != nil {
		return err
	}
	if err := pinCheck(op, puk, pukLen); err != nil {
		return err
	}
	_, err = d.call(ctx, op, cmdInitPuk(u, puk.Reveal()))
	return err
}

func (d *Driver) GetPinStates(ctx context.Context) (tse.PinStates, error) {
	const op = "GetPinStates"
	items, err := d.call(ctx, op, EncodeCommand(cmdGetPinStates))
	if err != nil {
		return tse.PinStates{}, err
	}
	if err := expect(items, op, tByteArray); err != nil || len(items[0].data) != 4 {
		return tse.PinStates{}, badShape(op, fmt.Errorf("want 4 state bytes"))
	}
	var s tse.PinStates
	copy(s.Raw[:], items[0].data)
	return s, nil
}

func (d *Driver) UnblockPin(ctx context.Context, user tse.UserID, puk, newPin tse.Secret) error {
	const op = "UnblockPin"
	u, err := userID(op, user)
	if err != nil {
		return err
	}
	if err := pinCheck(op, puk, pukLen); err != nil {
		return err
	}
	if err := pinCheck(op, newPin, pinLen); err != nil {
		return err
	}
	items, err := d.call(ctx, op, cmdUnblock(u, puk.Reveal(), newPin.Reveal()))
	if err != nil {
		return err
	}
	if err := expect(items, op, tByte); err != nil || len(items[0].data) != 1 {
		return badShape(op, fmt.Errorf("unexpected unblock response"))
	}
	return authResultError(op, items[0].data[0], -1)
}

// SelfTest is stubbed: the vendor's SelfTest page gives inconsistent offsets
// for the command data (Lc at 4, data type at 5), so the layout is not
// guessed.
func (d *Driver) SelfTest(context.Context) (tse.SelfTestResult, error) {
	return tse.SelfTestResult{}, tse.NotImplemented("SelfTest", "command offsets on the vendor page are inconsistent (Lc at 4, first parameter at 5); confirm on a developer card")
}

// DisableSecureElement is irreversible and refused unless Config.AllowDisable.
func (d *Driver) DisableSecureElement(ctx context.Context) error {
	if !d.cfg.AllowDisable {
		return &tse.Error{Kind: tse.KindNotSupported, Op: "DisableSecureElement", RemainingTries: -1,
			Detail: "irreversible; decommission procedure only (ADR-0225 Decision 8)"}
	}
	_, err := d.call(ctx, "DisableSecureElement", EncodeCommand(cmdDisable))
	return err
}

// ---- clock -------------------------------------------------------------------

func (d *Driver) GetTimeSyncVariant(ctx context.Context) (tse.TimeSyncVariant, error) {
	const op = "GetTimeSyncVariant"
	items, err := d.call(ctx, op, cmdConfig(cfgTimeSyncVar))
	if err != nil {
		return "", err
	}
	if err := expect(items, op, tByteArray); err != nil || len(items[0].data) < 1 {
		return "", badShape(op, fmt.Errorf("unexpected response"))
	}
	if items[0].data[0] == 0x03 {
		return tse.TimeSyncUnixTime, nil
	}
	return "", &tse.Error{Kind: tse.KindNotSupported, Op: op, Code: int(items[0].data[0]), RemainingTries: -1, Detail: "time format other than Unix time"}
}

// GetCurrentSeTime is stubbed: the Transport Layer has no command that reads
// the TSE clock.
func (d *Driver) GetCurrentSeTime(context.Context) (time.Time, error) {
	return time.Time{}, tse.NotImplemented("GetCurrentSeTime", "no Transport Layer command reads the TSE clock; plausibility is checked against the last signed time instead")
}

func (d *Driver) UpdateTime(ctx context.Context, t time.Time) error {
	cmd, err := cmdUpdateTimeAt(t)
	if err != nil {
		return err
	}
	_, err = d.call(ctx, "UpdateTime", cmd)
	return err
}

// ---- state ---------------------------------------------------------------------

var lifeCycles = map[byte]tse.LifeCycle{
	0: tse.LifeCycleUnknown, 1: tse.LifeCycleNotInitialized, 2: tse.LifeCycleNoTime,
	3: tse.LifeCycleActive, 4: tse.LifeCycleDeactivated, 5: tse.LifeCycleDisabled, 6: tse.LifeCycleUnavailable,
}

func (d *Driver) lifeCycle(ctx context.Context) (tse.LifeCycle, error) {
	const op = "GetLifeCycleState"
	items, err := d.call(ctx, op, cmdStatus(stLifeCycle))
	if err != nil {
		return "", err
	}
	if err := expect(items, op, tByte); err != nil || len(items[0].data) != 1 {
		return "", badShape(op, fmt.Errorf("unexpected response"))
	}
	lc, ok := lifeCycles[items[0].data[0]]
	if !ok {
		return tse.LifeCycleUnknown, nil
	}
	return lc, nil
}

// Health is a cheap status read. A transport fault returns Connected=false and
// the error, so callers fail closed.
func (d *Driver) Health(ctx context.Context) (tse.Health, error) {
	lc, err := d.lifeCycle(ctx)
	if err != nil {
		return tse.Health{LifeCycle: tse.LifeCycleUnknown}, err
	}
	h := tse.Health{LifeCycle: lc, Connected: true}
	if st, err := d.GetStorage(ctx); err == nil {
		h.StorageTotal, h.StorageAvailable = st.Total, st.Available
	} else if tse.FailClosed(tse.KindOf(err)) {
		h.Connected = false
		return h, err
	}
	return h, nil
}

func (d *Driver) GetCurrentTransactionCounter(ctx context.Context) (uint64, error) {
	return d.number(ctx, "GetTransactionCounter", cmdStatus(stTxCounter))
}

func (d *Driver) GetCurrentLoggingSignatureCounters(ctx context.Context) (tse.SignatureCounters, error) {
	var c tse.SignatureCounters
	var err error
	if c.Min, err = d.number(ctx, "GetMinSignatureCounter", cmdStatus(stMinSigCtr)); err != nil {
		return c, err
	}
	if c.Max, err = d.number(ctx, "GetMaxSignatureCounter", cmdStatus(stMaxSigCtr)); err != nil {
		return c, err
	}
	c.NextUnexported, err = d.number(ctx, "GetNextSignatureCounter", cmdStatus(stNextSigCtr))
	return c, err
}

// GetEndOfUsageDate is stubbed: GetCertificateExpirationDate returns a byte
// array whose date encoding the public page does not state.
func (d *Driver) GetEndOfUsageDate(context.Context) (time.Time, error) {
	return time.Time{}, tse.NotImplemented("GetEndOfUsageDate", "date encoding of GetCertificateExpirationDate is not stated in the public page")
}

func (d *Driver) GetStorage(ctx context.Context) (tse.Storage, error) {
	total, err := d.number(ctx, "GetTotalLogMemory", cmdStatus(stTotalLog))
	if err != nil {
		return tse.Storage{}, err
	}
	avail, err := d.number(ctx, "GetAvailableLogMemory", cmdStatus(stAvailLog))
	return tse.Storage{Total: total, Available: avail}, err
}

// ---- clients -----------------------------------------------------------------

// keySerial is the first 32-byte entry of GetSerialNumbers: the vendor
// requires a key serial for RegisterClient even though TSE v2 ignores it.
func (d *Driver) keySerial(ctx context.Context) ([]byte, error) {
	const op = "GetSerialNumbers"
	items, err := d.callItems(ctx, op, EncodeCommand(cmdGetSerialNumbers))
	if err != nil {
		return nil, err
	}
	if err := expect(items, op, tByteArray); err != nil || len(items[0].data) < 32 {
		return nil, badShape(op, fmt.Errorf("serial numbers shorter than one 32-byte entry"))
	}
	return items[0].data[:32], nil
}

func validClientID(op, id string) error {
	if l := len(id); l < 1 || l > 30 {
		return &tse.Error{Kind: tse.KindInvalidRequest, Op: op, RemainingTries: -1, Detail: "client id must be 1 to 30 characters"}
	}
	return nil
}

func (d *Driver) RegisterClient(ctx context.Context, clientID string) error {
	const op = "RegisterClient"
	if err := validClientID(op, clientID); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	serial, err := d.keySerial(ctx)
	if err != nil {
		return err
	}
	_, err = d.callItems(ctx, op, cmdRegister(clientID, serial))
	return err
}

func (d *Driver) DeregisterClient(ctx context.Context, clientID string) error {
	const op = "DeregisterClient"
	if err := validClientID(op, clientID); err != nil {
		return err
	}
	_, err := d.call(ctx, op, cmdRegister(clientID, nil))
	return err
}

func (d *Driver) GetRegisteredClients(ctx context.Context) ([]string, error) {
	const op = "ListClients"
	items, err := d.call(ctx, op, EncodeCommand(cmdListClients))
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if it.typ != tByteArray {
			return nil, badShape(op, fmt.Errorf("client entry of type %02X", it.typ))
		}
		out = append(out, string(it.data))
	}
	return out, nil
}

func (d *Driver) GetMaxNumberOfClients(ctx context.Context) (int, error) {
	v, err := d.number(ctx, "GetMaxNumberOfClients", cmdConfig(cfgMaxClients))
	return int(v), err
}

// ---- transactions ------------------------------------------------------------

func (d *Driver) StartTransaction(ctx context.Context, clientID string, processData []byte, processType string, additional []byte) (tse.TransactionResult, error) {
	const op = "StartTransaction"
	if err := validClientID(op, clientID); err != nil {
		return tse.TransactionResult{}, err
	}
	if len(processType) > 100 {
		return tse.TransactionResult{}, &tse.Error{Kind: tse.KindInvalidRequest, Op: op, RemainingTries: -1, Detail: "process type over 100 characters"}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	res, err := d.callLocked(ctx, op, cmdStartTransaction(clientID, processData, processType, additional))
	if err != nil {
		return tse.TransactionResult{}, err
	}
	r, err := txResult(op, res, true)
	if err != nil {
		return r, d.fail(&tse.Error{Kind: tse.KindTransportFailure, Op: op, RemainingTries: -1, Err: err})
	}
	return r, nil
}

func (d *Driver) UpdateTransaction(ctx context.Context, txNumber uint64, clientID string, processData []byte, processType string) (tse.TransactionResult, error) {
	const op = "UpdateTransaction"
	d.mu.Lock()
	defer d.mu.Unlock()
	res, err := d.callLocked(ctx, op, cmdUpdateTransaction(txNumber, clientID, processData, processType))
	if err != nil {
		return tse.TransactionResult{}, err
	}
	r, err := txResult(op, res, false)
	if err != nil {
		return r, d.fail(&tse.Error{Kind: tse.KindTransportFailure, Op: op, RemainingTries: -1, Err: err})
	}
	r.TransactionNumber = txNumber
	return r, nil
}

func (d *Driver) FinishTransaction(ctx context.Context, txNumber uint64, clientID string, processData []byte, processType string, additional []byte) (tse.TransactionResult, error) {
	const op = "FinishTransaction"
	d.mu.Lock()
	defer d.mu.Unlock()
	res, err := d.callLocked(ctx, op, cmdFinishTransaction(txNumber, clientID, processData, processType, additional))
	if err != nil {
		return tse.TransactionResult{}, err
	}
	r, err := txResult(op, res, false)
	if err != nil {
		return r, d.fail(&tse.Error{Kind: tse.KindTransportFailure, Op: op, RemainingTries: -1, Err: err})
	}
	r.TransactionNumber = txNumber
	return r, nil
}

func (d *Driver) GetOpenTransactions(ctx context.Context) ([]uint64, error) {
	const op = "GetOpenTransactions"
	items, err := d.call(ctx, op, cmdStatus(stOpenTx))
	if err != nil {
		return nil, err
	}
	if err := expect(items, op, tLongArray); err != nil || len(items[0].data)%4 != 0 {
		return nil, badShape(op, fmt.Errorf("long array not a multiple of 4 bytes"))
	}
	b := items[0].data
	out := make([]uint64, 0, len(b)/4)
	for i := 0; i < len(b); i += 4 {
		out = append(out, uint64(binary.BigEndian.Uint32(b[i:i+4])))
	}
	return out, nil
}

// GetTransactionState is derived from GetOpenTransactions: open or not.
func (d *Driver) GetTransactionState(ctx context.Context, txNumber uint64) (bool, error) {
	open, err := d.GetOpenTransactions(ctx)
	if err != nil {
		return false, err
	}
	for _, n := range open {
		if n == txNumber {
			return true, nil
		}
	}
	return false, nil
}

func (d *Driver) GetMaxNumberOfTransactions(ctx context.Context) (int, error) {
	v, err := d.number(ctx, "GetMaxNumberOfTransactions", cmdConfig(cfgMaxTx))
	return int(v), err
}

func (d *Driver) GetSupportedTransactionUpdateVariants(ctx context.Context) (tse.UpdateVariant, error) {
	const op = "GetSupportedTransactionUpdateVariants"
	items, err := d.call(ctx, op, cmdConfig(cfgUpdateVariants))
	if err != nil {
		return "", err
	}
	if err := expect(items, op, tByte); err != nil || len(items[0].data) != 1 {
		return "", badShape(op, fmt.Errorf("unexpected response"))
	}
	switch items[0].data[0] {
	case 0:
		return tse.UpdateSigned, nil
	case 1:
		return tse.UpdateUnsigned, nil
	case 2:
		return tse.UpdateSignedUnsigned, nil
	}
	return "", badShape(op, fmt.Errorf("unknown variant %d", items[0].data[0]))
}

func (d *Driver) LockTransactionLogging(ctx context.Context) error {
	_, err := d.call(ctx, "LockTransactionLogging", EncodeCommand(cmdLock))
	return err
}

func (d *Driver) UnlockTransactionLogging(ctx context.Context) error {
	_, err := d.call(ctx, "UnlockTransactionLogging", EncodeCommand(cmdUnlock))
	return err
}

// ---- export -------------------------------------------------------------------

func (d *Driver) ExportLogMessages(ctx context.Context, w io.Writer) error {
	return d.export(ctx, "ExportLogMessages", w, tse.ExportFilter{})
}

func (d *Driver) ExportFilteredTransactionLogs(ctx context.Context, w io.Writer, f tse.ExportFilter) error {
	return d.export(ctx, "ExportFilteredTransactionLogs", w, f)
}

// export streams an ExportData response when it fits in the first fragment.
// A longer export is NOT read: the continuation block layout (C5) is not in
// the public pages, so the read is aborted with C4 (documented) and a typed
// not-implemented error is returned. Nothing is written to w in that case.
func (d *Driver) export(ctx context.Context, op string, w io.Writer, f tse.ExportFilter) error {
	cmd, err := buildExportData(f.ClientID, f)
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.precheck(op); err != nil {
		return err
	}
	frag, err := d.exchange(ctx, op, modeNormal, cmd, false)
	if err != nil {
		return err
	}
	r, err := parseResponse(frag)
	if err != nil {
		return d.fail(&tse.Error{Kind: tse.KindTransportFailure, Op: op, RemainingTries: -1, Err: err})
	}
	if r.errCode != 0 {
		return tse.NewTransportError(op, r.errCode)
	}
	if !r.export {
		return d.fail(&tse.Error{Kind: tse.KindTransportFailure, Op: op, RemainingTries: -1, Detail: "export response expected"})
	}
	if r.fragmented {
		_ = d.abortFragmented(ctx)
		return tse.NotImplemented(op, "export larger than one 8 KiB block needs fragmented reads (C5); the continuation layout is not in the public pages")
	}
	if _, err := w.Write(r.exportData); err != nil {
		return &tse.Error{Kind: tse.KindInvalidRequest, Op: op, RemainingTries: -1, Err: err}
	}
	return nil
}

func (d *Driver) bytesResult(ctx context.Context, op string, cmd []byte) ([]byte, error) {
	items, err := d.call(ctx, op, cmd)
	if err != nil {
		return nil, err
	}
	if err := expect(items, op, tByteArray); err != nil {
		return nil, badShape(op, err)
	}
	return append([]byte(nil), items[0].data...), nil
}

func (d *Driver) ExportLoggingCertificates(ctx context.Context) ([]byte, error) {
	return d.bytesResult(ctx, "ExportLoggingCertificates", EncodeCommand(cmdGetCertificates))
}

func (d *Driver) ExportSerialNumbers(ctx context.Context) ([]byte, error) {
	return d.bytesResult(ctx, "ExportSerialNumbers", EncodeCommand(cmdGetSerialNumbers))
}

// DeleteLogMessages deletes all stored data (Erase). The card refuses
// unexported data (unexported_data); the driver never works around it.
func (d *Driver) DeleteLogMessages(ctx context.Context) error {
	_, err := d.call(ctx, "DeleteLogMessages", EncodeCommand(cmdErase))
	return err
}

// DeleteLogMessagesUpTo is stubbed: the width of the signature-counter
// parameter of DeleteDataUpTo is not stated in the public page.
func (d *Driver) DeleteLogMessagesUpTo(context.Context, uint64) error {
	return tse.NotImplemented("DeleteLogMessagesUpTo", "byte width of the signatureCounter parameter is not stated in the public page")
}

// GetLastTransactionLogMessage is stubbed: ReadLogMessage is documented but
// what it returns relative to "the last transaction" is not.
func (d *Driver) GetLastTransactionLogMessage(context.Context) ([]byte, error) {
	return nil, tse.NotImplemented("GetLastTransactionLogMessage", "ReadLogMessage semantics (which message it returns) are not stated in the public page")
}
