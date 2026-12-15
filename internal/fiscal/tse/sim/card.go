//go:build tsesim && tsecryptovision

package sim

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sync"
	"syscall"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
	cv "github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision" // core-neutral:allow driver moves to the fiscal module repo with #7471
)

// Options configures a Card.
type Options struct {
	// LiveMode is REQUIRED and must report true while
	// fiscal.system_of_record is set or any German live mode is on; New then
	// refuses. A nil LiveMode is refused too (fail closed), and the till's
	// registered tse.SetLiveProbe is consulted as well.
	LiveMode func() bool
	Clock    *Clock
}

// Transport Layer error codes the card raises (vendor "Error Codes" table).
const (
	eCmdData     = 0x8001
	eStorageFull = 0x801E
	eDisabled    = 0x8006
	eNotAuthz    = 0x8007
	eNotAuthn    = 0x8008
	eNotInit     = 0x8009
	eCertExpired = 0x800D
	eNoTx        = 0x800E
	eTimeNotSet  = 0x8011
	eNoERS       = 0x8012
	eUnexported  = 0x8017
	eNoStartup   = 0x801D
	eTxNotFound  = 0x801A
)

// Lifecycle bytes of GetLifeCycleState.
const (
	lcNotInit  = 1
	lcNoTime   = 2
	lcActive   = 3
	lcDeactive = 4
	lcDisabled = 5
)

// Session lengths the card applies. The vendor's sample code says 2 s for
// TimeAdmin and 10 minutes for Admin (comments, not a specification).
var authTTL = map[string]time.Duration{"TimeAdmin": 2 * time.Second, "Admin": 10 * time.Minute}

type user struct {
	pukSet, pinSet bool
	puk, pin       []byte
	tries          int
	blocked        bool
	loginAt        time.Time
	loggedIn       bool
}

type record struct {
	data []byte
	typ  string
}

// Card is the simulated TSE. All methods are safe for concurrent use; the
// mutex is held for one command at a time and the card counts overlap.
type Card struct {
	mu    sync.Mutex
	clock *Clock

	// persistent state
	life      byte
	users     map[string]*user
	clients   map[string]bool
	txOpen    map[uint32]bool
	txLog     map[uint32]record
	txCounter uint32
	sigCtr    uint32
	prevHash  [32]byte
	total     uint64
	avail     uint64
	certEnd   time.Time
	exported  uint32 // highest signature counter exported
	locked    bool

	// session state (reset by power cycle)
	started   bool
	suspended bool
	timeSet   bool
	timeBase  time.Time // card time = timeBase + (clock - timeSetAt)
	timeSetAt time.Time

	// io state
	pending   []byte
	lastBlock []byte
	removed   bool
	clogged   bool
	lastClose time.Time
	opened    bool
	tokenSeq  uint32

	// failure injection
	busyReads     int
	timeoutNext   bool
	corruptNext   bool
	refuseNext    bool
	inflight      int
	maxInflight   int
	fragmentNext  uint64 // claim this total for the next export (fragmented)
	gapViolations int
	opCount       int
}

// New constructs a Card, refusing in a release build or a live fiscal mode.
func New(o Options) (*Card, error) {
	if err := tse.RefuseSimulator(o.LiveMode); err != nil {
		return nil, err
	}
	clk := o.Clock
	if clk == nil {
		clk = NewClock()
	}
	c := &Card{clock: clk, life: lcNotInit, suspended: true,
		users:   map[string]*user{"Admin": {tries: 3}, "TimeAdmin": {tries: 3}},
		clients: map[string]bool{}, txOpen: map[uint32]bool{}, txLog: map[uint32]record{},
		total: 6 << 30, avail: 6 << 30, certEnd: clk.Now().AddDate(3, 0, 0)}
	return c, nil
}

// ---- controls (conformance.Controls) -------------------------------------------

func (c *Card) RemoveCard() { c.mu.Lock(); c.removed = true; c.mu.Unlock() }
func (c *Card) InsertCard() { c.mu.Lock(); c.removed = false; c.mu.Unlock() }

// PowerCycle resets the session: clock unset, suspend mode, logged out.
func (c *Card) PowerCycle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.started, c.suspended, c.timeSet = false, true, false
	for _, u := range c.users {
		u.loggedIn = false
	}
	if c.life == lcActive {
		c.life = lcNoTime
	}
	c.pending = nil
}

func (c *Card) Advance(d time.Duration) { c.clock.Advance(d) }
func (c *Card) FillStorage()            { c.mu.Lock(); c.avail = 0; c.mu.Unlock() }
func (c *Card) ExpireCertificate() {
	c.mu.Lock()
	c.certEnd = c.clock.Now().Add(-time.Hour)
	c.mu.Unlock()
}
func (c *Card) MaxConcurrent() int { c.mu.Lock(); defer c.mu.Unlock(); return c.maxInflight }

// Ops counts the commands the card has executed (tests prove "nothing was
// written" with it).
func (c *Card) Ops() int           { c.mu.Lock(); defer c.mu.Unlock(); return c.opCount }
func (c *Card) GapViolations() int { c.mu.Lock(); defer c.mu.Unlock(); return c.gapViolations }

// BusyReads makes the next n reads answer Lf=FFFF (card busy).
func (c *Card) BusyReads(n int) { c.mu.Lock(); c.busyReads = n; c.mu.Unlock() }

// TimeoutNext makes the next response the card's own timeout marker FF45.
func (c *Card) TimeoutNext() { c.mu.Lock(); c.timeoutNext = true; c.mu.Unlock() }

// RefuseNext makes the next command (other than Start) fail with the card's
// parameter-mismatch error 0x8018 although the request was valid, to prove the
// refused -> cannot-sign path (test plan item 16).
func (c *Card) RefuseNext() { c.mu.Lock(); c.refuseNext = true; c.mu.Unlock() }

// CorruptNext makes the next response lose its magic header (bad block).
func (c *Card) CorruptNext() { c.mu.Lock(); c.corruptNext = true; c.mu.Unlock() }

// FragmentNextExport makes the next export claim total bytes but carry one
// block only, as a card with a larger log would.
func (c *Card) FragmentNextExport(total uint64) { c.mu.Lock(); c.fragmentNext = total; c.mu.Unlock() }

func (c *Card) ProcessData(tx uint64) ([]byte, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.txLog[uint32(tx)]
	return r.data, r.typ, ok
}

// ---- BlockIO ------------------------------------------------------------------

// Opener returns the cryptovision.BlockOpener for this card. A card that was
// closed less than 500 ms ago "clogs" (reads fail with EBUSY): the vendor's
// symptom for a close-to-open gap violation.
func (c *Card) Opener() cv.BlockOpener {
	return func(path string, fc cv.FileConfig) (cv.BlockIO, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.removed {
			return nil, &pathErr{syscall.ENOENT}
		}
		if !c.lastClose.IsZero() && c.clock.Now().Sub(c.lastClose) < 500*time.Millisecond {
			c.clogged = true
			c.gapViolations++
		} else {
			c.clogged = false
		}
		ioSize := fc.IOSize
		if ioSize == 0 {
			ioSize = cv.BlockSize
		}
		if ioSize%cv.SectorSize != 0 || ioSize < cv.SectorSize || ioSize > cv.BlockSize {
			return nil, &pathErr{syscall.EINVAL}
		}
		c.opened, c.pending, c.lastBlock = true, nil, nil
		return &handle{c: c, ioSize: ioSize}, nil
	}
}

type pathErr struct{ e error }

func (p *pathErr) Error() string { return "open TSE-IO.bin: " + p.e.Error() }
func (p *pathErr) Unwrap() error { return p.e }

type handle struct {
	c      *Card
	ioSize int // bytes the file holds (create mode with IOSize); the rest is zero
}

func (h *handle) Close() error {
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	h.c.opened = false
	h.c.lastClose = h.c.clock.Now()
	return nil
}

func (h *handle) WriteBlock(p []byte) error {
	c := h.c
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.removed {
		return syscall.EIO
	}
	if len(p)%cv.SectorSize != 0 || len(p) > cv.BlockSize || len(p) == 0 {
		return syscall.EINVAL
	}
	for _, b := range p[min(h.ioSize, len(p)):] {
		if b != 0 {
			return syscall.EINVAL // the vendor refuses a write larger than ioSize
		}
	}
	c.inflight++
	if c.inflight > c.maxInflight {
		c.maxInflight = c.inflight
	}
	defer func() { c.inflight-- }()
	c.lastBlock = append([]byte(nil), p...)
	token, mode, data, err := cv.ParseCommandBlock(p)
	if err != nil {
		c.pending = nil // not a command (e.g. the all-zero clear)
		return nil
	}
	c.pending = c.respond(token, mode, data)
	return nil
}

func (h *handle) ReadBlock(p []byte) error {
	c := h.c
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.removed {
		return syscall.EIO
	}
	if c.clogged {
		return syscall.EBUSY
	}
	if len(p) != cv.BlockSize {
		return syscall.EINVAL
	}
	if c.pending == nil {
		copy(p, c.lastBlock) // nothing answered: the file still holds our block
		for i := len(c.lastBlock); i < len(p); i++ {
			p[i] = 0
		}
		return nil
	}
	if c.busyReads > 0 {
		c.busyReads--
		copy(p, cv.EncodeBusyBlock(c.nextToken()))
		return nil
	}
	copy(p, c.pending)
	for i := h.ioSize; i < len(p); i++ {
		p[i] = 0 // only ioSize bytes of the response are readable
	}
	return nil
}

func (c *Card) nextToken() [4]byte {
	c.tokenSeq++
	var t [4]byte
	binary.BigEndian.PutUint32(t[:], 0xC0DE0000+c.tokenSeq)
	return t
}

// ---- command processing ---------------------------------------------------------

func (c *Card) block(frag []byte) []byte { return cv.EncodeResponseBlock(c.nextToken(), frag) }

func (c *Card) respond(token [4]byte, mode uint16, data []byte) []byte {
	switch {
	case c.timeoutNext:
		c.timeoutNext = false
		return cv.EncodeTimeoutBlock(c.nextToken())
	case c.corruptNext:
		c.corruptNext = false
		b := c.block(cv.EncodeGeneralResponse())
		b[0] ^= 0xFF
		return b
	}
	switch mode {
	case cv.ModeSuspendDisable:
		c.suspended = false
		return c.block(nil)
	case cv.ModeSuspendEnable:
		c.suspended = true
		c.started = false
		return c.block(nil)
	}
	if len(data) == 1 && (data[0] == cv.FragAbort || data[0] == cv.FragContinue) {
		return c.block(cv.EncodeGeneralResponse())
	}
	cmd, params, err := cv.ParseCommand(data)
	if err != nil {
		return c.block(cv.EncodeErrorResponse(eCmdData))
	}
	if c.suspended {
		return c.block(cv.EncodeErrorResponse(eNoStartup))
	}
	if cmd != cv.CmdStart && !c.started {
		return c.block(cv.EncodeErrorResponse(eNoStartup))
	}
	if c.refuseNext && cmd != cv.CmdStart {
		c.refuseNext = false
		return c.block(cv.EncodeErrorResponse(0x8018))
	}
	frag, code := c.exec(cmd, params)
	if code != 0 {
		return c.block(cv.EncodeErrorResponse(code))
	}
	return c.block(frag)
}

func (c *Card) cardTime() uint32 {
	return uint32(c.timeBase.Add(c.clock.Now().Sub(c.timeSetAt)).Unix())
}

func be(v uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	i := 0
	for i < 7 && b[i] == 0 {
		i++
	}
	return b[i:]
}

func u32be(v uint32) []byte { var b [4]byte; binary.BigEndian.PutUint32(b[:], v); return b[:] }

// need checks authentication. SIMULATOR ASSUMPTION: the role each command
// needs is not stated in the public Transport Layer pages (ADR-0229 open
// item); this table is the simulator's own and must be replaced by what a
// real card shows.
func (c *Card) need(roles ...string) uint16 {
	any := false
	for _, name := range []string{"Admin", "TimeAdmin"} {
		u := c.users[name]
		if u.loggedIn && c.clock.Now().Sub(u.loginAt) >= authTTL[name] {
			u.loggedIn = false // automatic logout
		}
		any = any || u.loggedIn
	}
	if !any {
		return eNotAuthn
	}
	for _, r := range roles {
		if c.users[r].loggedIn {
			return 0
		}
	}
	return eNotAuthz
}

func sigText(prev [32]byte, parts ...[]byte) ([]byte, [32]byte) {
	h := sha256.New()
	h.Write(prev[:])
	for _, p := range parts {
		h.Write(p)
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return []byte(Marker + "|" + hex.EncodeToString(sum[:8])), sum
}

func serialBytes() []byte {
	b := make([]byte, 32)
	copy(b, Marker)
	for i := len(Marker); i < 32; i++ {
		b[i] = ' '
	}
	return b
}

func str(p []cv.Item, i int) (string, bool) {
	if i >= len(p) || p[i].Type != cv.TypeString {
		return "", false
	}
	return string(p[i].Data), true
}
func arr(p []cv.Item, i int) ([]byte, bool) {
	if i >= len(p) || p[i].Type != cv.TypeByteArray {
		return nil, false
	}
	return p[i].Data, true
}

func (c *Card) signGate() uint16 {
	switch {
	case c.life == lcNotInit:
		return eNotInit
	case c.life == lcDisabled || c.life == lcDeactive || c.locked:
		return eDisabled
	case !c.timeSet:
		return eTimeNotSet
	case c.clock.Now().After(c.certEnd):
		return eCertExpired
	case c.avail < 1024:
		return eStorageFull
	}
	return 0
}

func (c *Card) sign(op string, parts ...[]byte) (counter uint32, logTime, sig []byte) {
	c.sigCtr++
	c.avail -= 1024
	var s []byte
	s, c.prevHash = sigText(c.prevHash, append([]byte(op), u32be(c.sigCtr)...), bytes.Join(parts, nil))
	return c.sigCtr, u32be(c.cardTime()), s
}

func (c *Card) exec(cmd uint16, p []cv.Item) ([]byte, uint16) {
	c.opCount++
	ok := func(r ...[]byte) ([]byte, uint16) { return cv.EncodeGeneralResponse(r...), 0 }
	switch cmd {
	case cv.CmdStart:
		c.started = true
		version := Marker + " simulated firmware"
		return ok(cv.Str(version), cv.Bytes(serialBytes()[:16]))
	case cv.CmdGetPinStates:
		var st [4]byte
		for i, n := range []string{"Admin", "TimeAdmin"} {
			if !c.users[n].pinSet {
				st[2*i] = 1
			}
			if !c.users[n].pukSet {
				st[2*i+1] = 1
			}
		}
		return ok(cv.Bytes(st[:]))
	case cv.CmdInitializePuk:
		name, _ := str(p, 0)
		puk, k := arr(p, 1)
		u := c.users[name]
		if u == nil || !k || len(puk) != 10 {
			return nil, eCmdData
		}
		if u.pukSet {
			return nil, eNotAuthz // the PUK is set once and cannot be changed
		}
		u.pukSet, u.puk = true, append([]byte(nil), puk...)
		return ok()
	case cv.CmdAuthenticateUser:
		name, _ := str(p, 0)
		pin, k := arr(p, 1)
		u := c.users[name]
		if u == nil || !k {
			return ok(cv.Byte(3), cv.Short(0))
		}
		if !u.pinSet {
			return ok(cv.Byte(4), cv.Short(0))
		}
		if u.blocked {
			return ok(cv.Byte(2), cv.Short(0))
		}
		if !bytes.Equal(pin, u.pin) {
			u.tries--
			if u.tries <= 0 {
				u.blocked = true
			}
			return ok(cv.Byte(1), cv.Short(uint16(max(u.tries, 0))))
		}
		u.tries, u.loggedIn, u.loginAt = 3, true, c.clock.Now()
		return ok(cv.Byte(0), cv.Short(3))
	case cv.CmdUnblockUser:
		name, _ := str(p, 0)
		puk, k1 := arr(p, 1)
		np, k2 := arr(p, 2)
		u := c.users[name]
		if u == nil || !k1 || !k2 {
			return ok(cv.Byte(3))
		}
		if !u.pukSet || !bytes.Equal(puk, u.puk) {
			return ok(cv.Byte(1))
		}
		if u.pinSet && bytes.Equal(np, u.pin) {
			return ok(cv.Byte(4)) // new PIN must differ from the previous
		}
		u.pin, u.pinSet, u.blocked, u.tries = append([]byte(nil), np...), true, false, 3
		return ok(cv.Byte(0))
	case cv.CmdLogout:
		name, _ := str(p, 0)
		if u := c.users[name]; u != nil {
			u.loggedIn = false
		}
		return ok()
	case cv.CmdInitialize:
		if e := c.need("Admin"); e != 0 {
			return nil, e
		}
		if c.life != lcNotInit {
			return nil, eCmdData
		}
		c.life = lcNoTime
		return ok()
	case cv.CmdUpdateTime:
		if e := c.need("TimeAdmin", "Admin"); e != 0 {
			return nil, e
		}
		b, k := arr(p, 0)
		if !k || len(b) != 4 {
			return nil, eCmdData
		}
		c.timeBase = time.Unix(int64(binary.BigEndian.Uint32(b)), 0)
		c.timeSetAt = c.clock.Now()
		c.timeSet = true
		if c.life == lcNoTime {
			c.life = lcActive
		}
		return ok()
	case cv.CmdGetSerialNumbers:
		return ok(cv.Bytes(serialBytes()))
	case cv.CmdGetCertificates:
		return ok(cv.Bytes([]byte(Marker + " certificate chain")))
	case cv.CmdRegisterClient:
		if e := c.need("Admin"); e != 0 {
			return nil, e
		}
		id, _ := str(p, 0)
		key, _ := arr(p, 1)
		if l := len(id); l < 1 || l > 30 {
			return nil, eCmdData
		}
		if len(key) == 0 {
			delete(c.clients, id)
		} else {
			c.clients[id] = true
		}
		return ok()
	case cv.CmdListClients:
		var out [][]byte
		for id := range c.clients {
			out = append(out, cv.Bytes([]byte(id)))
		}
		return ok(out...)
	case cv.CmdStartTx:
		id, _ := str(p, 0)
		pd, _ := arr(p, 1)
		pt, _ := str(p, 2)
		if e := c.signGate(); e != 0 {
			return nil, e
		}
		if !c.clients[id] {
			return nil, eNoERS
		}
		c.txCounter++
		tx := c.txCounter
		c.txOpen[tx] = true
		c.txLog[tx] = record{data: append([]byte(nil), pd...), typ: pt}
		ctr, lt, sg := c.sign("start", u32be(tx), pd, []byte(pt))
		return ok(cv.Bytes(be(uint64(tx))), cv.Bytes(be(uint64(ctr))), cv.Bytes(lt), cv.Bytes(sg), cv.Bytes(serialBytes()))
	case cv.CmdUpdateTx, cv.CmdFinishTx:
		txb, _ := arr(p, 0)
		id, _ := str(p, 1)
		pd, _ := arr(p, 2)
		pt, _ := str(p, 3)
		if e := c.signGate(); e != 0 {
			return nil, e
		}
		tx := uint32(0)
		for _, b := range txb {
			tx = tx<<8 | uint32(b)
		}
		if !c.clients[id] {
			return nil, eNoERS
		}
		if !c.txOpen[tx] {
			return nil, eNoTx
		}
		op := "update"
		if cmd == cv.CmdFinishTx {
			op = "finish"
			delete(c.txOpen, tx)
		}
		c.txLog[tx] = record{data: append([]byte(nil), c.txLog[tx].data...), typ: c.txLog[tx].typ}
		if op == "finish" {
			c.txLog[tx] = record{data: append([]byte(nil), pd...), typ: pt}
		}
		ctr, lt, sg := c.sign(op, u32be(tx), pd, []byte(pt))
		return ok(cv.Bytes(be(uint64(ctr))), cv.Bytes(lt), cv.Bytes(sg), cv.Bytes(serialBytes()))
	case cv.CmdExportData:
		if e := c.need("Admin"); e != 0 {
			return nil, e
		}
		tar := c.tar()
		c.exported = c.sigCtr
		if c.fragmentNext != 0 {
			total := c.fragmentNext
			c.fragmentNext = 0
			return cv.EncodeExportFragment(total, tar), 0
		}
		return cv.EncodeExportResponse(tar), 0
	case cv.CmdErase:
		if e := c.need("Admin"); e != 0 {
			return nil, e
		}
		if c.exported < c.sigCtr {
			return nil, eUnexported
		}
		c.avail = c.total
		return ok()
	case cv.CmdLock, cv.CmdUnlock:
		if e := c.need("Admin"); e != 0 {
			return nil, e
		}
		c.locked = cmd == cv.CmdLock
		return ok()
	case cv.CmdDisable:
		if e := c.need("Admin"); e != 0 {
			return nil, e
		}
		c.life = lcDisabled
		return ok()
	case cv.CmdShutdown:
		c.started = false
		return ok()
	case cv.CmdGetConfigData:
		if len(p) < 1 || len(p[0].Data) != 2 {
			return nil, eCmdData
		}
		switch binary.BigEndian.Uint16(p[0].Data) {
		case cv.CfgTimeSyncInt:
			return ok(cv.Bytes(be(1800)))
		case cv.CfgMaxClients:
			return ok(cv.Bytes(be(128)))
		case cv.CfgMaxTx:
			return ok(cv.Bytes(be(320)))
		case cv.CfgUpdateVariants:
			return ok(cv.Byte(0))
		case cv.CfgTimeSyncVar:
			return ok(cv.Bytes([]byte{3}))
		}
		return nil, eCmdData
	case cv.CmdGetStatus:
		if len(p) < 1 || len(p[0].Data) != 2 {
			return nil, eCmdData
		}
		switch binary.BigEndian.Uint16(p[0].Data) {
		case cv.StLifeCycle:
			lc := c.life
			if lc == lcActive && c.locked {
				lc = lcDeactive
			}
			return ok(cv.Byte(lc))
		case cv.StClients:
			return ok(cv.Bytes(be(uint64(len(c.clients)))))
		case cv.StCurrentTx:
			return ok(cv.Bytes(be(uint64(len(c.txOpen)))))
		case cv.StOpenTx:
			var open []uint32
			for tx := uint32(1); tx <= c.txCounter; tx++ {
				if c.txOpen[tx] {
					open = append(open, tx)
				}
			}
			return ok(cv.LongArray(open...))
		case cv.StTxCounter:
			return ok(cv.Bytes(be(uint64(c.txCounter))))
		case cv.StTotalLog:
			return ok(cv.Bytes(be(c.total)))
		case cv.StAvailLog:
			return ok(cv.Bytes(be(c.avail)))
		case cv.StMinSigCtr:
			return ok(cv.Bytes(be(1)))
		case cv.StMaxSigCtr:
			return ok(cv.Bytes(be(uint64(c.sigCtr))))
		case cv.StNextSigCtr:
			return ok(cv.Bytes(be(uint64(c.exported) + 1)))
		}
		return nil, eCmdData
	}
	return nil, eCmdData
}

// tar is a fake TR-03151-shaped archive: a marker block per log entry and the
// two zero blocks of EndOfTAR. It is not a TAR a real checker accepts.
func (c *Card) tar() []byte {
	var b bytes.Buffer
	hdr := func(s string) {
		blk := make([]byte, 512)
		copy(blk, s)
		b.Write(blk)
	}
	hdr(Marker + " export")
	for tx := uint32(1); tx <= c.txCounter; tx++ {
		hdr(fmt.Sprintf("%s tx=%d", Marker, tx))
	}
	b.Write(make([]byte, 1024))
	return b.Bytes()
}
