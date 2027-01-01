package auth

import (
	"context"
	"database/sql"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// ut-docs#2901: a till left untouched on any base.html page must still
// idle-lock. Timer-driven polls are resolved without touching last_seen_at;
// only a real request (or the real-input heartbeat) extends the session.

// backgroundPollPathList is backgroundPollPaths' keys, sorted.
func backgroundPollPathList() []string {
	out := make([]string, 0, len(backgroundPollPaths))
	for p := range backgroundPollPaths {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func lastSeenAgo(t *testing.T, db *sql.DB) time.Duration {
	t.Helper()
	var s string
	if err := db.QueryRow(`SELECT last_seen_at FROM sessions`).Scan(&s); err != nil {
		t.Fatalf("read last_seen: %v", err)
	}
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse last_seen %q: %v", s, err)
	}
	return time.Since(ts)
}

func pollRig(t *testing.T) (*sql.DB, http.Handler, string) {
	t.Helper()
	db := openAuthTestDB(t)
	seedOperator(t, db, "op1", "cashier", "1234")
	svc := NewService(db)
	svc.SetIdleLockMinutes(10)
	token := loginFor(t, svc, "1234")
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), svc)
	return db, h, token
}

func htmxGet(h http.Handler, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: CookieName, Value: token})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestBackgroundPollsNeverExtendTheSession(t *testing.T) {
	db, h, token := pollRig(t)
	paths := backgroundPollPathList()
	if len(paths) == 0 {
		t.Fatal("no background poll paths registered")
	}
	// Nine minutes untouched, then every poller fires several times (a
	// sale screen polls every 3-5 s): all served, none moves last_seen.
	setLastSeen(t, db, 9*time.Minute)
	for round := 0; round < 3; round++ {
		for _, p := range paths {
			if rec := htmxGet(h, p+"?v=1", token); rec.Code != http.StatusOK {
				t.Fatalf("poll %s inside the window: got %d, want 200", p, rec.Code)
			}
		}
	}
	if ago := lastSeenAgo(t, db); ago < 9*time.Minute-5*time.Second {
		t.Fatalf("background polls extended the session: last_seen %v ago, want ~9m", ago)
	}
	// Past the window the next poll finds the session revoked and sends
	// the page to the keypad.
	setLastSeen(t, db, 11*time.Minute)
	rec := htmxGet(h, "/ui/buttons/version", token)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("HX-Redirect") != "/login" {
		t.Fatalf("poll past the window: got %d HX-Redirect=%q, want 401 /login", rec.Code, rec.Header().Get("HX-Redirect"))
	}
	// And stays locked: no other poll (or a real request) revives it.
	setLastSeen(t, db, 0)
	if rec := htmxGet(h, "/", token); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session answered %d on a real request", rec.Code)
	}
}

func TestRealRequestStillExtendsTheSession(t *testing.T) {
	for _, p := range []string{"/", "/ui/buttons", "/api/window/input-heartbeat", "/settings"} {
		db, h, token := pollRig(t)
		setLastSeen(t, db, 9*time.Minute)
		if rec := htmxGet(h, p, token); rec.Code != http.StatusOK {
			t.Fatalf("%s: got %d", p, rec.Code)
		}
		if ago := lastSeenAgo(t, db); ago > time.Minute {
			t.Errorf("%s did not extend the session: last_seen %v ago", p, ago)
		}
	}
}

func TestResolveNoTouch(t *testing.T) {
	db := openAuthTestDB(t)
	seedOperator(t, db, "op1", "cashier", "1234")
	svc := NewService(db)
	svc.SetIdleLockMinutes(10)
	var locked string
	svc.SetIdleLockAudit(func(_ context.Context, userID string) { locked = userID })
	token := loginFor(t, svc, "1234")

	setLastSeen(t, db, 9*time.Minute)
	if u, ok := svc.ResolveNoTouch(context.Background(), token); !ok || u.ID != "op1" {
		t.Fatalf("inside the window: got %+v %v", u, ok)
	}
	if ago := lastSeenAgo(t, db); ago < 9*time.Minute-5*time.Second {
		t.Fatalf("ResolveNoTouch wrote last_seen (%v ago)", ago)
	}
	setLastSeen(t, db, 11*time.Minute)
	if _, ok := svc.ResolveNoTouch(context.Background(), token); ok {
		t.Fatal("ResolveNoTouch must still revoke an idle session")
	}
	if locked != "op1" {
		t.Errorf("idle-lock audit got %q, want op1", locked)
	}
}

// pollerTag finds an element whose hx-trigger fires on a timer ("every").
var (
	pollTriggerRe = regexp.MustCompile(`hx-trigger=(?:\\?"[^"\\]*|'[^']*)\bevery\b`)
	pollURLRe     = regexp.MustCompile(`hx-(?:get|post)=(?:\\?"([^"\\]*)|'([^']*))`)
	jsPollURLRe   = regexp.MustCompile(`var VERSION_URL = '([^']+)'`)
	// base.html's status-bar script polls the cloud-reachability light
	// with fetch on a timer (ut-docs#3095) — a poller the tag scan can't see.
	netStatusURLRe = regexp.MustCompile(`var NET_STATUS_URL = '([^']+)'`)
)

// dynamicPollURLs resolves the templated hx-get values of the pollers that
// have one; each entry lists every path the template is ever given.
var dynamicPollURLs = map[string][]string{
	"web/ui/partials/orders_list.html":  {"/ui/orders", "/ui/kitchen-display/st-1"},
	"web/ui/partials/pairing_wait.html": {"/api/sync/pair-status", "/api/setup/pair-status"},
	// Add a till and (scope=others) the top of Other tills: one path, a query suffix.
	"web/ui/partials/pending_pairings.html": {"/ui/tills/pending-pairings"},
	// ut-docs#7101: a gallery slide polls itself every 4 s while its picture downloads.
	"web/ui/partials/item_gallery_slide.html": {"/ui/item-gallery/slide"},
}

// requestPollers are templated pollers whose path is a plugin's own route,
// so they are classified per request (pluginJobPoll), not by path: each
// entry is one URL the template resolves to.
var requestPollers = map[string]string{
	// A running plugin job's poll (ADR-0121 §8, ut-docs#3908).
	"web/ui/partials/pluginview/poll.html": "/plugin/demo?_job=0123456789abcdef0123456789abcdef",
	// A document's refresh (G2, 2026-12-15) re-asks the view on a timer.
	"web/ui/partials/pluginview/document.html": "/plugin/demo?_refresh=1&_seen=abc",
	// A chat's thinking bubble is that same job poll (ut-docs#4132).
	"web/ui/partials/pluginview/controls.html": "/plugin/demo?_job=0123456789abcdef0123456789abcdef",
	// The sell screen's catalog.identify job poll (ut-docs#3873).
	"web/ui/partials/identify_suggestions.html": "/api/pos/identify/plugin?_job=0123456789abcdef0123456789abcdef",
}

// TestIdentifyJobPollNeverExtendsTheSession: the sell screen's identify
// overlay polls its plugin job every second (ut-docs#3873); like a plugin
// page's job poll it must not keep an untouched till signed in. Posting the
// photo is a real action and still does.
func TestIdentifyJobPollNeverExtendsTheSession(t *testing.T) {
	db, h, token := pollRig(t)
	setLastSeen(t, db, 9*time.Minute)
	for i := 0; i < 3; i++ {
		if rec := htmxGet(h, requestPollers["web/ui/partials/identify_suggestions.html"], token); rec.Code != http.StatusOK {
			t.Fatalf("identify poll: got %d, want 200", rec.Code)
		}
	}
	if ago := lastSeenAgo(t, db); ago < 9*time.Minute-5*time.Second {
		t.Fatalf("an identify job poll extended the session: last_seen %v ago, want ~9m", ago)
	}
	for _, p := range []string{"/api/pos/identify/plugin", "/api/pos/identify?_job=x", "/api/pos/identify/plugin/x?_job=x"} {
		setLastSeen(t, db, 9*time.Minute)
		htmxGet(h, p, token)
		if ago := lastSeenAgo(t, db); ago > time.Minute {
			t.Errorf("%s is a real request but did not extend the session (last_seen %v ago)", p, ago)
		}
	}
	setLastSeen(t, db, 9*time.Minute)
	req := httptest.NewRequest(http.MethodPost, "/api/pos/identify/plugin?_job=x", nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: CookieName, Value: token})
	h.ServeHTTP(httptest.NewRecorder(), req)
	if ago := lastSeenAgo(t, db); ago > time.Minute {
		t.Errorf("posting the identify photo is a real action but did not extend the session (last_seen %v ago)", ago)
	}
}

// TestPluginJobPollNeverExtendsTheSession: a plugin job's 1 s poll
// (GET <plugin route>?_job=<id>) is timer-driven, so it must not keep an
// untouched till signed in (ut-docs#3908, #2901). The plugin page itself,
// and an action posted to it, still do.
func TestPluginJobPollNeverExtendsTheSession(t *testing.T) {
	db, h, token := pollRig(t)
	setLastSeen(t, db, 9*time.Minute)
	for i := 0; i < 3; i++ {
		if rec := htmxGet(h, requestPollers["web/ui/partials/pluginview/poll.html"], token); rec.Code != http.StatusOK {
			t.Fatalf("job poll: got %d, want 200", rec.Code)
		}
	}
	if ago := lastSeenAgo(t, db); ago < 9*time.Minute-5*time.Second {
		t.Fatalf("a plugin job poll extended the session: last_seen %v ago, want ~9m", ago)
	}
	for _, p := range []string{"/plugin/demo", "/plugin/demo?q=tea", "/ui/sync-chip-not-a-plugin?_job=1"} {
		setLastSeen(t, db, 9*time.Minute)
		htmxGet(h, p, token)
		if ago := lastSeenAgo(t, db); ago > time.Minute {
			t.Errorf("%s is a real request but did not extend the session (last_seen %v ago)", p, ago)
		}
	}
	setLastSeen(t, db, 9*time.Minute)
	req := httptest.NewRequest(http.MethodPost, "/plugin/demo?_job=x", nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: CookieName, Value: token})
	h.ServeHTTP(httptest.NewRecorder(), req)
	if ago := lastSeenAgo(t, db); ago > time.Minute {
		t.Errorf("a POST to a plugin page is a real action but did not extend the session (last_seen %v ago)", ago)
	}
}

// TestPluginRefreshPollNeverExtendsTheSession: a view document's refresh
// (GET <plugin route>?_refresh=1) is timer-driven like a job poll.
func TestPluginRefreshPollNeverExtendsTheSession(t *testing.T) {
	db, h, token := pollRig(t)
	setLastSeen(t, db, 9*time.Minute)
	for i := 0; i < 3; i++ {
		htmxGet(h, requestPollers["web/ui/partials/pluginview/document.html"], token)
	}
	if ago := lastSeenAgo(t, db); ago < 9*time.Minute-5*time.Second {
		t.Fatalf("a refresh poll extended the session: last_seen %v ago, want ~9m", ago)
	}
	setLastSeen(t, db, 9*time.Minute)
	htmxGet(h, "/ui/sync-chip-not-a-plugin?_refresh=1", token)
	if ago := lastSeenAgo(t, db); ago > time.Minute {
		t.Errorf("a non-plugin route with _refresh is a real request (last_seen %v ago)", ago)
	}
}

// TestEveryPollerIsClassified is the guard behind backgroundPoll's
// "every new poller must be added" rule: each timer-driven hx-get in the
// templates and pages (and sell-screen-watch.js's fetch poll) must be
// exempt, a background poll, or a display board.
//
// Limits: it reads markup (both quote styles, and Go string literals
// including fmt-built tags), a tag must not contain '>' inside an attribute,
// and JS timers are only flagged by file (setInterval in web/public, not
// vendor/ subdirectories). EventSource streams (/api/orders/stream) are
// long-lived and opened only by the display boards, so they are out of
// scope here.
func TestEveryPollerIsClassified(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[string][]string{} // path -> files
	add := func(file, p string) {
		if i := strings.IndexByte(p, '?'); i >= 0 {
			p = p[:i]
		}
		found[p] = append(found[p], file)
	}
	scan := func(dir string, keep func(string) bool) {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !keep(path) {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			src := string(b)
			for _, loc := range pollTriggerRe.FindAllStringIndex(src, -1) {
				lineStart := strings.LastIndexByte(src[:loc[0]], '\n') + 1
				if strings.HasPrefix(strings.TrimSpace(src[lineStart:loc[0]]), "//") {
					continue // prose in a Go comment, not markup
				}
				start := strings.LastIndexByte(src[:loc[0]], '<')
				end := strings.IndexByte(src[loc[1]:], '>')
				if start < 0 || end < 0 {
					t.Errorf("%s: timer hx-trigger outside a tag at byte %d", rel, loc[0])
					continue
				}
				tag := src[start : loc[1]+end]
				m := pollURLRe.FindStringSubmatch(tag)
				if m == nil {
					t.Errorf("%s: timer hx-trigger with no hx-get/hx-post: %s", rel, tag)
					continue
				}
				if m[1] == "" {
					m[1] = m[2]
				}
				if strings.Contains(m[1], "{{") {
					if u, ok := requestPollers[rel]; ok {
						if !pluginJobPoll(httptest.NewRequest(http.MethodGet, u, nil)) {
							t.Errorf("%s: poll %s is not classified as a background poll (pluginJobPoll)", rel, u)
						}
						continue
					}
					dyn, ok := dynamicPollURLs[rel]
					if !ok {
						t.Errorf("%s: templated poll URL %q — list what it resolves to in dynamicPollURLs", rel, m[1])
					}
					for _, p := range dyn {
						add(rel, p)
					}
					continue
				}
				add(rel, m[1])
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	scan("web/ui", func(p string) bool { return strings.HasSuffix(p, ".html") })
	scan("internal", func(p string) bool { return strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") })

	js, err := os.ReadFile(filepath.Join(root, "web", "public", "sell-screen-watch.js"))
	if err != nil {
		t.Fatalf("read sell-screen-watch.js: %v", err)
	}
	m := jsPollURLRe.FindStringSubmatch(string(js))
	if m == nil {
		t.Fatal("sell-screen-watch.js: VERSION_URL not found — keep this guard pointed at its poll URL")
	}
	add("web/public/sell-screen-watch.js", m[1])

	base, err := os.ReadFile(filepath.Join(root, "web", "ui", "layouts", "base.html"))
	if err != nil {
		t.Fatalf("read base.html: %v", err)
	}
	if m := netStatusURLRe.FindStringSubmatch(string(base)); m == nil {
		t.Error("base.html: NET_STATUS_URL not found — keep this guard pointed at the status-bar light's poll URL")
	} else {
		add("web/ui/layouts/base.html", m[1])
	}

	// The notices above the page (data-page-notice) have no timer any more: the
	// shell asks for them as a page opens. Still nobody's touch, and a page left
	// open across an update still polls them, so they stay classified.
	for _, tag := range regexp.MustCompile(`<div [^>]*data-page-notice="[^>]*>`).FindAllString(string(base), -1) {
		if m := regexp.MustCompile(`hx-get="([^"]+)"`).FindStringSubmatch(tag); m != nil {
			add("web/ui/layouts/base.html", m[1])
		}
	}

	// A JS timer is a poller the tag scan can't see. The known ones: the
	// idle-lock timer itself (app.js, no request) and sell-screen-watch.js
	// (VERSION_URL, checked above). A new setInterval anywhere else in
	// web/public must be looked at, and its poll path classified.
	// tour.js (ut-docs#3710): its setInterval only re-checks the DOM while
	// the guided tour is open (a dialog opened, the target moved) and never
	// talks to the server — reviewed, nothing to classify.
	// card-reader-picker.js (ut-docs#6566): refreshes the open "Which reader?"
	// picker every 10 s; the request carries poll=1 and is classified per
	// request (cardReaderRefreshPoll), checked in TestCardReaderPickerRefreshIsABackgroundPoll.
	// tills-tree.js (ut-docs#7304): the main till's 10 s refresh of Other tills
	// and Old entries; the request carries poll=1 and is classified per request
	// (tillsSectionPoll), checked in TestTillsSectionPollIsABackgroundPoll.
	// delivery.js (ut-docs#7486): its 1 s setInterval only re-paints the
	// countdowns from data-accept-by-ms and never talks to the server; the
	// strip and board poll through hx-trigger, classified above.
	// android-update.js: asks the Android shell only, never the server (ut-docs#9054).
	jsTimers := map[string]bool{"android-update.js": true, "delivery.js": true, "app.js": true, "sell-screen-watch.js": true, "tour.js": true, "card-reader-picker.js": true, "tills-tree.js": true}
	entries, err := os.ReadDir(filepath.Join(root, "web", "public"))
	if err != nil {
		t.Fatalf("read web/public: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".js") || jsTimers[e.Name()] {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, "web", "public", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		if strings.Contains(string(b), "setInterval(") {
			t.Errorf("web/public/%s starts a setInterval timer: if it polls the server, classify its path in middleware.go and add the file to jsTimers here", e.Name())
		}
	}

	// The scan must actually see the pollers this card is about.
	for _, want := range []string{"/ui/buttons/version", "/ui/open-orders-badge/watch", "/ui/main-till-status", "/ui/sync-chip", "/ui/net-status"} {
		if _, ok := found[want]; !ok {
			t.Errorf("scanner did not find the %s poller — the scan is broken", want)
		}
	}
	var paths []string
	for p := range found {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if !exempt(p) && !backgroundPoll(p) && !displayBoardPoll(p) {
			t.Errorf("poller %s (%s) is unclassified: add it to backgroundPollPaths in middleware.go (or displayBoardPoll if it is a watched-not-touched board)",
				p, strings.Join(found[p], ", "))
		}
	}
	// And the list carries nothing stale.
	for _, p := range backgroundPollPathList() {
		if _, ok := found[p]; !ok {
			t.Errorf("backgroundPollPaths lists %s, but nothing polls it any more — remove it", p)
		}
	}
}

// ut-docs#6566 (Tester finding): the open picker's 10 s refresh is a timer
// poll, so it must not keep an untouched till signed in; the cashier's own
// opening of the picker must still count as input.
func TestCardReaderPickerRefreshIsABackgroundPoll(t *testing.T) {
	get := func(method, target string) *http.Request { return httptest.NewRequest(method, target, nil) }
	if !cardReaderRefreshPoll(get(http.MethodGet, "/api/pos/card-readers?source=pos&poll=1")) {
		t.Error("the picker's timer refresh must not touch the session")
	}
	if cardReaderRefreshPoll(get(http.MethodGet, "/api/pos/card-readers?source=pos")) {
		t.Error("opening the picker is real input and must touch the session")
	}
	if cardReaderRefreshPoll(get(http.MethodPost, "/api/pos/card-readers?poll=1")) || cardReaderRefreshPoll(get(http.MethodGet, "/api/pos/tender?poll=1")) {
		t.Error("only a GET of the picker route is a background poll")
	}
	root := filepath.Join("..", "..")
	js, err := os.ReadFile(filepath.Join(root, "web", "public", "card-reader-picker.js"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), "/api/pos/card-readers?source=pos&poll=1") {
		t.Error("card-reader-picker.js refresh must send poll=1 (see cardReaderRefreshPoll)")
	}
}

// ut-docs#7304 (Tester finding): the main till's 10 s refresh of Other tills
// and Old entries is a timer poll, so it must not keep an untouched till
// signed in; a person opening those sections still counts as input.
func TestTillsSectionPollIsABackgroundPoll(t *testing.T) {
	get := func(method, target string) *http.Request { return httptest.NewRequest(method, target, nil) }
	for _, p := range []string{"/ui/tills/section/others", "/ui/tills/section/old"} {
		if !tillsSectionPoll(get(http.MethodGet, p+"?poll=1")) {
			t.Errorf("%s?poll=1 is the timer refresh and must not touch the session", p)
		}
		if tillsSectionPoll(get(http.MethodGet, p)) || tillsSectionPoll(get(http.MethodGet, p+"?refresh=1")) {
			t.Errorf("%s without poll=1 is a person opening the section and must touch the session", p)
		}
		if tillsSectionPoll(get(http.MethodPost, p+"?poll=1")) {
			t.Errorf("only a GET of %s is a background poll", p)
		}
	}
	// The sections that hold typed text or pairing codes are never polled.
	for _, p := range []string{"/ui/tills/section/add", "/ui/tills/section/this", "/ui/tills/section/sync", "/ui/tills/section/readers"} {
		if tillsSectionPoll(get(http.MethodGet, p+"?poll=1")) {
			t.Errorf("%s is not polled; poll=1 on it must still count as input", p)
		}
	}
	root := filepath.Join("..", "..")
	js, err := os.ReadFile(filepath.Join(root, "web", "public", "tills-tree.js"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), "parameters.poll = '1'") {
		t.Error("tills-tree.js poll must send poll=1 (see tillsSectionPoll)")
	}
}

// The classification really keeps the session from being extended: a poll
// leaves LastSeen alone, the same request without poll=1 moves it.
func TestTillsSectionPollDoesNotExtendTheSession(t *testing.T) {
	for _, tc := range []struct {
		target string
		touch  bool
	}{
		{"/ui/tills/section/others?poll=1", false},
		{"/ui/tills/section/old?poll=1", false},
		{"/ui/tills/section/others", true},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.target, nil)
		touch := !backgroundPoll(r.URL.Path) && !pluginJobPoll(r) && !cardReaderRefreshPoll(r) && !tillsSectionPoll(r) && !displayBoardPoll(r.URL.Path) && !sseStream(r.URL.Path)
		if touch != tc.touch {
			t.Errorf("%s: touches session = %v, want %v", tc.target, touch, tc.touch)
		}
	}
}
