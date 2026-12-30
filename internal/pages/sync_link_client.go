package pages

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Main-till link, replica side (ADR-0114 §2–§4/§11, ut-docs#2735).
//
// An additional till dials its main till's GET /api/sync/link — only when
// the main till advertises `link: 1` on GET /api/sync/ping; an older main
// till is polled exactly as before. The link is a nudge (§3): a `sync`
// frame, or a hello whose cursors differ from ours, kicks the ordinary HTTP
// admin pull (d.SyncPullNow), which stays the source of truth. While linked
// that pull runs every 5 min instead of every 30 s.
//
// The link shares the pull loop's PrimaryWatch (§4): the main till's hello
// is a successful contact, an established link lost without a bye is a
// failed one, and when re-discovery switches sync.primary_url the link
// redials the new address (primaryContactFailed → LinkClient.Redial).
//
// Offline-first: nothing in a sale waits on any of this.

// linkProbeTimeout bounds the ping that decides whether to dial.
const linkProbeTimeout = 5 * time.Second

// newSyncLinkClient builds this till's link client over opts' timings
// (fleetlink.DefaultClientOptions in production). Every callback reads the
// settings at call time, so a re-pairing or a re-discovered address is
// picked up on the next attempt.
func newSyncLinkClient(d *common.Deps, opts fleetlink.ClientOptions) *fleetlink.Client {
	posRepo := data.NewPOSRepo(d.Db)
	probeClient := lantls.NewPeerClient(linkProbeTimeout)
	// The bearer goes to the main till's address only.
	probeClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	get := func(ctx context.Context, k string) string {
		v, _, _ := d.Settings.Get(ctx, k)
		return strings.TrimSpace(v)
	}

	opts.Target = func(ctx context.Context) (fleetlink.Target, bool) {
		t := fleetlink.Target{BaseURL: get(ctx, "sync.primary_url"), Bearer: get(ctx, "sync.bearer")}
		return t, t.BaseURL != "" && t.Bearer != ""
	}
	opts.Probe = func(ctx context.Context, t fleetlink.Target) (int, error) {
		return probeMainTill(ctx, d, posRepo, probeClient, t)
	}
	opts.Hello = func(ctx context.Context) fleetlink.Hello {
		return fleetlink.Hello{
			TillID:       get(ctx, "sync.till_id"),
			Role:         "replica",
			Version:      buildinfo.Version,
			Platform:     runtime.GOOS + "/" + runtime.GOARCH,
			SyncProtocol: fleetlink.SyncProtocolLevel,
			Cursors: fleetlink.Cursors{
				Admin:   get(ctx, "sync.pull_version"),
				Plugins: get(ctx, "sync.plugins_version"),
				Stock:   get(ctx, "sync.stock_version"),
			},
			// This replica's OWN cloud device id (ut-docs#2730), separate
			// from TillID (the LAN pairing id) — lets the main till's
			// status frame to the cloud (ut-docs#2897) name this peer as
			// my.'s Tills rows and Live panel actually key it, instead of
			// the raw pairing id. Empty until this till's own enrolment
			// has minted one; the main till then just carries an empty
			// device id, same as an older replica.
			CloudDeviceID: enroll.CurrentStatus().DeviceID,
		}
	}
	opts.Report = func(ctx context.Context) fleetlink.Report {
		depth, _ := countQueuedSales(ctx, posRepo)
		return fleetlink.Report{
			Version: buildinfo.Version,
			// What the follow is doing about the main till's version
			// (ut-docs#2945); a change is sent at the next on-change check.
			UpdateState:    followReportState(followInputsOf(ctx, d)),
			PushQueueDepth: depth,
			// The main till sees which tills speak pinned TLS (ADR-0114 §7;
			// its per-till plain-HTTP refusal is ut-docs#2737).
			TLSPinned: lantls.PeerPinned(ctx),
			// The main till's next pin this till holds: its confirmation
			// that a key switch won't cut it off (ut-docs#4409).
			NextPin: heldNextPin(ctx, d),
			// This till's own name (sync.till_name), so the main till's
			// Tills page follows a rename made here or from the cloud
			// (ut-docs#3294). A change is sent at the next on-change check.
			Name: enroll.DeviceName(ctx, d.Settings),
			// Where this till sells, so the main till does not retire that
			// register (ut-docs#3387).
			Registers: linkRegisters(ctx, d),
		}
	}
	opts.OnHello = func(ctx context.Context, main fleetlink.Hello, verifiedPin string) {
		linkOnHello(ctx, d, main, verifiedPin)
	}
	// ut-docs#6538 phase 2: the main's verdict / loss for a sale this till
	// relayed to a phone reader. Both are non-blocking hand-offs.
	opts.OnRelayResult = func(p *fleetlink.Peer, r fleetlink.ReaderResult, ok bool) {
		if rc := d.RelayReaders; rc != nil && p != nil {
			rc.OnResult(p, r, ok)
		}
	}
	opts.OnRelayLost = func(p *fleetlink.Peer, l fleetlink.ReaderRelayLost) {
		if rc := d.RelayReaders; rc != nil && p != nil {
			rc.OnLost(p, l)
		}
	}
	opts.OnSync = func(_ context.Context, scopes []fleetlink.Scope) {
		// One full pull covers every scope the HTTP pull carries (admin,
		// plugins and stock ride the same tick); held sales, tables and
		// orders are read live from the main till, so a nudge naming only
		// those costs no pull. Kicks coalesce, so a burst is one pull.
		if linkScopesNeedPull(scopes) {
			d.RequestSyncPull()
		}
		// ut-docs#5074: the main till's sales copy moved; pull it now
		// instead of at the 5-minute linked floor. A no-op while the copy is
		// off (the pull tick returns after its settings reads).
		if linkScopesKickSalesMirror(scopes) {
			d.RequestSalesMirrorPull()
		}
		// ut-docs#2858: an order held, resumed or moved on another till
		// changes what this till's Open orders badge counts; move the held
		// generation so an open sale screen here re-reads it now instead of
		// at its next reload.
		if linkScopesTouchHeld(scopes) {
			d.MarkHeldChanged()
		}
	}
	opts.OnCloudCheckin = func(context.Context) {
		// The main till relayed a cloud nudge (ut-docs#2893): check in with
		// the cloud now instead of at the next 2-min tick. Single-flight —
		// the same capacity-1 kick the main till's own cloud link uses.
		select {
		case d.CloudSyncNow <- struct{}{}:
		default: // a check-in is already pending (or no loop: nil channel)
		}
	}
	opts.OnFleet = func(_ context.Context, f fleetlink.FleetPayload) {
		// "Update now" from the main till's Tills page (ut-docs#2945):
		// only ever to the version its own hello on this link names.
		var mainVersion string
		if d.LinkClient != nil {
			mainVersion = d.LinkClient.Status().MainVersion
		}
		onFleetUpdate(f, mainVersion)
	}
	opts.OnLost = func(ctx context.Context, cause string) {
		primaryContactFailed(ctx, d, cause)
	}
	opts.OnRevoked = func(ctx context.Context) {
		linkPairingRevoked(ctx, d)
	}
	opts.WhileLinked = func(ctx context.Context) {
		refreshLinkContact(ctx, d)
	}
	return fleetlink.NewClient(opts)
}

// heldNextPin is the main till's next pin this till holds, reported only
// while its link is pinned.
func heldNextPin(ctx context.Context, d *common.Deps) string {
	if !lantls.PeerPinned(ctx) {
		return ""
	}
	v, _, _ := d.Settings.Get(ctx, discovery.PrimaryCertNextPinSettingKey)
	return strings.TrimSpace(v)
}

// isPin reports whether s is a pin as PinOf writes it: 64 lowercase hex.
func isPin(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// applyMainHelloPins follows the main till's key rotation (ADR-0114 §7,
// ut-docs#4409) from its hello. verifiedPin is the pin the peer transport
// verified on the connection this hello arrived on — never the hello's
// self-reported tls_pin, and never "whether a pin is held now": a hello
// that came over plain HTTP (verifiedPin "") could have been rewritten by
// anyone on path, even if a pin was learned meanwhile (the ContactOK
// backfill runs during the first hello). The peer transport only completes
// a handshake on the held pin or the held next pin, so:
//   - the connection was verified under the held next pin: the main till
//     switched — promote it, so the retired key stops being trusted;
//   - it was verified under the held pin and the hello announces a next
//     pin: hold it (trusted alongside by the peer transport) and confirm it
//     in the report;
//   - it was verified under the held pin and announces none: the rotation
//     was abandoned — drop a stale next pin.
func applyMainHelloPins(ctx context.Context, d *common.Deps, main fleetlink.Hello, verifiedPin string) {
	if verifiedPin == "" {
		return
	}
	get := func(k string) (string, bool) {
		v, _, err := d.Settings.Get(ctx, k)
		return strings.TrimSpace(v), err == nil
	}
	held, ok1 := get(discovery.PrimaryCertPinSettingKey)
	next, ok2 := get(discovery.PrimaryCertNextPinSettingKey)
	if !ok1 || !ok2 || held == "" {
		return
	}
	served := verifiedPin
	switch {
	case next != "" && served == next:
		// One transaction: the retired pin is never held alone.
		if linkSetIfReplica(ctx, d, "adopt the main till's new LAN TLS pin", map[string]string{
			discovery.PrimaryCertPinSettingKey:     next,
			discovery.PrimaryCertNextPinSettingKey: "",
		}) != nil {
			return
		}
		logging.L().Infof("sync link: the main till switched to its next LAN TLS key — new pin adopted, the old one no longer trusted")
	case served != held:
		// Verified under a pin no longer held (a re-pairing or re-proof
		// since the dial): nothing to trust from this hello.
	case main.NextPin != "" && main.NextPin != held && isPin(main.NextPin):
		if main.NextPin == next {
			return
		}
		if linkSetIfReplica(ctx, d, "hold the main till's next LAN TLS pin",
			map[string]string{discovery.PrimaryCertNextPinSettingKey: main.NextPin}) != nil {
			return
		}
		logging.L().Infof("sync link: the main till announced its next LAN TLS key — trusting it alongside the current one")
	case main.NextPin == "" && next != "":
		if linkSetIfReplica(ctx, d, "clear the main till's next LAN TLS pin",
			map[string]string{discovery.PrimaryCertNextPinSettingKey: ""}) != nil {
			return
		}
		logging.L().Infof("sync link: the main till no longer announces a next LAN TLS key — dropped it")
	}
}

// linkScopesNeedPull reports whether a sync nudge names a scope the admin
// pull tick actually fetches.
func linkScopesNeedPull(scopes []fleetlink.Scope) bool {
	for _, s := range scopes {
		switch s {
		case fleetlink.ScopeAdmin, fleetlink.ScopePlugins, fleetlink.ScopeStock:
			return true
		}
	}
	return false
}

// linkScopesKickSalesMirror reports whether a sync nudge names the sales
// copy (ut-docs#5074 M4).
func linkScopesKickSalesMirror(scopes []fleetlink.Scope) bool {
	return slices.Contains(scopes, fleetlink.ScopeSalesMirror)
}

// linkScopesTouchHeld reports whether a sync nudge names held sales.
func linkScopesTouchHeld(scopes []fleetlink.Scope) bool {
	for _, s := range scopes {
		if s == fleetlink.ScopeHeldSales {
			return true
		}
	}
	return false
}

// markLinkContact records contact with the main till now: its hello is one.
//
// The stamp is one SetIfReplica write (ut-docs#7248): on a promoted till it
// returns data.ErrNotReplica, writes nothing and leaves the in-memory contact
// alone. A real DB error still marks contact in memory, as
// recordMainContactIfReplica does.
func markLinkContact(ctx context.Context, d *common.Deps) error {
	at := time.Now()
	err := linkSetIfReplica(ctx, d, "record main contact",
		map[string]string{"sync.last_contact_at": at.UTC().Format(time.RFC3339)})
	if errors.Is(err, data.ErrNotReplica) {
		return err
	}
	d.MarkMainContact(at)
	return nil
}

// linkSetIfReplica writes kv in one SetIfReplica tx (ut-docs#7248). On a promote it logs
// one INFO line and returns data.ErrNotReplica. On another error it logs "sync link: <what>: <err>" as WARN.
func linkSetIfReplica(ctx context.Context, d *common.Deps, what string, kv map[string]string) error {
	err := d.Settings.SetIfReplica(ctx, kv)
	switch {
	case errors.Is(err, data.ErrNotReplica):
		logging.L().Infof("sync link: %s skipped, this till was promoted to main till", what)
	case err != nil:
		logging.L().Warnf("sync link: %s: %v", what, err)
	}
	return err
}

// linkOnHello handles the main till's hello (ut-docs#7248).
func linkOnHello(ctx context.Context, d *common.Deps, main fleetlink.Hello, verifiedPin string) {
	get := func(ctx context.Context, k string) string {
		v, _, _ := d.Settings.Get(ctx, k)
		return strings.TrimSpace(v)
	}
	// Promoted since the link came up: the till is the main till now, so
	// the rest of the hello (pairing, pins, pull kicks) is moot.
	if markLinkContact(ctx, d) != nil {
		return
	}
	primaryContactOK(ctx, d)
	applyMainHelloPins(ctx, d, main, verifiedPin)
	// A cursor we don't have means something changed while we were
	// not linked: pull now instead of at the (now 5-min) floor.
	if main.Cursors.Admin != get(ctx, "sync.pull_version") ||
		main.Cursors.Plugins != get(ctx, "sync.plugins_version") ||
		main.Cursors.Stock != get(ctx, "sync.stock_version") {
		d.RequestSyncPull()
	}
	logging.L().Infof("sync link: linked to the main till %s (%s)", main.TillID, main.Version)
	// A link that just came up may have missed nudges: catch the sales
	// copy up from its cursor (ut-docs#5074).
	d.RequestSalesMirrorPull()
}

// recordMainContactIfReplica records sync.last_contact_at and
// sync.last_pull_ok_at (value pullOK) in one transaction, then MarkMainContact,
// only while this till still
// has a sync.primary_url; otherwise data.ErrNotReplica and nothing — neither
// the keys nor the in-memory contact — is recorded (ut-docs#5903).
func recordMainContactIfReplica(ctx context.Context, d *common.Deps, at time.Time, pullOK string) error {
	s := at.UTC().Format(time.RFC3339)
	if err := d.Settings.SetIfReplica(ctx, map[string]string{
		"sync.last_contact_at": s,
		"sync.last_pull_ok_at": pullOK,
	}); err != nil {
		if errors.Is(err, data.ErrNotReplica) {
			return err
		}
		// A real DB failure: the main till did answer, so the in-memory
		// contact is still marked (the previous behaviour); log it.
		logging.L().Warnf("sync pull: record main contact: %v", err)
	}
	d.MarkMainContact(at)
	return nil
}

// linkContactWindow is how long after its last successful pull a linked
// till keeps counting the link as contact: one linked floor plus one
// unlinked interval of grace.
const linkContactWindow = syncPullEveryLinked + syncPullEvery

// refreshLinkContact keeps sync.last_contact_at fresh while linked — with
// the pull at a 5-min floor the sync chip's 90 s freshness window would
// otherwise read "offline" between pulls — but only while the pull itself
// last succeeded within linkContactWindow. ut-docs#807's rule holds: that
// key must never say "healthy" over a pull that keeps failing, and a live
// link over a stuck pull is exactly that case.
func refreshLinkContact(ctx context.Context, d *common.Deps) {
	v, _, _ := d.Settings.Get(ctx, "sync.last_pull_ok_at")
	if !withinLast(strings.TrimSpace(v), linkContactWindow) {
		return
	}
	_ = markLinkContact(ctx, d)
}

// mainPing is what the main till's GET /api/sync/ping told this till.
type mainPing struct {
	Link    int    // the link level it serves (0 when absent: an older main till)
	Version string // its version ("" when absent or not a release number, ut-docs#2738)
	// JournalEpoch and JournalEpochCut are its journal epoch and cut when the
	// main till advertises them (ut-docs#7598); "" otherwise.
	JournalEpoch, JournalEpochCut string
}

// probeLinkLevel asks the main till's GET /api/sync/ping.
func probeLinkLevel(ctx context.Context, client *http.Client, t fleetlink.Target) (mainPing, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(t.BaseURL, "/")+"/api/sync/ping", nil)
	if err != nil {
		return mainPing{}, err
	}
	req.Header.Set("Authorization", "Bearer "+t.Bearer)
	req.Header.Set(orderNoCapsHeader, data.OrderNoLocationCap+" "+data.OptionTaxCodeCap) // ADR-0259, ADR-0294
	resp, err := client.Do(req)
	if err != nil {
		return mainPing{}, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return mainPing{}, fleetlink.ErrUnauthorized
	case resp.StatusCode != http.StatusOK:
		return mainPing{}, errors.New("sync link: ping answered " + resp.Status)
	}
	var out struct {
		Data struct {
			Link            int    `json:"link"`
			Version         string `json:"version"`
			JournalEpoch    string `json:"journal_epoch"`
			JournalEpochCut string `json:"journal_epoch_cut"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out); err != nil {
		return mainPing{}, err
	}
	// Device input: only a release number is kept.
	version := strings.TrimSpace(out.Data.Version)
	if !releaseVersion(version) {
		version = ""
	}
	return mainPing{Link: out.Data.Link, Version: version,
		JournalEpoch:    strings.TrimSpace(out.Data.JournalEpoch),
		JournalEpochCut: strings.TrimSpace(out.Data.JournalEpochCut)}, nil
}

// StartSyncLinkClient runs d.LinkClient until ctx ends, joined by app.Run's
// drain (wg). On a main or standalone till it only re-reads its settings
// every 30 s; on shutdown it says bye and closes the link.
func StartSyncLinkClient(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	if d.LinkClient == nil {
		return
	}
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.syncLinkClient")
		defer wg.Done()
		d.LinkClient.Run(ctx)
	}()
}
