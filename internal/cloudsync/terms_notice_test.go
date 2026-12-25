package cloudsync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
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
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			c.receipts = append(c.receipts, body)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"receipt": map[string]any{}}, "error": nil})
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
	got := termsnotice.ParsePulled(raw)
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
	if got := termsnotice.ParsePulled(raw); len(got) != 1 || got[0].ID != "dpa-v9.9" {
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
	_ = s.Set(ctx, termsnotice.KeyPulled, termsnotice.EncodePulled([]termsnotice.Notice{n}))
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
	_ = s.Set(ctx, termsnotice.KeyState, st.Encode())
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
	if e := termsnotice.ParseState(back)["dpa-v9.9"]; e.Reported != "read" || e.ReadBy != "user-7" {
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
	_ = s.Set(ctx, termsnotice.KeyState, st.Encode())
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
	st = termsnotice.ParseState(back)
	for i := 0; i < 3; i++ {
		st = termsnotice.Later(st, n, now)
	}
	_ = s.Set(ctx, termsnotice.KeyState, st.Encode())
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	syncTermsNotices(ctx, testCfg(srv.URL), s, nil)
	if len(c.receipts) != 2 || c.receipts[1]["stopped"] != true {
		t.Fatalf("after three Laters: %d receipts, last %v; want one more, with stopped", len(c.receipts), c.receipts[len(c.receipts)-1])
	}
}

// resetTermsNoticeSync forgets what this process remembers (a restart).
func resetTermsNoticeSync() {
	termsNoticeMem.Lock()
	defer termsNoticeMem.Unlock()
	termsNoticeMem.fetchedAt = time.Time{}
	termsNoticeMem.refused = nil
}
