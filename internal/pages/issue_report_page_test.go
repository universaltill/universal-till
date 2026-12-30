package pages

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/issuereport"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

func withTempIssueReportDir(t *testing.T) {
	t.Helper()
	orig := issuereport.PendingDir
	issuereport.PendingDir = t.TempDir()
	t.Cleanup(func() { issuereport.PendingDir = orig })
}

func newIssueReportTestMux(t *testing.T) *http.ServeMux {
	t.Helper()
	mux, _ := newIssueReportTestMuxDeps(t)
	return mux
}

func newIssueReportTestMuxDeps(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)

	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatalf("i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")

	cfg := &config.Config{Theme: "default"}
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	// AuthSvc (ut-docs#713): /report-issue and its API are now
	// canPerform()-gated, which queries role_permissions for real via
	// AuthSvc.Can() — seedForPages already seeds it (manager/admin/
	// super_admin granted "issue_reporting").
	dp := &common.Deps{Cfg: cfg, Db: db, State: state,
		Menu: []common.MenuItem{}, Settings: settings.NewStore(db), AuthSvc: auth.NewService(db)}
	mux := http.NewServeMux()
	registerIssueReportPage(mux, dp)
	return mux, dp
}

func TestReportIssuePage_ManagerOnly(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	get := func(u *auth.User) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/report-issue", nil)
		if u != nil {
			req = auth.WithUser(req, *u)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	if rec := get(nil); rec.Code != http.StatusForbidden {
		t.Fatalf("no session = %d, want 403", rec.Code)
	}
	if rec := get(&auth.User{ID: "cashier-1", Role: "cashier"}); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier = %d, want 403", rec.Code)
	} else if body := rec.Body.String(); !strings.Contains(body, `class="nav"`) {
		// ut-docs#1458: GET /report-issue must render the full layout on
		// 403 too, not a bare rail-less body (same fix class as #1455).
		t.Fatalf("cashier's 403 on GET /report-issue has no nav rail:\n%s", body)
	}
	rec := get(&auth.User{ID: "mgr-1", Role: "manager"})
	if rec.Code != http.StatusOK {
		t.Fatalf("manager = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	// super_admin broadens vs. isManagerOrAuthOff (manager/admin only,
	// per #555) — accepted, and pinned here so a regression to the old gate
	// wouldn't silently pass this test on manager alone.
	if rec := get(&auth.User{ID: "super-1", Role: "super_admin"}); rec.Code != http.StatusOK {
		t.Fatalf("super_admin = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// The 🐞 nav chip mirrors the session-chip convention (TestSessionChip):
// an empty 200 when the operator isn't allowed to report issues — so
// nothing appears in the nav — and real button markup when they are.
func TestBugReportChip(t *testing.T) {
	mux := newIssueReportTestMux(t)

	get := func(u *auth.User) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/ui/bugreport-chip", nil)
		if u != nil {
			req = auth.WithUser(req, *u)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	if rec := get(nil); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "" {
		t.Fatalf("no-session chip: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec := get(&auth.User{ID: "c1", Role: "cashier"}); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "" {
		t.Fatalf("cashier chip: code=%d body=%q", rec.Code, rec.Body.String())
	}
	rec := get(&auth.User{ID: "m1", Role: "manager"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-testid="bugreport-toggle"`) {
		t.Fatalf("manager chip: code=%d body=%s", rec.Code, rec.Body.String())
	}
	// super_admin broadens vs. isManagerOrAuthOff (manager/admin only, per
	// #555) — pinned here so a regression of this handler's gate back to the
	// old one fails: without this case the chip's gate is the ONE
	// issue_reporting site no test distinguishes (review, ut-docs#713).
	if rec := get(&auth.User{ID: "s1", Role: "super_admin"}); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `data-testid="bugreport-toggle"`) {
		t.Fatalf("super_admin chip: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

// /report-issue keeps working as a route (it's the /menu tile's target) but
// no longer carries its own copy of the capture UI: it renders the shared
// panel already open (server-side class, no dependency on client JS).
func TestReportIssuePage_RendersPanelOpen(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/report-issue", nil)
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /report-issue = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="bugreport-panel"`) {
		t.Fatal("expected the shared bug-report panel in the page")
	}
	if !strings.Contains(body, `class="bugreport-panel open"`) {
		t.Fatal("expected the panel to render already open on /report-issue")
	}
	// The capture UI lives in the panel now — the page must not duplicate it.
	if n := strings.Count(body, `id="ir-note"`); n != 1 {
		t.Fatalf("capture textarea appears %d times, want exactly 1 (panel only)", n)
	}
}

// Ordinary pages render the panel too, but closed: the "open" class is only
// stamped server-side when the handler passes openBugReportPanel (i.e. on
// /report-issue). Rendered through the real layout with the flag unset.
func TestBugReportPanel_ClosedByDefault(t *testing.T) {
	mux := newIssueReportTestMux(t) // initializes i18n + chdir to repo root
	_ = mux

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	httpx.Render("ui/pages/report_issue.html", map[string]any{
		"title": "x", "theme": "default",
	})(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("render = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="bugreport-panel"`) {
		t.Fatal("expected the panel markup on every staff page")
	}
	if strings.Contains(body, `class="bugreport-panel open"`) {
		t.Fatal("panel must render closed when openBugReportPanel isn't set")
	}
}

func multipartIssueReport(t *testing.T, note string, includeAudio, includeVideo bool) (*bytes.Buffer, string) {
	t.Helper()
	return multipartIssueReportWithImages(t, note, includeAudio, includeVideo, nil)
}

// multipartIssueReportWithImages is multipartIssueReport plus repeated
// "image" file parts — one per entry in images, matching how the browser
// sends multiple captured screenshots under the same field name.
func multipartIssueReportWithImages(t *testing.T, note string, includeAudio, includeVideo bool, images [][]byte) (*bytes.Buffer, string) {
	t.Helper()
	body := &bytes.Buffer{}
	w := multipart.NewWriter(body)
	if note != "" {
		_ = w.WriteField("note", note)
	}
	// ut-docs#7914: the contact email is required, so every helper-built
	// report carries one; the missing/blank cases build their own body.
	_ = w.WriteField("contact_email", "owner@shop.example")
	if includeAudio {
		fw, err := w.CreateFormFile("audio", "audio.webm")
		if err != nil {
			t.Fatalf("create audio field: %v", err)
		}
		_, _ = fw.Write([]byte("fake-audio-bytes"))
	}
	if includeVideo {
		fw, err := w.CreateFormFile("video", "video.webm")
		if err != nil {
			t.Fatalf("create video field: %v", err)
		}
		_, _ = fw.Write([]byte("fake-video-bytes"))
	}
	for i, img := range images {
		fw, err := w.CreateFormFile("image", fmt.Sprintf("image-%d.png", i))
		if err != nil {
			t.Fatalf("create image field: %v", err)
		}
		_, _ = fw.Write(img)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	return body, w.FormDataContentType()
}

// io.LimitReader alone would silently truncate an oversized recording into
// a corrupted file while the till still reports success — readCappedOrReject
// must reject instead once the source exceeds the limit.
func TestReadCappedOrReject(t *testing.T) {
	within, err := readCappedOrReject(strings.NewReader("12345"), 5)
	if err != nil {
		t.Fatalf("exactly-at-limit read should succeed: %v", err)
	}
	if string(within) != "12345" {
		t.Fatalf("got %q, want %q", within, "12345")
	}

	if _, err := readCappedOrReject(strings.NewReader("123456"), 5); err == nil {
		t.Fatal("expected an error when the source exceeds the limit")
	}
}

func TestIssueReportAPI_ManagerOnly(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	body, ctype := multipartIssueReport(t, "printer jammed", true, false)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "cashier-1", Role: "cashier"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cashier POST = %d, want 403", rec.Code)
	}

	// super_admin broadens vs. isManagerOrAuthOff (manager/admin only, per
	// #555) — pinned so a regression of THIS handler's gate back to the old
	// one fails here rather than passing on the cashier case alone (review,
	// ut-docs#713).
	body, ctype = multipartIssueReport(t, "printer jammed", true, false)
	req = httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "super-1", Role: "super_admin"})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("super_admin POST = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestIssueReportAPI_RequiresNote(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	body, ctype := multipartIssueReport(t, "", false, false)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing note = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

func TestIssueReportAPI_AcceptsTypedNoteOnly(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	body, ctype := multipartIssueReport(t, "printer jammed, typed only", false, false)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("note-only save = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	bundles, err := issuereport.Pending()
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(bundles) != 1 {
		t.Fatalf("expected 1 saved bundle, got %d", len(bundles))
	}
}

// A note wrapped in whitespace (trailing newline from some client, stray
// leading space) must be trimmed before it's stored and before it decides
// whether a description was actually provided — otherwise "   " would pass
// the required-description check as non-empty while saving useless
// whitespace as the report's note.
// ut-docs#7817: voice notes are gone. A stale client that still sends an
// "audio" part is ignored: a note + audio report saves the note only and
// writes no audio file; an audio-only report (no note) is refused.
func TestIssueReportAPI_IgnoresStaleAudioPart(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)
	post := func(note string) *httptest.ResponseRecorder {
		body, ctype := multipartIssueReport(t, note, true, false)
		req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
		req.Header.Set("Content-Type", ctype)
		req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := post(""); rec.Code != http.StatusBadRequest {
		t.Fatalf("audio only = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if rec := post("typed note"); rec.Code != http.StatusOK {
		t.Fatalf("note + stale audio = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	bundles, _ := issuereport.Pending()
	if len(bundles) != 1 {
		t.Fatalf("want exactly 1 bundle, got %d", len(bundles))
	}
	for _, name := range []string{"audio.webm", "audio.m4a"} {
		if _, err := os.Stat(filepath.Join(bundles[0].Dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s written for a stale audio part (stat err %v)", name, err)
		}
	}
}

func TestIssueReportAPI_TrimsNoteBeforeStoring(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	body, ctype := multipartIssueReport(t, "  printer jammed, typed only  \n", false, false)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	bundles, err := issuereport.Pending()
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(bundles) != 1 {
		t.Fatalf("expected 1 saved bundle, got %d", len(bundles))
	}
	if bundles[0].Meta.Note != "printer jammed, typed only" {
		t.Errorf("Meta.Note = %q, want trimmed", bundles[0].Meta.Note)
	}

	whitespaceOnly, ctype2 := multipartIssueReport(t, "   \n\t  ", false, false)
	req2 := httptest.NewRequest(http.MethodPost, "/api/issue-reports", whitespaceOnly)
	req2.Header.Set("Content-Type", ctype2)
	req2 = auth.WithUser(req2, auth.User{ID: "mgr-1", Role: "manager"})
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("whitespace-only note = %d, want 400: %s", rec2.Code, rec2.Body.String())
	}
}

func TestIssueReportAPI_SavesBundleLocally(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	body, ctype := multipartIssueReport(t, "till froze on tender", true, true)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"id"`) {
		t.Fatalf("expected a report id in the response, got: %s", rec.Body.String())
	}

	bundles, err := issuereport.Pending()
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(bundles) != 1 {
		t.Fatalf("expected 1 saved bundle, got %d", len(bundles))
	}
	if bundles[0].Meta.Note != "till froze on tender" {
		t.Errorf("Note = %q, want %q", bundles[0].Meta.Note, "till froze on tender")
	}
	if bundles[0].VideoPath == "" {
		t.Error("expected VideoPath to be set — a screen recording was included")
	}
}

// The operator's UI locale at capture time (ut-docs#397) must land on the
// saved bundle, resolved exactly the way every page render resolves it
// (httpx.ResolveLocale: ?lang= query, then the ut_lang cookie, then the
// configured default) — here via the ut_lang cookie, the steady-state an
// operator who picked a language is actually in.
func TestIssueReportAPI_CapturesOperatorLocale(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	body, ctype := multipartIssueReport(t, "locale note", true, false)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	// ut-docs#2135: an override records the shop context it was chosen
	// against, and is honoured only while that context still stands.
	req.AddCookie(&http.Cookie{Name: "ut_lang", Value: httpx.LocaleOverrideValue("fa")})
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	bundles, err := issuereport.Pending()
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(bundles) != 1 {
		t.Fatalf("expected 1 saved bundle, got %d", len(bundles))
	}
	if bundles[0].Meta.Locale != "fa" {
		t.Errorf("Meta.Locale = %q, want %q (from the ut_lang cookie)", bundles[0].Meta.Locale, "fa")
	}
}

// A locale outside the shipped set (a hand-edited cookie, a stale value from
// a locale this build no longer ships) must not reach the saved bundle
// as-is — it goes on to Whisper's language param downstream (ut-docs#397),
// and an unrecognized code there risks a permanently-failing transcription
// rather than a harmless template-lookup miss. Falls back to "" (the same
// "unknown, auto-detect" value an unset locale already carries), not to the
// raw unchecked string.
func TestIssueReportAPI_UnknownLocaleFallsBackToEmpty(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	body, ctype := multipartIssueReport(t, "locale note", true, false)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req.AddCookie(&http.Cookie{Name: "ut_lang", Value: httpx.LocaleOverrideValue("klingon")})
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	bundles, err := issuereport.Pending()
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(bundles) != 1 {
		t.Fatalf("expected 1 saved bundle, got %d", len(bundles))
	}
	if bundles[0].Meta.Locale != "" {
		t.Errorf("Meta.Locale = %q, want %q (unrecognized locale must fall back to auto-detect, not pass through)", bundles[0].Meta.Locale, "")
	}
}

// With no lang query and no ut_lang cookie the handler still saves — the
// bundle just carries the resolved default ("en", set by newIssueReportTestMux's
// httpx.InitI18n), never an error.
func TestIssueReportAPI_LocaleDefaultsWhenUnset(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	body, ctype := multipartIssueReport(t, "typed note, default locale", false, false)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	bundles, err := issuereport.Pending()
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(bundles) != 1 {
		t.Fatalf("expected 1 saved bundle, got %d", len(bundles))
	}
	if bundles[0].Meta.Locale != "en" {
		t.Errorf("Meta.Locale = %q, want %q (the configured default)", bundles[0].Meta.Locale, "en")
	}
}

// Multiple captured screenshots (ut-docs#347) must all be saved, in order,
// on the resulting bundle.
func TestIssueReportAPI_SavesMultipleImages(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	images := [][]byte{[]byte("fake-png-0"), []byte("fake-png-1"), []byte("fake-png-2")}
	body, ctype := multipartIssueReportWithImages(t, "till froze on tender", false, false, images)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	bundles, err := issuereport.Pending()
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(bundles) != 1 {
		t.Fatalf("expected 1 saved bundle, got %d", len(bundles))
	}
	if len(bundles[0].ImagePaths) != 3 {
		t.Fatalf("expected 3 ImagePaths, got %d: %v", len(bundles[0].ImagePaths), bundles[0].ImagePaths)
	}
}

// A report with no screenshots at all (note-only, exactly today's behaviour)
// must be entirely unaffected by the new image handling.
func TestIssueReportAPI_ZeroImagesUnaffected(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	body, ctype := multipartIssueReportWithImages(t, "note only, no images", false, false, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	bundles, err := issuereport.Pending()
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(bundles) != 1 {
		t.Fatalf("expected 1 saved bundle, got %d", len(bundles))
	}
	if len(bundles[0].ImagePaths) != 0 {
		t.Errorf("ImagePaths = %v, want empty", bundles[0].ImagePaths)
	}
}

// One oversized screenshot among otherwise-valid ones must reject the whole
// request with 400 and must not leave a partial bundle behind.
//
// Be precise about what this actually exercises: the 400 comes from
// http.MaxBytesReader tripping inside ParseMultipartForm, NOT from the
// per-image readCappedOrReject check — the body cap and the per-part cap are
// both issueReportMaxBytes, so no single part can ever exceed the cap without
// the whole body having exceeded it first. The per-image check is therefore
// unreachable defensive code (exactly as the pre-existing audio/video checks
// are), and this test would pass even with the image handling removed. It is
// a guard on the outcome the operator sees — reject, save nothing — not on
// the image code path.
func TestIssueReportAPI_OversizedImageRejectsAndSavesNothing(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)

	oversized := bytes.Repeat([]byte("x"), issueReportMaxBytes+1)
	images := [][]byte{[]byte("fake-png-0"), oversized}
	body, ctype := multipartIssueReportWithImages(t, "till froze on tender", false, false, images)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized image = %d, want 400: %s", rec.Code, rec.Body.String())
	}

	bundles, err := issuereport.Pending()
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(bundles) != 0 {
		t.Fatalf("expected 0 saved bundles after a rejected oversized image, got %d", len(bundles))
	}
}

// ut-docs#924: POST /api/issue-reports used to leak the raw filesystem error
// via http.Error(w, err.Error(), ...) if issuereport.Save failed. Force a
// real Save failure (PendingDir pointed at a regular file, so its MkdirAll
// can't create a bundle directory under it) and assert the localized
// fallback shows, never the raw error text.
func TestIssueReportAPI_SaveErrorIsLocalized(t *testing.T) {
	mux := newIssueReportTestMux(t)

	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("create blocking file: %v", err)
	}
	orig := issuereport.PendingDir
	issuereport.PendingDir = blocker
	t.Cleanup(func() { issuereport.PendingDir = orig })

	body, ctype := multipartIssueReport(t, "printer jammed", false, false)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("save with blocked PendingDir = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Couldn't save the report") {
		t.Fatalf("save error body = %q, want the localized save_error message", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "not-a-dir") || strings.Contains(rec.Body.String(), "issuereport:") {
		t.Fatalf("save error body leaked raw filesystem error text: %q", rec.Body.String())
	}
}

// ut-docs#7815/#7914: contact email on the bug report (required).
func postIssueReportWithEmail(t *testing.T, mux *http.ServeMux, email string, withEmail bool) *httptest.ResponseRecorder {
	t.Helper()
	body := &bytes.Buffer{}
	w := multipart.NewWriter(body)
	_ = w.WriteField("note", "printer jammed")
	if withEmail {
		_ = w.WriteField("contact_email", email)
	}
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestIssueReportAPI_SavesContactEmail(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)
	if rec := postIssueReportWithEmail(t, mux, "owner@shop.example", true); rec.Code != http.StatusOK {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	bundles, _ := issuereport.Pending()
	if len(bundles) != 1 || bundles[0].Meta.ContactEmail != "owner@shop.example" {
		t.Fatalf("bundles = %+v", bundles)
	}
}

func TestIssueReportAPI_MissingOrBlankContactEmailRejects(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)
	for _, c := range []struct {
		name, v string
		with    bool
	}{{"no part", "", false}, {"empty", "", true}, {"whitespace", "  \n", true}} {
		rec := postIssueReportWithEmail(t, mux, c.v, c.with)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400: %s", c.name, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("X-UT-Field"); got != "contact_email" {
			t.Fatalf("%s: X-UT-Field = %q", c.name, got)
		}
		if !strings.Contains(rec.Body.String(), "Enter an email address") {
			t.Fatalf("%s: body = %q", c.name, rec.Body.String())
		}
	}
	if bundles, _ := issuereport.Pending(); len(bundles) != 0 {
		t.Fatalf("blank email saved %d bundle(s), want none", len(bundles))
	}
}

// An edited address (not the shop's) is the one stored.
func TestIssueReportAPI_EditedContactEmailIsStored(t *testing.T) {
	withTempIssueReportDir(t)
	mux, d := newIssueReportTestMuxDeps(t)
	if err := d.Settings.Set(t.Context(), shopdetails.KeyEmail, "shop@shop.example"); err != nil {
		t.Fatal(err)
	}
	if rec := postIssueReportWithEmail(t, mux, "cashier@other.example", true); rec.Code != http.StatusOK {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	bundles, _ := issuereport.Pending()
	if len(bundles) != 1 || bundles[0].Meta.ContactEmail != "cashier@other.example" {
		t.Fatalf("bundles = %+v", bundles)
	}
}

func TestIssueReportAPI_TrimsContactEmail(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)
	if rec := postIssueReportWithEmail(t, mux, "  owner@shop.example \n", true); rec.Code != http.StatusOK {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	bundles, _ := issuereport.Pending()
	if len(bundles) != 1 || bundles[0].Meta.ContactEmail != "owner@shop.example" {
		t.Fatalf("bundles = %+v", bundles)
	}
}

func TestIssueReportAPI_InvalidContactEmailRejectsAndSavesNothing(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)
	bad := []string{"a@b, c@d", "Bob <a@b.example>", "a‮@b.example", strings.Repeat("a", 250) + "@b.example", "not-an-email"}
	for _, v := range bad {
		rec := postIssueReportWithEmail(t, mux, v, true)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%q = %d, want 400: %s", v, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("X-UT-Field"); got != "contact_email" {
			t.Fatalf("%q: X-UT-Field = %q", v, got)
		}
		if !strings.Contains(rec.Body.String(), "Check the email address") {
			t.Fatalf("%q: body not the localized message: %q", v, rec.Body.String())
		}
	}
	if bundles, _ := issuereport.Pending(); len(bundles) != 0 {
		t.Fatalf("invalid email saved %d bundle(s), want none", len(bundles))
	}
}

func getBugReportContact(mux *http.ServeMux, u *auth.User) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/ui/bugreport-contact", nil)
	if u != nil {
		req = auth.WithUser(req, *u)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestBugReportContact_PrefillsShopEmail(t *testing.T) {
	mux, d := newIssueReportTestMuxDeps(t)
	if err := d.Settings.Set(t.Context(), shopdetails.KeyEmail, "hello@shop.example"); err != nil {
		t.Fatal(err)
	}
	rec := getBugReportContact(mux, &auth.User{ID: "m1", Role: "manager"})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `id="ir-contact-email"`) ||
		!strings.Contains(body, `value="hello@shop.example"`) {
		t.Fatalf("code=%d body=%s", rec.Code, body)
	}
	for _, want := range []string{`type="email"`, `autocomplete="off"`, `maxlength="254"`, `dir="ltr"`,
		`for="ir-contact-email"`, `data-hint`, `id="ir-contact-error"`, "Email for questions", `required`, `aria-required="true"`} {
		if !strings.Contains(body, want) {
			t.Errorf("partial lacks %s", want)
		}
	}
	if strings.Contains(body, "(optional)") {
		t.Error("label must not say optional (ut-docs#7914)")
	}
	if strings.Contains(body, "autofocus") || strings.Contains(body, `inputmode="none"`) {
		t.Error("partial must not set autofocus or inputmode=none (osk.js owns it)")
	}
}

func TestBugReportContact_EmptyWhenNoShopEmail(t *testing.T) {
	mux := newIssueReportTestMux(t)
	rec := getBugReportContact(mux, &auth.User{ID: "m1", Role: "manager"})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `id="ir-contact-email"`) || !strings.Contains(body, `value=""`) {
		t.Fatalf("field must render empty: code=%d body=%s", rec.Code, body)
	}
}

// A settings read error is an empty field, never a 500 (AC6).
func TestBugReportContact_EmptyOnSettingsReadError(t *testing.T) {
	mux, d := newIssueReportTestMuxDeps(t)
	broken := openPagesTestDB(t)
	broken.Close()
	d.Settings = settings.NewStore(broken)
	rec := getBugReportContact(mux, &auth.User{ID: "m1", Role: "manager"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `value=""`) {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestBugReportContact_EmptyForCashier(t *testing.T) {
	mux, d := newIssueReportTestMuxDeps(t)
	_ = d.Settings.Set(t.Context(), shopdetails.KeyEmail, "hello@shop.example")
	for _, u := range []*auth.User{nil, {ID: "c1", Role: "cashier"}} {
		rec := getBugReportContact(mux, u)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "" {
			t.Fatalf("user %v: code=%d body=%q", u, rec.Code, rec.Body.String())
		}
	}
}

// The panel loads the field once, on open — never on page load.
func TestBugReportPanel_ContactPlaceholderTriggersOnOpen(t *testing.T) {
	_ = newIssueReportTestMux(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	httpx.Render("ui/pages/report_issue.html", map[string]any{"title": "x", "theme": "default"})(rec, req)
	body := rec.Body.String()
	i := strings.Index(body, `id="ir-contact"`)
	if i < 0 {
		t.Fatal("panel lacks the #ir-contact placeholder")
	}
	tag := body[i:]
	tag = tag[:strings.Index(tag, ">")]
	if !strings.Contains(tag, `hx-get="/ui/bugreport-contact"`) || strings.Contains(tag, `hx-trigger="load"`) ||
		!strings.Contains(tag, "ut-bugreport-open") {
		t.Fatalf("placeholder = %s", tag)
	}
}

// ut-docs#7815 review: the prefill is a stored setting rendered into an
// attribute; a hostile value must stay inside value="…" (html/template
// attribute escaping), never break out into markup.
func TestBugReportContact_PrefillIsAttributeEscaped(t *testing.T) {
	mux, d := newIssueReportTestMuxDeps(t)
	hostile := `"><script>alert(1)</script><x a="`
	if err := d.Settings.Set(t.Context(), shopdetails.KeyEmail, hostile); err != nil {
		t.Fatal(err)
	}
	body := getBugReportContact(mux, &auth.User{ID: "m1", Role: "manager"}).Body.String()
	if strings.Contains(body, "<script>") || strings.Contains(body, `"><script`) || strings.Contains(body, `<x a=`) {
		t.Fatalf("prefill broke out of the attribute: %s", body)
	}
	if !strings.Contains(body, `value="&#34;&gt;&lt;script&gt;`) {
		t.Fatalf("prefill not attribute-escaped: %s", body)
	}
}

// ut-docs#8118: the last manager restart rides in meta.json, read from the
// audit row (not the per-process log ring), never naming the approver.
func TestIssueReportPost_CarriesLastRestartFromDB(t *testing.T) {
	withTempIssueReportDir(t)
	mux := newIssueReportTestMux(t)
	db := openPagesTestDB(t)
	repo := data.NewPOSRepo(db)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	// The audit row names its approver (as the restart handler writes it);
	// that id must never reach meta.json.
	if _, err := db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('restart-approver-91','restart-approver-91','Restart Approver','manager',1)`); err != nil {
		t.Fatal(err)
	}
	if err := repo.InsertAudit(context.Background(), nil, "restart-approver-91", "settings", "-", "till_restart",
		map[string]any{"mechanism": "reexec", "platform": runtime.GOOS}, at.Format(time.RFC3339), ""); err != nil {
		t.Fatal(err)
	}
	orig := issuereport.LastRestartLookup
	t.Cleanup(func() { issuereport.LastRestartLookup = orig })
	issuereport.LastRestartLookup = func(since time.Time) (issuereport.Restart, bool, error) {
		tr, ok, err := repo.LastTillRestartSince(context.Background(), since)
		return issuereport.Restart{At: tr.At, Mechanism: tr.Mechanism, Platform: tr.Platform}, ok, err
	}

	body, ctype := multipartIssueReport(t, "after restart", false, false)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "mgr-approver-77", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	bundles, err := issuereport.Pending()
	if err != nil || len(bundles) != 1 {
		t.Fatalf("pending: %v %d", err, len(bundles))
	}
	lr := bundles[0].Meta.LastRestart
	if lr == nil || !lr.At.Equal(at) || lr.Mechanism != "reexec" || lr.Platform != runtime.GOOS {
		t.Fatalf("last_restart = %+v", lr)
	}
	raw, err := os.ReadFile(filepath.Join(bundles[0].Dir, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "restart-approver-91") {
		t.Fatalf("meta.json names the approver: %s", raw)
	}
}

// turnPartnerNoticeOn is the till release that carries the notice.
func turnPartnerNoticeOn(t *testing.T) {
	t.Helper()
	was := httpx.PartnerNoticeOn.Swap(true)
	t.Cleanup(func() { httpx.PartnerNoticeOn.Store(was) })
}

// reportPanel renders the report panel in a language.
func reportPanel(t *testing.T, lang string) string {
	t.Helper()
	_ = newIssueReportTestMux(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/?lang="+lang, nil)
	httpx.Render("ui/pages/report_issue.html", map[string]any{"title": "x", "theme": "default"})(rec, req)
	return rec.Body.String()
}

// ut-docs#8757: this build ships neither the notice nor the marker. Turning it
// on takes the wording Legal approved and a till release.
func TestBugReportPanel_DefaultBuildHasNoPartnerNotice(t *testing.T) {
	if httpx.PartnerNoticeInBuild {
		t.Fatal("the partner notice is compiled in: that needs the approved wording (ut-docs#8757)")
	}
	body := reportPanel(t, "en")
	for _, not := range []string{"ir-partner-", "partner_notice", "support partner", "I have read this"} {
		if strings.Contains(body, not) {
			t.Errorf("the default build renders %q", not)
		}
	}
}

func TestBugReportPanel_SaysTheSupportPartnerCanRead(t *testing.T) {
	turnPartnerNoticeOn(t)
	body := reportPanel(t, "en")
	i := strings.Index(body, `id="ir-partner-notice"`)
	if i < 0 {
		t.Fatal("the panel does not say who can read the report (#ir-partner-notice missing)")
	}
	el := body[i:]
	el = el[:strings.Index(el, "</label>")]
	if !strings.Contains(el, `data-notice-version="1"`) {
		t.Errorf("notice carries no version: %s", el)
	}
	for _, want := range []string{"support partner", "email address", "I have read this."} {
		if !strings.Contains(el, want) {
			t.Errorf("notice does not say %q: %s", want, el)
		}
	}
	// The required email field follows it, so nobody reaches the end of the
	// form without passing the text.
	if c := strings.Index(body, `id="ir-contact"`); c < i {
		t.Errorf("notice at %d must come before the contact field at %d", i, c)
	}
}

// A till in a language the text is not translated to tells the reporter nothing
// they can be expected to read, so it shows no English text and sends no marker.
func TestBugReportPanel_NoPartnerNoticeWithoutATranslation(t *testing.T) {
	turnPartnerNoticeOn(t)
	for _, lang := range []string{"fa", "tr", "ar"} {
		if _, ok := httpx.TExact(lang, "issuereport.partner_notice_v1"); ok {
			continue // translated since: the notice belongs there
		}
		if body := reportPanel(t, lang); strings.Contains(body, "partner-notice") || strings.Contains(body, "partner_notice") {
			t.Errorf("%s: the panel carries the untranslated notice", lang)
		}
	}
}

// ut-docs#8757: only a panel that showed the text sends its version. A page
// cached from an older till sends none, and that report stays staff-only. The
// save checks again: the build must carry the notice and the language must have
// the text, whatever the page sent.
func TestIssueReportAPI_PartnerNotice(t *testing.T) {
	for _, tc := range []struct {
		name string
		on   bool
		lang string
		send []string
		want string
	}{
		{"shown", true, "en", []string{"1"}, "1"},
		{"old panel", true, "en", nil, ""},
		{"malformed", true, "en", []string{"yes"}, ""},
		{"another version", true, "en", []string{"2"}, ""},
		{"default build", false, "en", []string{"1"}, ""},
		{"language without the text", true, "fa", []string{"1"}, ""},
		{"a language the till does not offer", true, "zz", []string{"1"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.on {
				turnPartnerNoticeOn(t)
			}
			if _, ok := httpx.TExact("fa", "issuereport.partner_notice_v1"); ok && tc.lang == "fa" {
				t.Skip("translated since")
			}
			withTempIssueReportDir(t)
			mux := newIssueReportTestMux(t)
			body := &bytes.Buffer{}
			w := multipart.NewWriter(body)
			_ = w.WriteField("note", "printer jammed")
			_ = w.WriteField("contact_email", "owner@shop.example")
			for _, v := range tc.send {
				_ = w.WriteField("partner_notice", v)
			}
			_ = w.Close()
			req := httptest.NewRequest(http.MethodPost, "/api/issue-reports?lang="+tc.lang, body)
			req.Header.Set("Content-Type", w.FormDataContentType())
			req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
			}
			bundles, _ := issuereport.Pending()
			if len(bundles) != 1 || bundles[0].Meta.PartnerNotice != tc.want {
				t.Fatalf("bundles = %+v, want partner notice %q", bundles, tc.want)
			}
		})
	}
}
