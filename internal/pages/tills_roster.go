package pages

import (
	"context"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The main till's Tills page, live (ADR-0114 §10, ut-docs#2742): each
// enrolled till's link up/down, role, version against the main till's,
// update state, push-queue depth and TLS pin, from the link hub's in-memory
// hellos and reports. The roster re-renders itself every 10 s through GET
// /ui/tills/roster — only that table is swapped, never the page. Bounded:
// one row per enrolled till, link data for at most MaxConns live links.

// tillPeerView is one till's link as the roster shows it.
type tillPeerView struct {
	Linked      bool
	Role        string // "replica" | "satellite" | "" (unknown)
	Version     string
	VersionCmp  string // "same" | "older" | "newer" | "" (not comparable)
	UpdateState string // "idle" | "waiting-safe-moment" | "downloading" | "manual" (failed:unsupported) | "failed" | ""
	UpdateCode  string // the failed:<code> detail, sanitised
	// CanUpdateNow offers "Update now" (ut-docs#2945): linked, behind this
	// till, and not already installing, waiting or needing the installer.
	CanUpdateNow bool
	HasReport    bool
	QueueDepth   int
	TLSPinned    bool
}

// tillRosterRow is an enrolled till plus, on a main till, its link.
type tillRosterRow struct {
	data.TillRow
	Link *tillPeerView // nil where this till has no link hub to ask (a replica)
}

// tillPeerViewOf turns the hub's snapshot of one link into the roster's
// view. Everything a peer sent is treated as untrusted display data: role
// and update state are mapped onto known values, the failure code
// restricted to a short [a-z0-9_-] token.
func tillPeerViewOf(p fleetlink.PeerInfo, mainVersion string, now time.Time) tillPeerView {
	v := tillPeerView{
		Linked: p.HasHello && now.Sub(p.LastFrame) <= fleetlink.DefaultConfig().PeerTimeout,
	}
	if p.HasHello {
		switch p.Hello.Role {
		case "replica", "satellite":
			v.Role = p.Hello.Role
		}
		v.Version = p.Hello.Version
	}
	if p.HasReport {
		v.HasReport = true
		v.QueueDepth = p.Report.PushQueueDepth
		v.TLSPinned = p.Report.TLSPinned
		if p.Report.Version != "" {
			v.Version = p.Report.Version
		}
		state, code, _ := strings.Cut(p.Report.UpdateState, ":")
		switch state {
		case "idle", "waiting-safe-moment", "downloading":
			v.UpdateState = state
		case "failed":
			v.UpdateState, v.UpdateCode = state, safeToken(code, 32)
			if v.UpdateCode == "unsupported" {
				// That till can't replace itself (ut-docs#2945): it needs
				// the installer, so no retry button.
				v.UpdateState, v.UpdateCode = "manual", ""
			}
		}
	}
	if releaseVersion(v.Version) && releaseVersion(mainVersion) {
		switch linkUpdateNote(v.Version, mainVersion, false) {
		case linkUpdateFollowing, linkUpdateManual:
			v.VersionCmp = "older"
		case linkMainUpdateWaiting:
			v.VersionCmp = "newer"
		default:
			v.VersionCmp = "same"
		}
	}
	switch v.UpdateState {
	case "downloading", "waiting-safe-moment", "manual":
	default:
		v.CanUpdateNow = v.Linked && v.VersionCmp == "older"
	}
	return v
}

// safeToken keeps only [a-z0-9_-], at most n bytes.
func safeToken(s string, n int) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if b.Len() >= n {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// mainTillDiscoveryID is the id the LAN scan shows for the main till
// (ut-docs#1294): this till's own discovery id on a main till (minted if
// absent — the advertiser broadcasts the same value), the proven
// sync.primary_till_id on a joined till (never minted, never the shop-wide
// lan_discovery copy). "" when unknown or unreadable.
func mainTillDiscoveryID(ctx context.Context, d *common.Deps, primaryURL string) string {
	var id string
	var err error
	if primaryURL == "" {
		id, err = discoveryTillID(ctx, data.NewSettingsRepo(d.Db))
	} else {
		id, _, err = d.Settings.Get(ctx, discovery.PrimaryTillIDSettingKey)
	}
	if err != nil {
		log.Printf("tills: discovery id unavailable: %v", err)
		return ""
	}
	return strings.TrimSpace(id)
}

// tillsRosterData is what tills_roster.html renders, for both the page and
// the poll.
func tillsRosterData(ctx context.Context, d *common.Deps, w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	list, err := data.NewTillsRepo(d.Db).ListTills(ctx)
	if err != nil {
		return nil, err
	}
	// The primary's own name (ut-docs#396's till.name setting): shown on
	// this page regardless of role. till.name is not per-till, so on a
	// replica it is the main till's name synced down (ut-docs#405).
	primaryURL := d.SyncPrimaryURL(ctx)
	var thisTillID, primaryLastContact string
	if primaryURL != "" {
		thisTillID, _, _ = d.Settings.Get(ctx, "sync.till_id")
		primaryLastContact, _, _ = d.Settings.Get(ctx, "sync.last_contact_at")
	}
	// Link data lives on the main till's hub only; a replica's roster is a
	// synced copy with nothing live to say about its siblings.
	linkInfo := primaryURL == "" && d.Link != nil
	peers := map[string]fleetlink.PeerInfo{}
	if linkInfo {
		for _, p := range d.Link.Peers() {
			peers[p.TillID] = p
		}
	}
	now := time.Now()
	rows := make([]tillRosterRow, 0, len(list))
	for _, t := range list {
		row := tillRosterRow{TillRow: t}
		if linkInfo {
			v := tillPeerViewOf(peers[t.ID], buildinfo.Version, now)
			row.Link = &v
		}
		rows = append(rows, row)
	}
	locale := httpx.ResolveLocale(w, r)
	return map[string]any{
		"Tills":               rows,
		"PrimaryTillName":     tillNameOrDefault(ctx, d, locale),
		"SyncPrimary":         primaryURL,
		"MainTillDiscoveryID": mainTillDiscoveryID(ctx, d, primaryURL), // ut-docs#1294
		"ThisTillID":          thisTillID,
		"PrimaryLastContact":  primaryLastContact,
		"LinkInfo":            linkInfo,
		"MainVersion":         buildinfo.Version,
		// ut-docs#2895: this till's own ADR-0117 realtime socket to the
		// cloud — a different link than the LAN roster above, shown
		// whether or not this till is the main till (Show is false only
		// when the shop has no cloud enrolment at all).
		"CloudLink": cloudLinkRowFor(ctx, d, locale),
		// ut-docs#4423: the main till's LAN TLS key and its "Change
		// network key" action, only where the link roster is (main till)
		// and the LAN port serves TLS.
		"NetworkKey": networkKeyView(linkInfo),
	}, nil
}

// registerTillsRoster: GET /ui/tills/roster, the Tills page's roster table,
// polled every 10 s on a main till. Same gate as the page.
func registerTillsRoster(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /ui/tills/roster", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "sync_management") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		m, err := tillsRosterData(r.Context(), d, w, r)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "sync.error.server", "tills_roster", err)
			return
		}
		// ut-docs#7097: the same rule as the Other tills section: a till Old
		// entries lists is not repeated here. Cached read, never a fetch.
		if o, oerr := tillsOthersView(r.Context(), d, m, false, false); oerr == nil && o.CloudOK {
			m["Tills"] = withoutOldEntries(asTills(m["Tills"]), oldEntriesFrom(o))
		}
		httpx.RenderPartial("ui/partials/tills_roster.html", m)(w, r)
	})
}

// networkKeyRow is the Tills page's network key line (ut-docs#4423).
type networkKeyRow struct {
	Show    bool
	Pending bool // a rotation is under way: linked tills are switching over
}

func networkKeyView(linkInfo bool) networkKeyRow {
	c := lantls.Serving()
	if !linkInfo || c == nil {
		return networkKeyRow{}
	}
	return networkKeyRow{Show: true, Pending: c.NextPin() != ""}
}
