package cloudsync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

// termsCloud is a cloud that knows the two ADR-0289 routes.
type termsCloud struct {
	mu       sync.Mutex
	status   int // the GET's status; 0 = 200
	notices  []map[string]any
	gets     int
	langs    []string
	receipts []map[string]any
	auth     []string
	posts    int            // receipt POSTs, refused ones included
	postCode int            // the POST's status; 0 = 200
	receipt  map[string]any // the receipt the POST answers
}

func (c *termsCloud) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.auth = append(c.auth, r.Header.Get("Authorization"))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/stores/terms/notices":
			c.gets++
			c.langs = append(c.langs, r.URL.Query().Get("lang"))
			if c.status != 0 && c.status != http.StatusOK {
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(`{"data":null,"error":{"code":"not_enabled","message":"not enabled"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"notices": c.notices}, "error": nil})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/stores/terms/notices/receipt":
			c.posts++
			if c.postCode != 0 && c.postCode != http.StatusOK {
				w.WriteHeader(c.postCode)
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			c.receipts = append(c.receipts, body)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"receipt": c.receipt}, "error": nil})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func wireNotice(id string) map[string]any {
	return map[string]any{
		"id": id, "document": "dpa", "version": id, "kind": "notice", "effective_date": "2025-03-01",
		"url":   "https://universaltill.com/en-gb/legal/dpa/",
		"texts": map[string]any{"en-gb": map[string]any{"title": "New version", "body": "It applies from {applies_from}."}},
	}
}

func termsSetup(t *testing.T) *data.SettingsRepo {
	t.Helper()
	resetTermsNoticeSync()
	t.Cleanup(func() {
		resetTermsNoticeSync()
		termsnotice.Publish(nil, nil)
	})
	return data.NewSettingsRepo(testDB(t))
}

func TestTermsNotice_PullStoresTheCloudsNoticesAndRaisesTheStatusLine(t *testing.T) {
	s := termsSetup(t)
	c := &termsCloud{notices: []map[string]any{wireNotice("dpa-v9.9")}}
	srv := httptest.NewServer(c.handler())
	defer srv.Close()
	ctx := context.Background()

	syncTermsNotices(ctx, testCfg(srv.URL), s, func() string { return "de" })

	raw, _, _ := s.Get(ctx, termsnotice.KeyPulled)
	got := termsnotice.ParsePulled(raw, "store-1")
	if len(got) != 1 || got[0].ID != "dpa-v9.9" {
		t.Fatalf("stored notices = %+v, want the cloud's one", got)
	}
	if !termsnotice.Waiting() {
		t.Error("a pulled notice nobody has read must raise the status line")
	}
	if c.gets != 1 || c.langs[0] != "de" || c.auth[0] == "" || c.auth[0] == "Bearer " {
		t.Errorf("request: gets=%d lang=%v auth=%q; want one GET in the till's language with the device credential", c.gets, c.langs, c.auth)
	}
	// The next check-in a few minutes later asks nothing: once per start and
	// then once a day.
	syncTermsNotices(ctx, testCfg(srv.URL), s, func() string { return "de" })
	if c.gets != 1 {
		t.Errorf("a second check-in asked again (%d GETs); want at most one in 24 hours", c.gets)
	}
}

func TestTermsNotice_WhatTheCloudSendsIsCheckedAgain(t *testing.T) {
	s := termsSetup(t)
	bad := wireNotice("dpa-v9.8")
	bad["url"] = "https://evil.example/legal/"
	c := &termsCloud{notices: []map[string]any{bad, wireNotice("dpa-v9.9")}}
	srv := httptest.NewServer(c.handler())
	defer srv.Close()
	ctx := context.Background()
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	raw, _, _ := s.Get(ctx, termsnotice.KeyPulled)
	if got := termsnotice.ParsePulled(raw, "store-1"); len(got) != 1 || got[0].ID != "dpa-v9.9" {
		t.Errorf("stored = %+v; a notice with a foreign link must be dropped, the good one kept", got)
	}
}

// An old cloud, or a cloud with the switch off, answers 404: the till shows
// nothing from the cloud, also what it pulled before (the switch is a real
// off switch).
func TestTermsNotice_SwitchOffOrOldCloudShowsNothing(t *testing.T) {
	s := termsSetup(t)
	ctx := context.Background()
	c := &termsCloud{notices: []map[string]any{wireNotice("dpa-v9.9")}}
	srv := httptest.NewServer(c.handler())
	defer srv.Close()
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if !termsnotice.Waiting() {
		t.Fatal("setup: the notice was not pulled")
	}
	resetTermsNoticeSync() // a restart: the till asks again
	c.mu.Lock()
	c.status = http.StatusNotFound
	c.mu.Unlock()
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if raw, _, _ := s.Get(ctx, termsnotice.KeyPulled); raw != "" || termsnotice.Waiting() {
		t.Errorf("after a 404 the till still holds %q (waiting=%v); want nothing", raw, termsnotice.Waiting())
	}
}

func TestTermsNotice_AnUnreachableCloudKeepsWhatTheTillHolds(t *testing.T) {
	s := termsSetup(t)
	ctx := context.Background()
	n, _ := termsnotice.Clean(termsnotice.Notice{ID: "dpa-v9.9", Document: "dpa", Version: "dpa-v9.9", Kind: "notice", EffectiveDate: "2025-03-01",
		URL: "https://universaltill.com/en-gb/legal/dpa/", Texts: map[string]termsnotice.Text{"en-gb": {Title: "T", Body: "B"}}})
	_ = s.Set(ctx, termsnotice.KeyPulled, termsnotice.EncodePulled([]termsnotice.Notice{n}, "store-1"))
	c := &termsCloud{status: http.StatusInternalServerError}
	srv := httptest.NewServer(c.handler())
	defer srv.Close()
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if raw, _, _ := s.Get(ctx, termsnotice.KeyPulled); raw == "" {
		t.Error("a failing cloud must not make the till forget a notice it holds")
	}
}

// The press is stored on the till and sent when the till next reaches the
// cloud: the device credential and a role, never who pressed.
func TestTermsNotice_ReceiptIsSentOnceWithoutThePerson(t *testing.T) {
	s := termsSetup(t)
	ctx := context.Background()
	n := termsnotice.Notice{ID: "dpa-v9.9", Version: "dpa-v9.9"}
	now := time.Date(2025, 3, 2, 9, 0, 0, 0, time.UTC)
	st, _ := termsnotice.Shown(termsnotice.State{}, n, termsnotice.ShownInput{Now: now, Prompt: true})
	st, _ = termsnotice.MarkRead(st, n, termsnotice.ReadInput{Now: now.Add(time.Minute), By: "user-7", Role: "manager", Locale: "en-gb", AppVersion: "0.46.0"})
	_ = s.Set(ctx, termsnotice.KeyState, st.Encode("store-1"))
	c := &termsCloud{}
	srv := httptest.NewServer(c.handler())
	defer srv.Close()

	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)

	if len(c.receipts) != 1 {
		t.Fatalf("receipts sent = %d, want exactly one", len(c.receipts))
	}
	r := c.receipts[0]
	if r["notice_id"] != "dpa-v9.9" || r["read_at"] != "2025-03-02T09:01:00Z" || r["shown_at"] != "2025-03-02T09:00:00Z" || r["actor_role"] != "manager" || r["store_id"] == "" {
		t.Errorf("receipt = %v", r)
	}
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), "user-7") || strings.Contains(string(raw), "read_by") {
		t.Errorf("the receipt names who pressed: %s", raw)
	}
	back, _, _ := s.Get(ctx, termsnotice.KeyState)
	if e := termsnotice.ParseState(back, "store-1")["dpa-v9.9"]; e.Reported != "read" || e.ReadBy != "user-7" {
		t.Errorf("after the cloud confirmed: %+v; want reported=read and the local record kept", e)
	}
}

// Legal second read, mechanisms 2 to 4: the first showing is reported with
// the hash of the text shown, the role, the language and the release, and
// whether the notice came with the build; the stopped state is told once.
func TestTermsNotice_TheShowingCarriesWhatWasShownAndTheStoppedState(t *testing.T) {
	s := termsSetup(t)
	ctx := context.Background()
	n := termsnotice.Notice{ID: "dpa-v9.9", Version: "dpa-v9.9", Build: true,
		Texts: map[string]termsnotice.Text{"en-gb": {Title: "T", Body: "B"}}}
	now := time.Date(2025, 3, 2, 9, 0, 0, 0, time.UTC)
	st, _ := termsnotice.Shown(termsnotice.State{}, n, termsnotice.ShownInput{Now: now, By: "user-7", Role: "manager", Locale: "en-gb", AppVersion: "0.46.0"})
	_ = s.Set(ctx, termsnotice.KeyState, st.Encode("store-1"))
	c := &termsCloud{}
	srv := httptest.NewServer(c.handler())
	defer srv.Close()
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if len(c.receipts) != 1 {
		t.Fatalf("receipts sent = %d, want one", len(c.receipts))
	}
	r := c.receipts[0]
	if r["text_sha256"] != termsnotice.TextHash(n.Texts["en-gb"]) || r["from_build"] != true || r["stopped"] != false ||
		r["actor_role"] != "manager" || r["locale"] != "en-gb" || r["app_version"] != "0.46.0" || r["read_at"] != "" {
		t.Errorf("shown receipt = %v", r)
	}
	if raw, _ := json.Marshal(r); strings.Contains(string(raw), "user-7") {
		t.Errorf("the receipt names who was shown the notice: %s", raw)
	}
	// Three times "Later": the stopped state is sent once, then nothing.
	back, _, _ := s.Get(ctx, termsnotice.KeyState)
	st = termsnotice.ParseState(back, "store-1")
	for i := 0; i < 3; i++ {
		st, _ = termsnotice.Later(st, n, now)
	}
	_ = s.Set(ctx, termsnotice.KeyState, st.Encode("store-1"))
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if len(c.receipts) != 2 || c.receipts[1]["stopped"] != true {
		t.Fatalf("after three Laters: %d receipts, last %v; want one more, with stopped", len(c.receipts), c.receipts[len(c.receipts)-1])
	}
}

// ---- code review, 2026-12-25 ----

// termsClock pins this file's clock and returns a function that moves it.
func termsClock(t *testing.T) func(time.Duration) {
	t.Helper()
	now := time.Date(2025, 3, 2, 9, 0, 0, 0, time.UTC)
	termsNoticeClock = func() time.Time { return now }
	t.Cleanup(func() { termsNoticeClock = time.Now })
	return func(d time.Duration) { now = now.Add(d) }
}

// M1: whatever the cloud answers, the till asks again after 24 hours, not at
// every check-in. An old cloud answers 401 (its device-credential check knows
// no such route), a cloud with the switch off 404.
func TestTermsNotice_AnyAnswerToThePullWaitsADay(t *testing.T) {
	for _, code := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests, http.StatusInternalServerError} {
		s := termsSetup(t)
		forward := termsClock(t)
		c := &termsCloud{status: code}
		srv := httptest.NewServer(c.handler())
		ctx := context.Background()
		for i := 0; i < 3; i++ {
			syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
			forward(2 * time.Minute)
		}
		if c.gets != 1 {
			t.Errorf("answer %d: %d pulls in three check-ins, want 1", code, c.gets)
		}
		forward(24 * time.Hour)
		syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
		if c.gets != 2 {
			t.Errorf("answer %d: %d pulls after a day, want 2", code, c.gets)
		}
		srv.Close()
	}
	// An answer that is not readable is an answer too.
	s := termsSetup(t)
	termsClock(t)
	gets := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { gets++; _, _ = w.Write([]byte("<html>")) }))
	defer srv.Close()
	syncTermsNotices(context.Background(), testCfg(srv.URL), s, nil)
	syncTermsNotices(context.Background(), testCfg(srv.URL), s, nil)
	if gets != 1 {
		t.Errorf("a malformed answer: %d pulls in two check-ins, want 1", gets)
	}
}

func shownState(t *testing.T, s *data.SettingsRepo, role string) {
	t.Helper()
	n := termsnotice.Notice{ID: "dpa-v9.9", Version: "dpa-v9.9", Texts: map[string]termsnotice.Text{"en-gb": {Title: "T", Body: "B"}}}
	st, _ := termsnotice.Shown(termsnotice.State{}, n, termsnotice.ShownInput{Now: time.Date(2025, 3, 2, 8, 0, 0, 0, time.UTC), Role: role, Locale: "en-gb"})
	if err := s.Set(context.Background(), termsnotice.KeyState, st.Encode("store-1")); err != nil {
		t.Fatal(err)
	}
}

// M1: a receipt that failed is kept and sent again after an hour, not at
// every check-in and not only the next day. One the cloud cannot take now (an
// old cloud's 401, a switch that is off) waits a day.
func TestTermsNotice_AFailedReceiptIsRetriedAfterAnHour(t *testing.T) {
	for code, wait := range map[int]time.Duration{
		http.StatusInternalServerError: time.Hour, http.StatusBadGateway: time.Hour, http.StatusTooManyRequests: time.Hour,
		http.StatusNotFound: 24 * time.Hour, http.StatusUnauthorized: 24 * time.Hour,
	} {
		s := termsSetup(t)
		forward := termsClock(t)
		shownState(t, s, "manager")
		c := &termsCloud{postCode: code}
		srv := httptest.NewServer(c.handler())
		ctx := context.Background()
		for i := 0; i < 3; i++ {
			syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
			forward(2 * time.Minute)
		}
		if c.posts != 1 {
			t.Errorf("answer %d: %d POSTs in three check-ins, want 1", code, c.posts)
		}
		c.postCode = 0
		forward(wait - 10*time.Minute)
		syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
		if c.posts != 1 {
			t.Errorf("answer %d: sent again before %v", code, wait)
		}
		forward(10 * time.Minute)
		syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
		if len(c.receipts) != 1 || c.receipts[0]["notice_id"] != "dpa-v9.9" {
			t.Errorf("answer %d: after %v the receipt was not sent: %v", code, wait, c.receipts)
		}
		srv.Close()
	}
}

// A till that cannot reach the route at all also waits an hour.
func TestTermsNotice_AnUnsentReceiptWaitsAnHourToo(t *testing.T) {
	s := termsSetup(t)
	forward := termsClock(t)
	shownState(t, s, "manager")
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
			panic(http.ErrAbortHandler) // the connection breaks: no HTTP answer
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	ctx := context.Background()
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	forward(2 * time.Minute)
	first := posts.Load() // net/http may repeat a broken request itself
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if now := posts.Load(); first == 0 || now != first {
		t.Errorf("POSTs %d then %d; want no second try two minutes later", first, now)
	}
	forward(time.Hour)
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if posts.Load() == first {
		t.Error("the receipt was not tried again after an hour")
	}
}

// A till has no owner role (admin, super_admin, manager, cashier): what it
// knows is that a holder of the settings grant saw the page, so it always
// says "manager". Only my. knows an owner.
func TestTermsNotice_TheReceiptSaysManagerForEveryTillRole(t *testing.T) {
	const want = "manager"
	for _, role := range []string{"manager", "admin", "super_admin", "owner", ""} {
		s := termsSetup(t)
		shownState(t, s, role)
		c := &termsCloud{}
		srv := httptest.NewServer(c.handler())
		syncTermsNotices(context.Background(), testCfg(srv.URL), s, nil)
		if len(c.receipts) != 1 || c.receipts[0]["actor_role"] != want {
			t.Errorf("role %q: receipts %v, want actor_role %q", role, c.receipts, want)
		}
		srv.Close()
	}
}

// The receipt's answer carries the shop's stored day: the till uses it at
// once instead of showing a provisional day until the next pull.
func TestTermsNotice_TheReceiptsAnswerConfirmsTheDay(t *testing.T) {
	s := termsSetup(t)
	termsClock(t)
	ctx := context.Background()
	c := &termsCloud{notices: []map[string]any{wireNotice("dpa-v9.9")}, receipt: map[string]any{
		"notice_id": "dpa-v9.9", "told_at": "2025-03-01T10:00:00Z", "last_day": "2025-03-31", "read_at": ""}}
	srv := httptest.NewServer(c.handler())
	defer srv.Close()
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil) // the pull: not told yet
	shownState(t, s, "manager")
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil) // the receipt; no pull is due
	if c.gets != 1 || c.posts != 1 {
		t.Fatalf("gets %d posts %d, want 1 and 1", c.gets, c.posts)
	}
	load := func() ([]termsnotice.Notice, termsnotice.State) {
		return termsnotice.Load(func(k string) string { v, _, _ := s.Get(ctx, k); return v }, "store-1")
	}
	ns, _ := load()
	if len(ns) != 1 || ns[0].ToldAt != "2025-03-01T10:00:00Z" {
		t.Errorf("after the receipt's answer: %+v; want the cloud's day", ns)
	}
	// The answer about another notice is not used.
	shownState(t, s, "manager")
	c.receipt = map[string]any{"notice_id": "other", "told_at": "2025-02-01T10:00:00Z"}
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if ns, _ := load(); ns[0].ToldAt != "" {
		t.Errorf("another notice's answer was used: %+v", ns)
	}
}

// resetTermsNoticeSync forgets what this process remembers (a restart).
func resetTermsNoticeSync() {
	termsNoticeMem.Lock()
	defer termsNoticeMem.Unlock()
	termsNoticeMem.fetchedAt = time.Time{}
	termsNoticeMem.waitUntil = nil
}

// ---- second review, 2026-12-25 ----

// A 400 is final: the cloud will never take this report. The till stops, also
// after a restart. A press is a new report and is sent once; and when the
// cloud starts to serve the notice, the showing is reported again.
func TestTermsNotice_AFinalRefusalIsNotSentAgain(t *testing.T) {
	s := termsSetup(t)
	forward := termsClock(t)
	ctx := context.Background()
	shownState(t, s, "manager")
	c := &termsCloud{postCode: http.StatusBadRequest}
	srv := httptest.NewServer(c.handler())
	defer srv.Close()
	for i := 0; i < 3; i++ {
		syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
		forward(25 * time.Hour)
		resetTermsNoticeSync() // a restart forgets nothing about a refusal
	}
	if c.posts != 1 {
		t.Fatalf("%d POSTs in three days after a final refusal, want 1", c.posts)
	}
	c.notices = []map[string]any{wireNotice("dpa-v9.9")}
	c.postCode = 0
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil) // the pull brings the notice
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if len(c.receipts) != 1 {
		t.Errorf("the cloud now serves the notice: %d receipts, want 1", len(c.receipts))
	}
}

// A till paired into another shop asks that shop's cloud account at once, not
// up to 24 hours later.
func TestTermsNotice_AnotherShopIsAskedAtOnce(t *testing.T) {
	s := termsSetup(t)
	termsClock(t)
	c := &termsCloud{}
	srv := httptest.NewServer(c.handler())
	defer srv.Close()
	cfg := testCfg(srv.URL)
	syncTermsNotices(context.Background(), cfg, s, nil)
	other := *cfg
	other.Marketplace.StoreID = "another-shop"
	syncTermsNotices(context.Background(), &other, s, nil)
	if c.gets != 2 {
		t.Errorf("%d pulls for two shops, want 2", c.gets)
	}
}

// ---- the ask to accept (ADR-0289 amendment 2026-12-31) ----

func askState(t *testing.T, s *data.SettingsRepo) {
	t.Helper()
	n := termsnotice.Notice{ID: termsnotice.AcceptVersion, Version: termsnotice.AcceptVersion, AcceptRequired: true, DPAVersion: "dpa-v9.9"}
	now := time.Date(2025, 3, 2, 9, 0, 0, 0, time.UTC)
	st, _ := termsnotice.Shown(termsnotice.State{}, n, termsnotice.ShownInput{Now: now, By: "m1", Locale: "de"})
	st, ok := termsnotice.Accept(st, n, termsnotice.AcceptInput{Now: now, By: "m1", Role: "manager", Locale: "de", AppVersion: "9.9.9", TextSHA256: strings.Repeat("d", 64)})
	if !ok {
		t.Fatal("setup: not accepted")
	}
	if err := s.SetMany(context.Background(), map[string]string{termsnotice.KeyState: st.Encode("store-1")}); err != nil {
		t.Fatal(err)
	}
}

func acceptCloud(t *testing.T, code *int) (*httptest.Server, *[]map[string]any, *termsCloud) {
	t.Helper()
	c := &termsCloud{}
	got := &[]map[string]any{}
	inner := c.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/stores/terms" {
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			*got = append(*got, b)
			w.WriteHeader(*code)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, got, c
}

func TestTermsAccept_IsSentOnceWithTheRoleAndWithoutThePerson(t *testing.T) {
	s := termsSetup(t)
	askState(t, s)
	code := http.StatusOK
	srv, got, _ := acceptCloud(t, &code)
	ctx := context.Background()
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if len(*got) != 1 {
		t.Fatalf("%d acceptances sent, want 1", len(*got))
	}
	b := (*got)[0]
	for k, want := range map[string]string{"store_id": "store-1", "terms_version": termsnotice.AcceptVersion, "dpa_version": "dpa-v9.9", "terms_locale": "de", "actor_role": "manager", "app_version": "9.9.9"} {
		if b[k] != want {
			t.Errorf("%s = %v, want %q", k, b[k], want)
		}
	}
	if raw, _ := json.Marshal(b); strings.Contains(string(raw), "m1") {
		t.Errorf("the person was sent: %s", raw)
	}
	if v, _, _ := s.Get(ctx, "marketplace.terms_sent_version"); v != termsnotice.AcceptVersion {
		t.Errorf("sent marker = %q; Settings would still offer to send", v)
	}
}

func TestTermsAccept_OfflineIsKeptAndRetriedAfterAnHour(t *testing.T) {
	s := termsSetup(t)
	forward := termsClock(t)
	askState(t, s)
	code := http.StatusBadGateway
	srv, got, _ := acceptCloud(t, &code)
	ctx := context.Background()
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if len(*got) != 1 {
		t.Fatalf("%d tries at once, want 1", len(*got))
	}
	code = http.StatusOK
	forward(61 * time.Minute)
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if len(*got) != 2 {
		t.Fatalf("%d tries after an hour, want 2", len(*got))
	}
}

// The agreement has a newer version than the page showed: ask again, with
// the version the cloud names now.
func TestTermsAccept_ANewerAgreementIsPulledAndAskedAgain(t *testing.T) {
	s := termsSetup(t)
	askState(t, s)
	code := http.StatusOK
	srv, _, c := acceptCloud(t, &code)
	ctx := context.Background()
	c.notices = []map[string]any{{
		"id": termsnotice.AcceptVersion, "document": "merchant-terms", "version": termsnotice.AcceptVersion, "kind": "acceptance", "effective_date": "2025-03-01",
		"url": "https://universaltill.com/en-gb/legal/merchant-terms/", "accept_required": true, "dpa_version": "dpa-v9.10", "dpa_url": "https://universaltill.com/en-gb/legal/dpa/",
		"texts": map[string]any{"en-gb": map[string]any{"title": "T", "body": "B"}},
	}}
	code = http.StatusConflict
	if err := enroll.RecordTermsAcceptance(ctx, s, "de"); err != nil {
		t.Fatal(err)
	}
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	get := func(k string) string { v, _, _ := s.Get(ctx, k); return v }
	ns, st := termsnotice.Load(get, "store-1")
	if open := termsnotice.Open(ns, st); len(open) != 1 || !open[0].AcceptRequired || open[0].DPAVersion != "dpa-v9.10" {
		t.Fatalf("open = %+v; want the question with the new version", open)
	}
	if v := get("marketplace.terms_version"); v != "" {
		t.Errorf("terms_version = %q; Settings must not show an acceptance the cloud refused", v)
	}
}

// Review of 2026-12-31: the till's own time goes with the acceptance, as a
// second fact for the audit log.
func TestTermsAccept_SendsTheTillsOwnTime(t *testing.T) {
	s := termsSetup(t)
	askState(t, s)
	raw, _, _ := s.Get(context.Background(), termsnotice.KeyState)
	want := termsnotice.ParseState(raw, "store-1")[termsnotice.AcceptVersion].AcceptedAt
	code := http.StatusOK
	srv, got, _ := acceptCloud(t, &code)
	syncTermsNotices(context.Background(), testCfg(srv.URL), s, nil)
	if len(*got) != 1 || want == "" || (*got)[0]["accepted_at"] != want {
		t.Errorf("sent %v, want accepted_at %q", *got, want)
	} else if (*got)[0]["choice_text_sha256"] != strings.Repeat("d", 64) {
		t.Errorf("the acceptance does not name its text: %v", (*got)[0])
	}
}

// The till was moved to another shop while the acceptance was on its way: the
// answer marks nothing in Settings for the shop the till is in now.
func TestTermsAccept_AnAnswerAfterAMoveMarksNothing(t *testing.T) {
	for _, code := range []int{http.StatusOK, http.StatusConflict} {
		s := termsSetup(t)
		askState(t, s)
		ctx := context.Background()
		_ = enroll.RecordTermsAcceptance(ctx, s, "de")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				_ = s.Set(ctx, "marketplace.store_id", "store-2")
				w.WriteHeader(code)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
		srv.Close()
		if enroll.TermsSent(ctx, s) {
			t.Errorf("%d: marked as sent for the new shop", code)
		}
		if _, _, _, ok := enroll.AcceptedTerms(ctx, s); !ok {
			t.Errorf("%d: the new shop's acceptance was cleared", code)
		}
	}
}

// Only the till knows that a person registered it, which is one of the signs
// that the shop uses the cloud service (ADR-0289 decision 18).
func TestTermsNotices_SaysWhenAPersonRegisteredTheTill(t *testing.T) {
	for auto, want := range map[string]string{"true": "", "": "person"} {
		s := termsSetup(t)
		ctx := context.Background()
		_ = s.Set(ctx, enroll.KeyAutoRegistered, auto)
		got := "no pull"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.URL.Query().Get("registered_by")
			w.WriteHeader(http.StatusNotFound)
		}))
		syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
		srv.Close()
		if got != want {
			t.Errorf("auto_registered=%q: registered_by = %q, want %q", auto, got, want)
		}
	}
}

// The forced choice: the showing and the answer "Use the till without the
// cloud" reach the cloud without the person, and the cloud's day is kept.
func TestTermsChoice_TheAnswerIsSentWithoutThePersonAndTheDayIsKept(t *testing.T) {
	s := termsSetup(t)
	n := termsnotice.Notice{ID: termsnotice.AcceptVersion, Version: termsnotice.AcceptVersion, AcceptRequired: true, DPAVersion: "dpa-v9.9"}
	now := time.Date(2025, 3, 2, 9, 0, 0, 0, time.UTC)
	st, _ := termsnotice.Shown(termsnotice.State{}, n, termsnotice.ShownInput{Now: now, By: "m1"})
	st, _ = termsnotice.ChoiceShown(st, n, now, strings.Repeat("a", 64))
	st, _ = termsnotice.MayNotDecide(st, n, now, "manager", strings.Repeat("b", 64))
	st, _ = termsnotice.Decline(st, n, now, "m1", "manager", strings.Repeat("c", 64))
	ctx := context.Background()
	if err := s.SetMany(ctx, map[string]string{termsnotice.KeyState: st.Encode("store-1")}); err != nil {
		t.Fatal(err)
	}
	c := &termsCloud{receipt: map[string]any{"notice_id": n.ID, "choice_day": "2025-04-03"}}
	srv := httptest.NewServer(c.handler())
	t.Cleanup(srv.Close)
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if len(c.receipts) != 1 {
		t.Fatalf("%d receipts, want 1", len(c.receipts))
	}
	b := c.receipts[0]
	if raw, _ := json.Marshal(b); b["choice"] != true || b["declined_at"] != "2025-03-02T09:00:00Z" || b["undecided_at"] != "2025-03-02T09:00:00Z" || b["choice_text_sha256"] != strings.Repeat("c", 64) || strings.Contains(string(raw), "m1") {
		t.Errorf("sent %s", raw)
	}
	v, _, _ := s.Get(ctx, termsnotice.KeyState)
	if e := termsnotice.ParseState(v, "store-1")[n.ID]; e.ChoiceDay != "2025-04-03" || !e.DeclinedSent {
		t.Errorf("record %+v", e)
	}
}
