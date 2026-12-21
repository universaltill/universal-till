package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// ut-docs#2742 (ADR-0114 §10): one truthful connectivity indicator on a
// replica — linked / polling / main till not reachable since … — driven by
// the link's presence and the shared PrimaryWatch, and the main till's
// Tills page showing each peer live.

func TestDeriveLinkView(t *testing.T) {
	t0 := time.Date(2026, 9, 25, 10, 0, 0, 0, time.UTC)
	rfc := func(t time.Time) string { return t.Format(time.RFC3339) }
	linked := fleetlink.ClientStatus{Mode: fleetlink.ModeLinked, Linked: true, MainVersion: "1.4.0", LinkedSince: t0}
	for _, c := range []struct {
		name      string
		in        linkInputs
		state     linkState
		since     string
		update    string
		wantEmpty bool
	}{
		{name: "not a replica", in: linkInputs{}, wantEmpty: true},
		{name: "replica without a link client polls", in: linkInputs{Replica: true, ThisVersion: "1.4.0"}, state: linkPolling},
		{name: "older main till: polling", in: linkInputs{Replica: true, HasClient: true,
			Client: fleetlink.ClientStatus{Mode: fleetlink.ModePolling}}, state: linkPolling},
		{name: "still connecting: polling", in: linkInputs{Replica: true, HasClient: true,
			Client: fleetlink.ClientStatus{Mode: fleetlink.ModeConnecting}}, state: linkPolling},
		{name: "linked, same version", in: linkInputs{Replica: true, HasClient: true, Client: linked, ThisVersion: "1.4.0"},
			state: linkLinked},
		// ut-docs#2738: the note compares this till with the follow target
		// (resolved by followTarget) and says whether it installs by itself.
		{name: "linked, main till newer, can follow: updating soon", in: linkInputs{Replica: true, HasClient: true,
			Client: linked, ThisVersion: "1.3.9", Target: "1.4.0", CanFollow: true}, state: linkLinked, update: linkUpdateFollowing},
		{name: "linked, main till newer, cannot follow: update needed", in: linkInputs{Replica: true, HasClient: true,
			Client: linked, ThisVersion: "1.3.9", Target: "1.4.0"}, state: linkLinked, update: linkUpdateManual},
		{name: "polling, main till newer (pinged): the note shows too", in: linkInputs{Replica: true, HasClient: true,
			Client: fleetlink.ClientStatus{Mode: fleetlink.ModePolling}, ThisVersion: "1.3.9", Target: "1.4.0", CanFollow: true},
			state: linkPolling, update: linkUpdateFollowing},
		{name: "linked, this till newer: waiting for the main till", in: linkInputs{Replica: true, HasClient: true,
			Client: linked, ThisVersion: "v1.5.0", Target: "1.4.0"}, state: linkLinked, update: linkMainUpdateWaiting},
		{name: "dev build compares nothing", in: linkInputs{Replica: true, HasClient: true, Client: linked, ThisVersion: "dev", Target: "1.4.0"},
			state: linkLinked},
		{name: "unreachable: no update note", in: linkInputs{Replica: true, WatchUnreachable: true, WatchSince: rfc(t0),
			ThisVersion: "1.3.9", Target: "1.4.0", CanFollow: true}, state: linkUnreachable, since: rfc(t0)},
		{name: "link lost, nothing heard since: unreachable at once", in: linkInputs{Replica: true, HasClient: true,
			Client:      fleetlink.ClientStatus{Mode: fleetlink.ModeConnecting, LostAt: t0.Add(30 * time.Second)},
			LastContact: rfc(t0)}, state: linkUnreachable, since: rfc(t0.Add(30 * time.Second))},
		{name: "a pull that finished between the last frame and noticing the loss proves nothing", in: linkInputs{
			Replica: true, HasClient: true,
			Client:      fleetlink.ClientStatus{Mode: fleetlink.ModeConnecting, LostAt: t0, LostSeen: t0.Add(12 * time.Second)},
			LastContact: rfc(t0.Add(time.Second))}, state: linkUnreachable, since: rfc(t0)},
		{name: "link lost but a pull reached the main till since: polling", in: linkInputs{Replica: true, HasClient: true,
			Client:      fleetlink.ClientStatus{Mode: fleetlink.ModeConnecting, LostAt: t0},
			LastContact: rfc(t0.Add(2 * time.Second))}, state: linkPolling},
		{name: "watch says unreachable: since the later of last contact and last frame", in: linkInputs{Replica: true,
			HasClient: true, Client: fleetlink.ClientStatus{Mode: fleetlink.ModeConnecting, LostAt: t0.Add(5 * time.Second)},
			WatchUnreachable: true, WatchSince: rfc(t0), LastContact: rfc(t0)},
			state: linkUnreachable, since: rfc(t0.Add(5 * time.Second))},
		{name: "watch says unreachable, no link ever", in: linkInputs{Replica: true, WatchUnreachable: true, WatchSince: rfc(t0)},
			state: linkUnreachable, since: rfc(t0)},
		{name: "watch unreachable wins over a stale linked flag", in: linkInputs{Replica: true, HasClient: true,
			Client: fleetlink.ClientStatus{Mode: fleetlink.ModeLinked}, WatchUnreachable: true, WatchSince: rfc(t0)},
			state: linkUnreachable, since: rfc(t0)},
		// Independent review (Fable 5.1): a replica restarted while its main
		// till is down has no in-process loss to go on (LostAt is zero) and
		// the pull loop's first tick is 30 s away — the same "already
		// unreachable at launch" rule PrimaryWatch applies (one failure +
		// a last contact older than its window) applies to a failed dial.
		{name: "restart while the main till is down: a failed dial and a stale last contact read unreachable at once",
			in: linkInputs{Replica: true, HasClient: true,
				Client:      fleetlink.ClientStatus{Mode: fleetlink.ModeConnecting, FailedAt: t0.Add(100 * time.Second)},
				LastContact: rfc(t0), Now: t0.Add(100 * time.Second)},
			state: linkUnreachable, since: rfc(t0)},
		{name: "a failed dial with a recent last contact: polling (the main till may just be restarting)",
			in: linkInputs{Replica: true, HasClient: true,
				Client:      fleetlink.ClientStatus{Mode: fleetlink.ModeConnecting, FailedAt: t0.Add(10 * time.Second)},
				LastContact: rfc(t0), Now: t0.Add(10 * time.Second)},
			state: linkPolling},
		{name: "a failed dial and no contact ever: unreachable, no since",
			in: linkInputs{Replica: true, HasClient: true,
				Client: fleetlink.ClientStatus{Mode: fleetlink.ModeConnecting, FailedAt: t0}, Now: t0},
			state: linkUnreachable},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := deriveLinkView(c.in)
			if c.wantEmpty {
				if v.State != linkNone {
					t.Fatalf("view = %+v, want no chip", v)
				}
				return
			}
			if v.State != c.state || v.Since != c.since || v.Update != c.update {
				t.Fatalf("view = %+v, want state %q since %q update %q", v, c.state, c.since, c.update)
			}
		})
	}
}

func renderChip(t *testing.T, v linkView) string {
	t.Helper()
	chdirRoot(t)
	rec := httptest.NewRecorder()
	renderLinkChip(v)(rec, httptest.NewRequest(http.MethodGet, "/ui/main-till-status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	return rec.Body.String()
}

// Each state renders its own words, colour hook and data-link-state; none
// relies on colour alone, and each is a real link into the Tills & devices tree (no hover on a
// touchscreen).
func TestLinkChip_RendersEachState(t *testing.T) {
	since := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	for _, c := range []struct {
		name  string
		v     linkView
		want  []string
		avoid []string
	}{
		{"linked", linkView{State: linkLinked},
			[]string{`data-link-state="linked"`, "sb-link is-linked", "Main till linked", `href="/settings#settings-tills-others"`},
			[]string{"not reachable", "Update waiting"}},
		{"polling", linkView{State: linkPolling},
			[]string{`data-link-state="polling"`, "sb-link is-polling", "Main till: polling", `href="/settings#settings-tills-others"`},
			[]string{"not reachable", "linked"}},
		{"unreachable since", linkView{State: linkUnreachable, Since: since},
			[]string{`data-link-state="unreachable"`, "sb-link is-unreachable", "sb-main-till", "Main till not reachable since", "selling offline"},
			[]string{"Main till linked"}},
		{"unreachable, never reached", linkView{State: linkUnreachable},
			[]string{`data-link-state="unreachable"`, "Main till not reachable — selling offline"}, nil},
		{"unreachable with plugin updates waiting", linkView{State: linkUnreachable, PluginsWaiting: true},
			[]string{"plugin updates wait for it"}, nil},
		// ut-docs#2738: short chip text, the explanation in the hint.
		{"following the main till", linkView{State: linkLinked, Update: linkUpdateFollowing, Target: "1.4.0"},
			[]string{`data-link-state="linked"`, "Updating to v1.4.0 soon", "updates itself to match the main till when no sale is open", `href="/settings#settings-tills-others"`},
			[]string{"Waiting for the main till", "needed", "Update waiting"}},
		{"polling and following", linkView{State: linkPolling, Update: linkUpdateFollowing, Target: "1.4.0"},
			[]string{`data-link-state="polling"`, "Main till: polling", "Updating to v1.4.0 soon"}, nil},
		{"manual update needed", linkView{State: linkLinked, Update: linkUpdateManual, Target: "1.4.0"},
			[]string{`data-link-state="linked"`, "Update to v1.4.0 needed", "The main till runs v1.4.0. Install it on this till in Settings",
				`href="/settings#settings-update"`},
			[]string{"soon", "Update waiting", `href="/tills`}},
		// ut-docs#5162: a restored copy has no bearer; a notice, not a modal.
		{"restored copy: join again", linkView{State: linkRejoin},
			[]string{`data-link-state="rejoin"`, "Join the main till again", "This till no longer uses its old connection", `href="/settings#settings-tills-shop"`, "is-unreachable"},
			[]string{"polling", "not reachable", "<dialog"}},
		{"waiting for the main till to update", linkView{State: linkLinked, Update: linkMainUpdateWaiting},
			[]string{"Waiting for the main till to update"}, []string{"Update waiting", "soon", "needed"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := renderChip(t, c.v)
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in %s", w, got)
				}
			}
			for _, a := range c.avoid {
				if strings.Contains(got, a) {
					t.Errorf("unexpected %q in %s", a, got)
				}
			}
		})
	}
	if got := renderChip(t, linkView{}); strings.TrimSpace(got) != "" {
		t.Fatalf("not a replica rendered %q, want nothing", got)
	}
}

func getLinkChip(t *testing.T, mux *http.ServeMux) string {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/main-till-status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("chip status %d", rec.Code)
	}
	return rec.Body.String()
}

// End to end against the real link: the chip reads "linked" while the main
// till's frames arrive and turns to "not reachable" within one presence
// window of them stopping — not after the pull loop's three failed ticks.
// The outage logs exactly one WARN however many ticks fail (#2719).
func TestLinkChip_FollowsTheRealLinkAndWarnsOncePerOutage(t *testing.T) {
	f := newSyncLinkFixture(t)
	tillID := f.enrol(t, "Till 2", "token-abc")
	proxy := newTCPProxy(t, f.srv.Listener.Addr().String())
	opts := fastLinkClientOptions()
	opts.PeerTimeout = 400 * time.Millisecond
	opts.BackoffMin, opts.BackoffMax = time.Minute, time.Minute // stay down once lost
	replica := linkReplica(t, proxy.url(), tillID, opts)
	replica.PrimaryWatch = discovery.NewPrimaryWatch(replica.Settings, func(context.Context, time.Duration) ([]discovery.Candidate, error) {
		return nil, nil // the main till is nowhere on the network
	})
	mux := http.NewServeMux()
	registerMainTillStatus(mux, replica)
	pulls := runReplica(t, replica, time.Hour, time.Hour)

	if !waitFor(t, 3*time.Second, func() bool { return replica.LinkClient.Linked() && pulls.Load() >= 1 }) {
		t.Fatal("never linked")
	}
	if chip := getLinkChip(t, mux); !strings.Contains(chip, `data-link-state="linked"`) {
		t.Fatalf("linked replica chip = %s", chip)
	}

	logging.ResetRecent()
	proxy.frozen.Store(true)
	start := time.Now()
	if !waitFor(t, 3*time.Second, func() bool {
		return strings.Contains(getLinkChip(t, mux), `data-link-state="unreachable"`)
	}) {
		t.Fatalf("chip never turned after the main till went silent: %s (inputs %+v)", getLinkChip(t, mux), linkInputsOf(t.Context(), replica))
	}
	if took := time.Since(start); took > opts.PeerTimeout+time.Second {
		t.Fatalf("chip turned after %v, want about one presence window (%v)", took, opts.PeerTimeout)
	}
	if chip := getLinkChip(t, mux); !strings.Contains(chip, "Main till not reachable since") {
		t.Fatalf("unreachable chip has no time: %s", chip)
	}

	// The pull loop keeps failing tick after tick: still one WARN.
	client := &http.Client{Timeout: 100 * time.Millisecond}
	for range 5 {
		syncPullTick(t.Context(), replica, client, func(context.Context) {})
	}
	warns := 0
	for _, p := range logging.Recent() {
		if strings.Contains(p.Msg, "main till unreachable") {
			warns++
		}
	}
	if warns != 1 {
		t.Fatalf("%d WARNs for one outage, want exactly 1: %+v", warns, logging.Recent())
	}
	if !heartbeatReportsProblem(t, replica, "main till unreachable") {
		t.Fatalf("an ongoing outage is missing from the heartbeat's problems: %+v", collectProblems(t.Context(), replica))
	}

	// ut-docs#2798: the main till answers again — the next heartbeat no
	// longer reports the outage (my.'s "Attention needed" clears), though
	// the line stays in the log history.
	proxy.frozen.Store(false)
	syncPullTick(t.Context(), replica, client, func(context.Context) {})
	if heartbeatReportsProblem(t, replica, "main till unreachable") {
		t.Fatalf("a recovered outage is still reported as a problem: %+v", collectProblems(t.Context(), replica))
	}
	kept := false
	for _, p := range logging.Recent() {
		kept = kept || (strings.Contains(p.Msg, "main till unreachable") && p.Resolved)
	}
	if !kept {
		t.Fatalf("the resolved outage line left the log history: %+v", logging.Recent())
	}
}

// ut-docs#4422: a main till that shuts down cleanly says bye, and the
// chip read "polling" for a minute (PrimaryWatch's window) on the Tester's
// two-till pairing, where a crash turned it in two seconds. A bye that
// isn't followed by the main till coming back within one presence window
// reads as unreachable since the bye.
func TestLinkChip_CleanShutdownTurnsWithinOnePresenceWindow(t *testing.T) {
	f := newSyncLinkFixture(t)
	tillID := f.enrol(t, "Till 2", "token-abc")
	opts := fastLinkClientOptions()
	opts.PeerTimeout = 400 * time.Millisecond
	replica := linkReplica(t, f.srv.URL, tillID, opts)
	mux := http.NewServeMux()
	registerMainTillStatus(mux, replica)
	pulls := runReplica(t, replica, time.Hour, time.Hour)

	if !waitFor(t, 3*time.Second, func() bool { return replica.LinkClient.Linked() && pulls.Load() >= 1 }) {
		t.Fatal("never linked")
	}

	start := time.Now()
	f.dp.Link.Close() // the main till's clean shutdown: bye on every link …
	f.srv.Close()     // … then its process is gone
	if !waitFor(t, 3*time.Second, func() bool {
		return strings.Contains(getLinkChip(t, mux), `data-link-state="unreachable"`)
	}) {
		t.Fatalf("chip never turned after a clean shutdown: %s (inputs %+v)", getLinkChip(t, mux), linkInputsOf(t.Context(), replica))
	}
	// 2 s of slack: a retry probe that lands between the two closes above
	// relinks once before the server goes (independent review).
	if took := time.Since(start); took < opts.PeerTimeout || took > opts.PeerTimeout+2*time.Second {
		t.Fatalf("chip turned after %v, want about one presence window (%v)", took, opts.PeerTimeout)
	}
	if chip := getLinkChip(t, mux); !strings.Contains(chip, "Main till not reachable since") {
		t.Fatalf("unreachable chip has no time: %s", chip)
	}
}

func heartbeatReportsProblem(t *testing.T, d *common.Deps, substr string) bool {
	t.Helper()
	for _, p := range collectProblems(t.Context(), d) {
		if msg, _ := p["msg"].(string); strings.Contains(msg, substr) {
			return true
		}
	}
	return false
}

func TestLinkChip_EmptyOnAMainTill(t *testing.T) {
	f := newSyncLinkFixture(t)
	mux := http.NewServeMux()
	registerMainTillStatus(mux, f.dp)
	if chip := getLinkChip(t, mux); strings.TrimSpace(chip) != "" {
		t.Fatalf("a main till rendered a link chip: %q", chip)
	}
}

func getRoster(t *testing.T, mux *http.ServeMux, role string) *httptest.ResponseRecorder {
	t.Helper()
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/tills/section/others", nil), auth.User{ID: "u1", Role: role})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// The main till's Tills page: each enrolled till live — link up/down, role,
// version against the main till's, update state, queue, TLS pin.
func TestTillsRoster_ShowsEachPeerLive(t *testing.T) {
	f := newSyncLinkFixture(t)
	linkedID := f.enrol(t, "Counter", "token-abc")
	f.enrol(t, "Back room", "token-def")

	replica := linkReplica(t, f.srv.URL, linkedID, fastLinkClientOptions())
	runReplica(t, replica, time.Hour, time.Hour)
	if !waitFor(t, 3*time.Second, func() bool {
		r, ok := f.dp.Link.Report(linkedID)
		return replica.LinkClient.Linked() && ok && r.UpdateState == "idle"
	}) {
		t.Fatal("replica never linked and reported")
	}

	rec := getRoster(t, f.mux, "manager")
	if rec.Code != http.StatusOK {
		t.Fatalf("roster = %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	counter := rowOf(t, body, "Counter")
	for _, w := range []string{`data-link="up"`, "Linked", "Additional till", "TLS not pinned"} {
		if !strings.Contains(counter, w) {
			t.Errorf("Counter row missing %q: %s", w, counter)
		}
	}
	back := rowOf(t, body, "Back room")
	if !strings.Contains(back, `data-link="down"`) || !strings.Contains(back, "Not linked") {
		t.Errorf("Back room row should read not linked: %s", back)
	}

	if rec := getRoster(t, f.mux, "cashier"); rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "Counter") {
		t.Fatal("a cashier read the till roster")
	}
}

// Independent review (Fable 5.1): the main till's Tills PAGE polls (since
// ut-docs#7304 tills-tree.js reloads the whole tree from data-tills-poll;
// its PIN/focus guard is pinned in tills_poll_7304_test.go) — but not while the operator's focus is inside it (a keyboard user
// who tabbed onto Revoke would lose it at the next swap, ut-docs#826's
// lesson) — and ENROLLED / LAST SEEN share one locale-aware format:
// tills.enrolled_at defaults to SQLite's own "YYYY-MM-DD HH:MM:SS" layout,
// which used to render raw next to a localised last_seen_at.
func TestTillsPage_PollsRosterUnlessFocusedAndFormatsBothDates(t *testing.T) {
	f := newSyncLinkFixture(t)
	f.enrol(t, "Counter", "token-abc")
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/tills/section/others", nil), auth.User{ID: "u1", Role: "manager"})
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tills = %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, w := range []string{`data-tills-poll="10"`} {
		if !strings.Contains(body, w) {
			t.Errorf("Tills page missing %q in its roster poll", w)
		}
	}
	if m := regexp.MustCompile(`\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}`).FindString(rowOf(t, body, "Counter")); m != "" {
		t.Errorf("enrolled_at rendered raw (%q), want the till's locale-aware datetime like LAST SEEN", m)
	}
}

// rowOf returns the <tr> holding name.
func rowOf(t *testing.T, body, name string) string {
	t.Helper()
	i := strings.Index(body, name)
	if i < 0 {
		t.Fatalf("no row for %q in %s", name, body)
	}
	start := strings.LastIndex(body[:i], "<tr")
	end := strings.Index(body[i:], "</tr>")
	if start < 0 || end < 0 {
		t.Fatalf("no <tr> around %q", name)
	}
	return body[start : i+end]
}

func TestTillPeerView_VersionAndUpdateState(t *testing.T) {
	now := time.Now()
	fresh := fleetlink.PeerInfo{TillID: "a", HasHello: true, Hello: fleetlink.Hello{Role: "replica", Version: "1.2.0"},
		LastFrame: now, HasReport: true, Report: fleetlink.Report{Version: "1.2.0", UpdateState: "failed:checksum", PushQueueDepth: 2}}
	v := tillPeerViewOf(fresh, "1.3.0", now)
	if !v.Linked || v.Role != "replica" || v.VersionCmp != "older" || v.UpdateState != "failed" || v.UpdateCode != "checksum" || v.QueueDepth != 2 {
		t.Fatalf("view = %+v", v)
	}
	stale := fresh
	stale.LastFrame = now.Add(-13 * time.Second)
	if tillPeerViewOf(stale, "1.3.0", now).Linked {
		t.Fatal("a peer silent for 13 s is not linked (ADR-0114 §4)")
	}
	if got := tillPeerViewOf(fresh, "1.2.0", now).VersionCmp; got != "same" {
		t.Fatalf("same version compared as %q", got)
	}
	if got := tillPeerViewOf(fresh, "dev", now).VersionCmp; got != "" {
		t.Fatalf("a dev build compared as %q", got)
	}
	weird := fresh
	weird.Report.UpdateState = "<script>"
	if got := tillPeerViewOf(weird, "1.2.0", now).UpdateState; got != "" {
		t.Fatalf("an unknown update state from a peer passed through as %q", got)
	}
}

// ut-docs#2915: the link's loss times and this process's last contact are
// ordered on the monotonic clock, so a wall-clock step between them (an NTP
// correction, a Pi without an RTC setting its clock after boot) cannot flip
// the chip. LastContact is what sync.last_contact_at holds — the contact's
// own wall clock, stepped with it.
func TestDeriveLinkView_WallStepBetweenLossAndContact(t *testing.T) {
	rfc := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	base := time.Now()
	lostAt, seen := base, base.Add(12*time.Second)

	// The clock steps back an hour after the loss is noticed; a pull then
	// reaches the main till. Its stored wall time reads before the loss.
	after := testsupport.WallStepped(seen.Add(2*time.Second), -time.Hour)
	// The clock was an hour ahead when the last pull landed, and is
	// corrected before the loss. That contact's wall time reads after it.
	before := testsupport.WallStepped(base.Add(-5*time.Second), time.Hour)

	lost := fleetlink.ClientStatus{Mode: fleetlink.ModeConnecting, LostAt: lostAt, LostSeen: seen}
	for _, c := range []struct {
		name  string
		in    linkInputs
		state linkState
		since string
	}{
		{name: "clock stepped back, a pull reached the main till after the loss: polling",
			in: linkInputs{Replica: true, HasClient: true, Client: lost,
				Contact: after, LastContact: rfc(after), Now: seen.Add(3 * time.Second)},
			state: linkPolling},
		{name: "clock stepped back before the loss, nothing heard since: unreachable",
			in: linkInputs{Replica: true, HasClient: true, Client: lost,
				Contact: before, LastContact: rfc(before), Now: seen.Add(time.Second)},
			state: linkUnreachable, since: rfc(lostAt)},
		{name: "watch unreachable, contact after the last frame: since that contact",
			in: linkInputs{Replica: true, HasClient: true, Client: lost,
				WatchUnreachable: true, WatchSince: rfc(after),
				Contact: after, LastContact: rfc(after), Now: seen.Add(time.Minute)},
			state: linkUnreachable, since: rfc(after)},
		{name: "watch unreachable, contact before the last frame: since the last frame",
			in: linkInputs{Replica: true, HasClient: true, Client: lost,
				WatchUnreachable: true, WatchSince: rfc(before),
				Contact: before, LastContact: rfc(before), Now: seen.Add(time.Minute)},
			state: linkUnreachable, since: rfc(lostAt)},
		{name: "clock stepped forward after a recent contact, a dial fails: polling",
			in: linkInputs{Replica: true, HasClient: true,
				Client:      fleetlink.ClientStatus{Mode: fleetlink.ModeConnecting, FailedAt: base},
				Contact:     testsupport.WallStepped(base.Add(-10*time.Second), -time.Hour),
				LastContact: rfc(testsupport.WallStepped(base.Add(-10*time.Second), -time.Hour)),
				Now:         base},
			state: linkPolling},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := deriveLinkView(c.in)
			if v.State != c.state || v.Since != c.since {
				t.Fatalf("view = %+v, want state %q since %q", v, c.state, c.since)
			}
		})
	}
}

// ut-docs#2915: a successful pull records this process's monotonic contact
// along with sync.last_contact_at, and the chip's inputs carry it.
func TestSyncPull_RecordsMonotonicMainContact(t *testing.T) {
	primary := newPullTestPrimary(t)
	replica := newPullTestReplica(t, primary.server.URL)
	ctx := context.Background()
	if !replica.MainContact().IsZero() {
		t.Fatal("a fresh till already has a main-till contact")
	}
	before := time.Now()
	syncPullTick(ctx, replica, &http.Client{Timeout: 5 * time.Second}, func(context.Context) {})
	got := replica.MainContact()
	if got.Before(before) || !strings.Contains(got.String(), "m=") {
		t.Fatalf("MainContact = %v, want a monotonic time after %v", got, before)
	}
	if want := got.UTC().Format(time.RFC3339); settingOf(t, replica, "sync.last_contact_at") != want {
		t.Fatalf("sync.last_contact_at = %q, want %q", settingOf(t, replica, "sync.last_contact_at"), want)
	}
	if in := linkInputsOf(ctx, replica); !in.Contact.Equal(got) {
		t.Fatalf("linkInputsOf Contact = %v, want %v", in.Contact, got)
	}
}

// Independent review of ut-docs#2915: the pull's contact is the moment the
// main till answered the admin request, not when the tick finished — a
// pull whose follow-up requests hang while the link's loss is noticed must
// not count as contact after that loss.
func TestSyncPull_ContactIsTheAdminAnswerNotTheTickEnd(t *testing.T) {
	primary := newPullTestPrimary(t)
	var firstFollowUp time.Time
	stalling := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The cloud-links poll (ut-docs#7183) deliberately runs BEFORE the
		// admin request, so it is not a follow-up.
		if !strings.HasPrefix(r.URL.Path, "/api/sync/admin") && r.URL.Path != "/api/sync/cloud-links" {
			if firstFollowUp.IsZero() {
				firstFollowUp = time.Now()
			}
			time.Sleep(150 * time.Millisecond)
		}
		primary.server.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(stalling.Close)
	replica := newPullTestReplica(t, stalling.URL)
	syncPullTick(t.Context(), replica, &http.Client{Timeout: 5 * time.Second}, func(context.Context) {})
	got := replica.MainContact()
	if got.IsZero() || firstFollowUp.IsZero() {
		t.Fatalf("contact %v, first follow-up request %v: want both", got, firstFollowUp)
	}
	if !got.Before(firstFollowUp) {
		t.Fatalf("contact recorded at %v, after the follow-up requests began (%v)", got, firstFollowUp)
	}
}

// ut-docs#5162: a restored copy keeps sync.primary_url but not its bearer or
// till id. Every link rule below "has a main till" is moot without them.
func TestDeriveLinkView_UnpairedReplicaIsRejoin(t *testing.T) {
	linked := fleetlink.ClientStatus{Mode: fleetlink.ModeLinked, Linked: true}
	for name, in := range map[string]linkInputs{
		"plain":                   {Replica: true, Unpaired: true},
		"even with a stale link":  {Replica: true, Unpaired: true, HasClient: true, Client: linked},
		"even if the watch fired": {Replica: true, Unpaired: true, WatchUnreachable: true, WatchSince: "2026-09-25T10:00:00Z"},
	} {
		if v := deriveLinkView(in); v.State != linkRejoin {
			t.Errorf("%s: state = %q, want %q", name, v.State, linkRejoin)
		}
	}
	if v := deriveLinkView(linkInputs{Unpaired: true}); v.State != linkNone {
		t.Errorf("a main till is never 'rejoin', got %q", v.State)
	}
	if v := deriveLinkView(linkInputs{Replica: true}); v.State == linkRejoin {
		t.Error("a paired replica must not read 'rejoin'")
	}
}

func TestLinkInputsOf_UnpairedWhenBearerOrTillIDMissing(t *testing.T) {
	for name, c := range map[string]struct {
		bearer, tillID string
		want           bool
	}{
		"both":         {"b", "t", false},
		"no bearer":    {"", "t", true},
		"no till id":   {"b", "", true},
		"neither":      {"", "", true},
		"blank bearer": {"  ", "t", true},
	} {
		f := newSyncLinkFixture(t)
		ctx := t.Context()
		_ = f.dp.Settings.Set(ctx, "sync.primary_url", "http://primary.example")
		_ = f.dp.Settings.Set(ctx, "sync.bearer", c.bearer)
		_ = f.dp.Settings.Set(ctx, "sync.till_id", c.tillID)
		if got := linkInputsOf(ctx, f.dp).Unpaired; got != c.want {
			t.Errorf("%s: Unpaired = %v, want %v", name, got, c.want)
		}
	}
}
