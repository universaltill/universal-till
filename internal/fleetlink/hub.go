package fleetlink

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// RequestHandler answers one inbound request from tillID. Return a
// *RemoteError to choose the error code the peer sees; any other error is
// "internal". It must honour ctx (RequestTimeout). The result is the
// payload of a reply of the request's own type (ADR-0114 §2), unless it is
// a Reply.
type RequestHandler func(ctx context.Context, tillID string, payload json.RawMessage) (any, error)

// Reply is a RequestHandler result that names its reply's type, for a
// protocol whose reply type differs from its request's (the cloud link's
// sale_detail_request → sale_detail, ADR-0155 §1). An empty Type keeps the
// request's own.
type Reply struct {
	Type    string
	Payload any
}

// HubOptions configures a Hub.
type HubOptions struct {
	Config
	// Hello builds the main till's hello for a link authenticated as
	// tillID. Nil sends a bare {"role":"main"}.
	Hello func(ctx context.Context, tillID string) Hello
	// OnFrame, when set, is called on the reader goroutine for an inbound
	// frame at most once per OnFrameEvery (default 30 s) per link — the
	// main till uses it to keep tills.last_seen_at fresh while a replica is
	// linked instead of polling.
	OnFrame      func(tillID string)
	OnFrameEvery time.Duration
	// ReaderNextPin, when set, gives the pin of the key this till will serve
	// next during a rotation ("" otherwise); it goes in the reader hello,
	// sent only on an already authenticated link (ut-docs#6796).
	ReaderNextPin func() string
	// OnReport, when set, is called on the reader goroutine with each
	// report from tillID's live link, before it is stored — the main till
	// uses it to keep tills.name in step with a joined till's own name
	// (ut-docs#3294).
	OnReport func(tillID string, r Report)
	// OnReaderFrame is OnFrame for a reader link (ut-docs#6538).
	OnReaderFrame func(readerID string)
}

// Hub is the main till's side of every link: at most one Peer per paired
// till id, at most MaxConns in total.
type Hub struct {
	opts HubOptions
	cfg  Config

	mu       sync.Mutex
	peers    map[string]*Peer
	reports  map[string]Report
	handlers map[string]RequestHandler
	closed   bool

	// The reader peer class (reader_hub.go): its own registry, state and
	// handler table, sharing only the connection cap.
	readers        map[string]*Peer
	readerStatus   map[string]ReaderStatus
	readerHandlers map[string]RequestHandler
	readerSink     ReaderSink
	relaySink      RelaySink
	wg             sync.WaitGroup
}

// NewHub builds a Hub; zero Config fields take ADR-0114's defaults.
func NewHub(opts HubOptions) *Hub {
	opts.Config = withDefaults(opts.Config)
	return &Hub{
		opts:     opts,
		cfg:      opts.Config,
		peers:    map[string]*Peer{},
		reports:  map[string]Report{},
		handlers: map[string]RequestHandler{},

		readers:        map[string]*Peer{},
		readerStatus:   map[string]ReaderStatus{},
		readerHandlers: map[string]RequestHandler{},
	}
}

func withDefaults(c Config) Config {
	d := DefaultConfig()
	if c.PingInterval <= 0 {
		c.PingInterval = d.PingInterval
	}
	if c.PeerTimeout <= 0 {
		c.PeerTimeout = d.PeerTimeout
	}
	if c.WriteTimeout <= 0 {
		c.WriteTimeout = d.WriteTimeout
	}
	if c.ReadLimit <= 0 {
		c.ReadLimit = d.ReadLimit
	}
	if c.QueueMessages <= 0 {
		c.QueueMessages = d.QueueMessages
	}
	if c.QueueBytes <= 0 {
		c.QueueBytes = d.QueueBytes
	}
	if c.MaxInFlight <= 0 {
		c.MaxInFlight = d.MaxInFlight
	}
	if c.MaxConns <= 0 {
		c.MaxConns = d.MaxConns
	}
	if c.RequestTimeout <= 0 {
		c.RequestTimeout = d.RequestTimeout
	}
	if c.RetryAfter <= 0 {
		c.RetryAfter = d.RetryAfter
	}
	if c.MaxReports <= 0 {
		c.MaxReports = d.MaxReports
	}
	if c.CloudCheckinEvery <= 0 {
		c.CloudCheckinEvery = d.CloudCheckinEvery
	}
	return c
}

// Hub's peerHost side.

func (h *Hub) onFrame() (func(string), time.Duration) {
	every := h.opts.OnFrameEvery
	if every <= 0 {
		every = 30 * time.Second
	}
	return h.opts.OnFrame, every
}

func (h *Hub) helloFor(ctx context.Context, tillID string) any {
	hello := Hello{Role: "main"}
	if f := h.opts.Hello; f != nil {
		hello = f(ctx, tillID)
	}
	hello.PeerTillID = tillID
	return hello
}

func (h *Hub) gotHello(*Peer, Hello, json.RawMessage) {}

func (h *Hub) oneWay(typ string) bool { return typ == TypeReaderRelayCancel }

func (h *Hub) gotMessage(p *Peer, env Envelope) {
	if env.Type == TypeReaderRelayCancel {
		h.mu.Lock()
		sink := h.relaySink
		live := h.peers[p.tillID] == p
		h.mu.Unlock()
		if c, err := DecodeReaderRelayCancel(env.Payload); err == nil && sink != nil && live {
			sink.RelayCancel(p.tillID, c)
		}
		return
	}
	if env.Type != TypeReport {
		return // sync/fleet/pairing/cloud_checkin are main → peer only; a peer sending them is ignored
	}
	r, ok := decodeReport(env.Payload)
	if !ok {
		return
	}
	if h.opts.OnReport != nil && h.isLive(p) {
		h.opts.OnReport(p.tillID, r)
	}
	h.storeReportFrom(p, r)
}

// Handle registers the handler for inbound requests of type typ (e.g. the
// satellite card's sat.start). Types without a handler are answered with
// an unknown_type error.
func (h *Hub) Handle(typ string, fn RequestHandler) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handlers[typ] = fn
}

func (h *Hub) handler(typ string) RequestHandler {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.handlers[typ]
}

// admit reports whether a link for tillID may be opened now: the hub is
// open, and either tillID already has a link (it will be replaced) or
// there is room under MaxConns.
func (h *Hub) admit(tillID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	_, exists := h.peers[tillID]
	return exists || h.total() < h.cfg.MaxConns
}

// Serve upgrades an already-authenticated request (the caller ran syncTill)
// to a WebSocket and runs the link until it closes. Over the cap (or after
// Close) it answers 503 with Retry-After instead of upgrading.
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, tillID string) {
	if !h.admit(tillID) {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.cfg.RetryAfter/time.Second)))
		http.Error(w, "too many till links", http.StatusServiceUnavailable)
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return // Accept already wrote the HTTP error
	}
	c.SetReadLimit(h.cfg.ReadLimit)
	h.serveConn(tillID, wsConn{c: c}, r.TLS != nil)
}

// ServeConn runs one link over any transport until it closes. A link for
// a till id that already has one replaces it (§1).
func (h *Hub) ServeConn(tillID string, conn Conn) { h.serveConn(tillID, conn, false) }

// ServeConnSecure is ServeConn for a link the caller accepted over TLS.
func (h *Hub) ServeConnSecure(tillID string, conn Conn) { h.serveConn(tillID, conn, true) }

func (h *Hub) serveConn(tillID string, conn Conn, secure bool) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		conn.Close(CloseShutdown, "shutting down")
		return
	}
	old := h.peers[tillID]
	if old == nil && h.total() >= h.cfg.MaxConns {
		h.mu.Unlock()
		conn.Close(CloseTryAgain, "too many till links")
		return
	}
	p := newPeer(h, h.cfg, "m", tillID, conn)
	p.secure = secure
	h.peers[tillID] = p
	delete(h.reports, tillID) // the till may have changed while it was off (ut-docs#3387)
	h.wg.Add(1)
	h.mu.Unlock()
	defer h.wg.Done()

	if old != nil {
		old.shutdown(CloseReplaced, "replaced by a newer link", "")
	}
	p.run()

	h.mu.Lock()
	if h.peers[tillID] == p {
		delete(h.peers, tillID)
	}
	h.mu.Unlock()
}

// Nudge marks scopes dirty on every link. Non-blocking and O(1) per peer:
// a slow peer accumulates flags, never frames (§8).
func (h *Hub) Nudge(scopes ...Scope) {
	var mask uint32
	for _, s := range scopes {
		mask |= scopeBit(s)
	}
	if mask == 0 {
		return
	}
	h.mu.Lock()
	peers := make([]*Peer, 0, len(h.peers))
	for _, p := range h.peers {
		peers = append(peers, p)
	}
	h.mu.Unlock()
	for _, p := range peers {
		p.markDirty(mask)
	}
}

// RelayCloudCheckin asks every linked replica to check in with the cloud
// now (ADR-0117 §4, ut-docs#2893) — called on the main till after its own
// nudge-triggered check-in. Non-blocking and O(1) per peer like Nudge: the
// request is a merged pending flag on each link, sent at most once per
// CloudCheckinEvery. Satellites and links whose hello hasn't arrived are
// skipped: only a replica runs a cloud check-in. Accepted gap: a replica
// that (re)connects in the ~100 ms before its hello lands misses that one
// relay; its own 2-minute check-in covers it (latency only). A future
// satellite client must set its hello Role explicitly — an empty Role is
// reported as "replica" by Client.helloFor.
func (h *Hub) RelayCloudCheckin(scopes []string, linkVersion int64) {
	h.mu.Lock()
	peers := make([]*Peer, 0, len(h.peers))
	for _, p := range h.peers {
		peers = append(peers, p)
	}
	h.mu.Unlock()
	for _, p := range peers {
		if hello, ok := p.Hello(); ok && hello.Role == "replica" {
			p.markCheckin(scopes, linkVersion)
		}
	}
}

// RequestUpdate asks tillID to update to target now (ADR-0114 §5,
// ut-docs#2945: the Tills page's "Update now"). Non-blocking: the request
// is a pending flag on that till's link — repeated presses coalesce, the
// latest target wins — flushed as one fleet frame. ErrNotLinked when the
// till has no live link whose hello has arrived. Whether the replica acts
// on it (and when) is its own decision.
func (h *Hub) RequestUpdate(tillID, target string) error {
	p := h.Peer(tillID)
	if p == nil {
		return ErrNotLinked
	}
	if _, ok := p.Hello(); !ok {
		return ErrNotLinked
	}
	// Silent past the heartbeat timeout: the reaper is about to drop this
	// link, and a frame left pending on it would be lost after a 200.
	if p.sinceFrame(time.Now()) > p.cfg.PeerTimeout {
		return ErrNotLinked
	}
	p.markFleet(FleetPayload{Target: target, Now: true})
	return nil
}

// ResendHello sends every live link a fresh hello, so a change in it — a
// key rotation's next pin started at runtime (ADR-0114 §7, ut-docs#4423) —
// reaches the linked tills now instead of at their next reconnect. A
// joined till takes a hello at any point of a link (Peer.dispatch) and
// reports back. It returns how many links the hello was queued on.
//
// The hello is built once (its cursors read the database) and only
// PeerTillID differs per link: HubOptions.Hello does not vary by till.
func (h *Hub) ResendHello(ctx context.Context) int {
	h.mu.Lock()
	peers := make([]*Peer, 0, len(h.peers))
	for _, p := range h.peers {
		peers = append(peers, p)
	}
	h.mu.Unlock()
	if len(peers) == 0 {
		return 0
	}
	base, _ := h.helloFor(ctx, "").(Hello)
	n := 0
	for _, p := range peers {
		hello := base
		hello.PeerTillID = p.tillID
		m, err := newMessage(p.nextID(), TypeHello, "", hello)
		if err != nil {
			continue
		}
		if p.enqueue(m) == nil {
			n++
		}
	}
	return n
}

// Disconnect closes tillID's link and forgets its report — called when the
// till is revoked (§1).
func (h *Hub) Disconnect(tillID string) {
	h.mu.Lock()
	p := h.peers[tillID]
	delete(h.peers, tillID)
	delete(h.reports, tillID)
	h.mu.Unlock()
	if p != nil {
		p.shutdown(CloseRevoked, "till revoked", "")
	}
}

// Peer returns tillID's live link, or nil.
func (h *Hub) Peer(tillID string) *Peer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.peers[tillID]
}

// Len is the number of live links.
func (h *Hub) Len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.peers)
}

// PeerInfo is one live link as the main till's Tills page shows it
// (ADR-0114 §10).
type PeerInfo struct {
	TillID    string
	Hello     Hello // the peer's hello (role, version); valid when HasHello
	HasHello  bool
	LastFrame time.Time // the last inbound frame (a ping at least every 5 s)
	Report    Report    // the latest report; valid when HasReport
	HasReport bool
}

// Peers is a snapshot of every live link, sorted by till id. Bounded by
// MaxConns.
func (h *Hub) Peers() []PeerInfo {
	h.mu.Lock()
	out := make([]PeerInfo, 0, len(h.peers))
	peers := make([]*Peer, 0, len(h.peers))
	for id, p := range h.peers {
		r, ok := h.reports[id]
		out = append(out, PeerInfo{TillID: id, Report: r, HasReport: ok})
		peers = append(peers, p)
	}
	h.mu.Unlock()
	now := time.Now()
	for i, p := range peers {
		out[i].Hello, out[i].HasHello = p.Hello()
		out[i].LastFrame = p.lastFrameAt(now)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TillID < out[j].TillID })
	return out
}

// Report returns tillID's latest report.
func (h *Hub) Report(tillID string) (Report, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.reports[tillID]
	return r, ok
}

// isLive reports whether p is still its till's registered link.
func (h *Hub) isLive(p *Peer) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.peers[p.tillID] == p
}

// storeReportFrom keeps a report only while p is still tillID's live link,
// so a revoked or replaced link can't write after it was forgotten.
func (h *Hub) storeReportFrom(p *Peer, r Report) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.peers[p.tillID] != p {
		return
	}
	h.storeReportLocked(p.tillID, r)
}

func (h *Hub) storeReportLocked(tillID string, r Report) {
	r.ReceivedAt = time.Now()
	if _, ok := h.reports[tillID]; !ok && len(h.reports) >= h.cfg.MaxReports {
		var oldest string
		var at time.Time
		for id, rep := range h.reports {
			if oldest == "" || rep.ReceivedAt.Before(at) {
				oldest, at = id, rep.ReceivedAt
			}
		}
		delete(h.reports, oldest)
	}
	h.reports[tillID] = r
}

// Close says bye ("shutdown") on every link, closes them, refuses new
// ones and waits for every link goroutine to finish.
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	peers := make([]*Peer, 0, len(h.peers))
	for _, p := range h.peers {
		peers = append(peers, p)
	}
	for _, p := range h.readers {
		peers = append(peers, p)
	}
	h.mu.Unlock()
	for _, p := range peers {
		p.shutdown(CloseShutdown, "shutting down", ByeShutdown)
	}
	h.wg.Wait()
}
