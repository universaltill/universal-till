package pages

import (
	"encoding/json"
	"html"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/noticeread"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#9045: a privacy/registration notice shows wholly in one language or
// wholly in English, and the read record names the language really shown.

// noticeKeyRe matches a notice key a template renders.
var noticeKeyRe = regexp.MustCompile(`T "((?:notice\.read|registration\.notice)\.[a-z0-9_.]+)"`)

// Keys under the two namespaces that are NOT lines of the notice: reminders,
// buttons after the fact and the choice block.
var notNoticeLines = map[string]bool{
	"notice.read.banner": true, "notice.read.banner_cta": true,
	"notice.read.later": true, "notice.read.later_hint": true, "notice.read.done": true,
	"notice.read.choice_heading": true, "notice.read.no_details": true, "notice.read.edit_details": true,
	"registration.notice.prompt": true,
}

// uiTemplates is the source of every page template, so a notice line on a new
// page or partial is checked too.
func uiTemplates(t *testing.T) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(repoPath("web/ui"), func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || filepath.Ext(path) != ".html" {
			return err
		}
		raw, err := os.ReadFile(path)
		out = append(out, string(raw))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// noticeLineKeys is every notice line the templates render, read from the
// templates so this file holds no second copy of noticeread.NoticeTextKeys.
func noticeLineKeys(t *testing.T) []string {
	t.Helper()
	var keys []string
	for _, src := range uiTemplates(t) {
		for _, m := range noticeKeyRe.FindAllStringSubmatch(src, -1) {
			if !notNoticeLines[m[1]] && !strings.HasPrefix(m[1], "notice.read.choice") && !slices.Contains(keys, m[1]) {
				keys = append(keys, m[1])
			}
		}
	}
	return keys
}

func TestNoticeTextKeys_CoverEveryNoticeLine(t *testing.T) {
	rendered := noticeLineKeys(t)
	if len(rendered) < 20 {
		t.Fatalf("found only %d notice lines in the templates", len(rendered))
	}
	for _, k := range rendered {
		if !slices.Contains(noticeread.NoticeTextKeys, k) {
			t.Errorf("%s is rendered in a notice but not in noticeread.NoticeTextKeys", k)
		}
	}
	en := readEN(t)
	for _, k := range noticeread.NoticeTextKeys {
		if en[k] == "" {
			t.Errorf("%s is listed but has no English text", k)
		}
		if !slices.Contains(rendered, k) {
			t.Errorf("%s is listed but no template renders it", k)
		}
	}
}

// Lines of the sharing notice beside the contact details.
var shareKeyRe = regexp.MustCompile(`T "(setup\.details\.(?:share_[a-z_]+|kept_local|contact_name_hint)|settings\.shop_details\.(?:unshare_confirm|paid_[a-z_]+|status_off|remove_hint))"`)

// Texts beside the notices that are not part of one: each follows its own key.
var besideNoticeKeys = []string{"notice.read.done", "settings.registration.status.not_registered", "settings.registration.no_checkin"}

func shareLineKeys(t *testing.T) []string {
	t.Helper()
	var keys []string
	for _, src := range uiTemplates(t) {
		for _, m := range shareKeyRe.FindAllStringSubmatch(src, -1) {
			if !slices.Contains(keys, m[1]) {
				keys = append(keys, m[1])
			}
		}
	}
	return keys
}

// wireNoticeLocale wires the real English file and a made-up "ar" file holding
// every notice, sharing-notice and beside-notice line except missing. Call after newFullAuthDeps.
func wireNoticeLocale(t *testing.T, missing ...string) {
	t.Helper()
	enRaw, err := os.ReadFile(repoPath("web/locales/en.json"))
	if err != nil {
		t.Fatal(err)
	}
	ar := map[string]string{}
	for _, k := range slices.Concat(noticeLineKeys(t), shareLineKeys(t), besideNoticeKeys) {
		if !slices.Contains(missing, k) {
			ar[k] = "AR " + k
		}
	}
	arRaw, err := json.Marshal(ar)
	if err != nil {
		t.Fatal(err)
	}
	i18n, err := config.NewI18nFS(fstest.MapFS{"en.json": {Data: enRaw}, "ar.json": {Data: arRaw}}, "en")
	if err != nil {
		t.Fatal(err)
	}
	prevDefault := httpx.DefaultLocale()
	httpx.InitI18n(i18n, "en")
	t.Cleanup(func() {
		initAuthTestI18n(t)
		httpx.SetDefaultLocale(prevDefault)
	})
}

// assertNoticeLanguage checks every listed line on a page is in one language.
func assertNoticeLanguage(t *testing.T, page, body string, keys []string, lang string) {
	t.Helper()
	en := readEN(t)
	text := html.UnescapeString(body)
	for _, k := range keys {
		isAR, isEN := strings.Contains(text, "AR "+k+"<"), strings.Contains(text, ">"+en[k]+"<") || strings.Contains(text, ">"+en[k]+" <")
		if lang == "ar" && (!isAR || isEN) {
			t.Errorf("%s: %s not shown in Arabic (ar=%v en=%v)", page, k, isAR, isEN)
		}
		if lang == "en" && (isAR || !isEN) {
			t.Errorf("%s: %s not shown in English (ar=%v en=%v)", page, k, isAR, isEN)
		}
	}
}

func tagWith(t *testing.T, body, marker string) string {
	t.Helper()
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatalf("no %s on the page", marker)
	}
	start := strings.LastIndex(body[:i], "<")
	return body[start : i+strings.Index(body[i:], ">")+1]
}

var wizardNoticeKeys = []string{
	"notice.read.title", "notice.read.lead", "notice.read.sent_heading", "notice.read.sent_wizard",
	"notice.read.why", "notice.read.never", "notice.read.stop_wizard_v2", "notice.read.effect",
	"notice.read.receipt_setup", "notice.read.confirm",
	"registration.notice.v3.title", "registration.notice.v3.body", "registration.notice.v4.receipt",
	"registration.notice.v3.retention", "registration.notice.v3.controller",
}

var pageNoticeKeys = []string{
	"notice.read.lead", "notice.read.sent", "notice.read.why", "notice.read.never", "notice.read.stop_v2",
	"notice.read.effect", "notice.read.receipt", "notice.read.confirm",
	"registration.notice.v3.body", "registration.notice.v4.receipt", "registration.notice.v3.retention",
}

func TestNoticeIsWhollyOneLanguage_9045(t *testing.T) {
	for _, tc := range []struct {
		name, lang, dir string
		missing         []string
	}{
		{"one legal line missing", "en", "ltr", []string{"registration.notice.v3.retention"}},
		{"all lines translated", "ar", "rtl", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupMux, _, _ := newFullAuthDeps(t)
			_, d := noticeMux(t)
			pageMux := http.NewServeMux()
			registerNoticeRead(pageMux, d)
			wireNoticeLocale(t, tc.missing...)

			if got := httpx.NoticeLocale("ar"); got != tc.lang {
				t.Errorf("NoticeLocale(ar) = %q, want %q", got, tc.lang)
			}
			want := `lang="` + tc.lang + `" dir="` + tc.dir + `"`

			wizard := getSetup(setupMux, "?lang=ar", "").Body.String()
			assertNoticeLanguage(t, "wizard", wizard, wizardNoticeKeys, tc.lang)
			if tag := tagWith(t, wizard, `data-testid="notice-read-wizard"`); !strings.Contains(tag, want) {
				t.Errorf("wizard notice container %s lacks %s", tag, want)
			}

			req := httptest.NewRequest(http.MethodGet, "/notice-read?lang=ar", nil)
			req = auth.WithUser(req, mgrUser)
			rec := httptest.NewRecorder()
			pageMux.ServeHTTP(rec, req)
			page := rec.Body.String()
			assertNoticeLanguage(t, "/notice-read", page, pageNoticeKeys, tc.lang)
			for _, marker := range []string{`data-testid="registration-notice"`, `data-testid="notice-read-lead"`, `data-testid="notice-read-effect"`, `data-testid="notice-read-receipt-line"`} {
				if tag := tagWith(t, page, marker); !strings.Contains(tag, want) {
					t.Errorf("/notice-read %s lacks %s", tag, want)
				}
			}

			confirm := postForm(pageMux, "/api/notice-read/confirm?lang=ar", confirmForm(noticeLangOf(page)), &mgrUser)
			if confirm.Code != http.StatusOK {
				t.Fatalf("confirm = %d: %s", confirm.Code, confirm.Body.String())
			}
			if got := nset(t, d, noticeread.KeyReadLocale); got != tc.lang {
				t.Errorf("confirm recorded %q, want %q", got, tc.lang)
			}
		})
	}
}

// The wizard's record is what the wizard showed: finishing moves the shop to
// the country's language, which retires the wizard's own language cookie.
func TestWizardRecordsTheLanguageShown_9045(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		missing    []string
	}{
		{"arabic wizard, UK shop", "ar", nil},
		{"arabic wizard with a line missing", "en", []string{"notice.read.why"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, _, d := newFullAuthDeps(t)
			wireNoticeLocale(t, tc.missing...)
			shown := noticeLangOf(getSetup(mux, "?lang=ar", "").Body.String())
			form := wizardForm7717(url.Values{"notice_read": {"1"}})
			maps.Copy(form, shown)
			req := httptest.NewRequest(http.MethodPost, "/api/setup", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.AddCookie(&http.Cookie{Name: "ut_lang", Value: httpx.LocaleOverrideValue("ar")})
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("finish = %d: %s", rec.Code, rec.Body.String())
			}
			if got := httpx.DefaultLocale(); got != "en-GB" {
				t.Fatalf("shop locale = %q, want en-GB", got)
			}
			if got := nset(t, d, noticeread.KeyReadLocale); got != tc.want {
				t.Errorf("receipt locale = %q, want %q", got, tc.want)
			}
			rows, err := data.NewPOSRepo(d.Db).ListAudit(t.Context(), data.AuditFilters{EntityType: "settings"})
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.Action == noticeread.AuditRead && !strings.Contains(row.DataJSON, `"locale":"`+tc.want+`"`) {
					t.Errorf("audit = %s, want locale %s", row.DataJSON, tc.want)
				}
			}
		})
	}
}

var noticeLangRe = regexp.MustCompile(`name="notice_lang" value="([^"]*)"`)

// noticeLangOf is the shown-language field a page's form would post; empty
// when the page carries none.
func noticeLangOf(page string) url.Values {
	f := url.Values{}
	if m := noticeLangRe.FindStringSubmatch(page); m != nil {
		f.Set("notice_lang", html.UnescapeString(m[1]))
	}
	return f
}

func noticePageMux(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	_, d := noticeMux(t)
	mux := http.NewServeMux()
	registerNoticeRead(mux, d)
	return mux, d
}

func managerGet(mux *http.ServeMux, path string) string {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, auth.WithUser(httptest.NewRequest(http.MethodGet, path, nil), mgrUser))
	return rec.Body.String()
}

// The pack can arrive between the page being drawn and the button being
// pressed: the record names what was on screen.
func TestNoticeReadRecordsTheLanguageRendered_9045(t *testing.T) {
	mux, d := noticePageMux(t)
	wireNoticeLocale(t, "notice.read.why")
	shown := noticeLangOf(managerGet(mux, "/notice-read?lang=ar"))
	wireNoticeLocale(t)
	if rec := postForm(mux, "/api/notice-read/confirm?lang=ar", confirmForm(shown), &mgrUser); rec.Code != http.StatusOK {
		t.Fatalf("confirm = %d: %s", rec.Code, rec.Body.String())
	}
	if got := nset(t, d, noticeread.KeyReadLocale); got != "en" {
		t.Errorf("English page, recorded %q, want en", got)
	}
}

func TestWizardRecordsTheLanguageRendered_9045(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	wireNoticeLocale(t, "notice.read.why")
	shown := noticeLangOf(getSetup(mux, "?lang=ar", "").Body.String())
	wireNoticeLocale(t)
	form := wizardForm7717(url.Values{"notice_read": {"1"}})
	maps.Copy(form, shown)
	req := httptest.NewRequest(http.MethodPost, "/api/setup", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "ut_lang", Value: httpx.LocaleOverrideValue("ar")})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("finish = %d: %s", rec.Code, rec.Body.String())
	}
	if got := nset(t, d, noticeread.KeyReadLocale); got != "en" {
		t.Errorf("English wizard, recorded %q, want en", got)
	}
}

// The posted field is believed only for English or the request's own
// language; anything else, and a page from before the field, records en.
func TestNoticeLangField_9045(t *testing.T) {
	for _, tc := range []struct{ name, lang, posted, want string }{
		{"absent", "ar", "", "en"},
		{"not the request's language", "ar", "fr", "en"},
		{"junk", "ar", "ar|x", "en"},
		{"junk on both sides", "zz!", "yy!", "en"},
		{"english page", "ar", "en", "en"},
		{"the request's language", "ar", "ar", "ar"},
		{"upper case", "AR", "AR", "ar"},
		{"underscore and case", "ar_qa", "AR-QA", "ar-QA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, d := noticePageMux(t)
			wireNoticeLocale(t)
			form := confirmForm(nil)
			if tc.posted != "" {
				form.Set("notice_lang", tc.posted)
			}
			rec := postForm(mux, "/api/notice-read/confirm?lang="+url.QueryEscape(tc.lang), form, &mgrUser)
			if rec.Code != http.StatusOK {
				t.Fatalf("confirm = %d: %s", rec.Code, rec.Body.String())
			}
			if got := nset(t, d, noticeread.KeyReadLocale); got != tc.want {
				t.Errorf("recorded %q, want %q", got, tc.want)
			}
		})
	}
}

// The manager-PIN dialog re-posts the confirm: the field travels with it.
func TestNoticeLangSurvivesThePINPrompt_9045(t *testing.T) {
	mux, _ := noticePageMux(t)
	wireNoticeLocale(t)
	rec := postForm(mux, "/api/notice-read/confirm?lang=ar", confirmForm(url.Values{"notice_lang": {"ar"}}), &cashUser)
	if got := noticeLangOf(rec.Body.String()).Get("notice_lang"); got != "ar" {
		t.Errorf("PIN prompt carries notice_lang %q, want ar: %s", got, rec.Body.String())
	}
}

// The whole round trip (Tester re-verify): the field the PIN dialog carries is
// what the approved confirm records, and a field naming another language is
// already English in the dialog.
func TestNoticeLangIsRecordedAfterThePINPrompt_9045(t *testing.T) {
	for _, tc := range []struct{ name, posted, want string }{
		{"arabic page", "ar", "ar"},
		{"english page", "en", "en"},
		{"another language", "fa", "en"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, d := noticePageMux(t)
			wireNoticeLocale(t)
			_, cashID := newElevationTestPrincipals(t, d, "mgr-nl", "cash-nl", "445566")
			cash := auth.User{ID: cashID, Role: "cashier"}
			prompt := postForm(mux, "/api/notice-read/confirm?lang=ar", confirmForm(url.Values{"notice_lang": {tc.posted}}), &cash)
			if nset(t, d, noticeread.KeyReadAt) != "" {
				t.Fatal("no PIN: receipt stored")
			}
			form := confirmForm(noticeLangOf(prompt.Body.String()))
			form.Set("override_pin", "445566")
			if rec := postForm(mux, "/api/notice-read/confirm?lang=ar", form, &cash); rec.Code != http.StatusOK {
				t.Fatalf("valid PIN = %d: %s", rec.Code, rec.Body.String())
			}
			if got := nset(t, d, noticeread.KeyReadLocale); got != tc.want {
				t.Errorf("after the PIN recorded %q, want %q", got, tc.want)
			}
		})
	}
}

// divBlocks are the <div> elements of a template that carry marker.
func divBlocks(src, marker string) []string {
	var out []string
	tags := regexp.MustCompile(`<div\b|</div>`)
	for from := 0; ; {
		i := strings.Index(src[from:], marker)
		if i < 0 {
			return out
		}
		start := strings.LastIndex(src[:from+i], "<div")
		depth, end := 0, len(src)
		for _, loc := range tags.FindAllStringIndex(src[start:], -1) {
			if src[start+loc[0]+1] == '/' {
				depth--
			} else {
				depth++
			}
			if depth == 0 {
				end = start + loc[1]
				break
			}
		}
		out = append(out, src[start:end])
		from += i + len(marker)
	}
}

func TestShareNoticeTextKeys_CoverEverySharingLine_9045(t *testing.T) {
	rendered := shareLineKeys(t)
	// Anything added inside a sharing block, whatever its key is called.
	anyT := regexp.MustCompile(`T "([a-z0-9_.]+)"`)
	buttons := map[string]bool{"settings.shop_details.more": true, "settings.shop_details.less": true}
	blocks := 0
	for _, f := range []string{"web/ui/pages/setup.html", "web/ui/pages/settings.html"} {
		raw, err := os.ReadFile(repoPath(f))
		if err != nil {
			t.Fatal(err)
		}
		for _, marker := range []string{`class="setup-share"`} {
			for _, block := range divBlocks(string(raw), marker) {
				blocks++
				for _, m := range anyT.FindAllStringSubmatch(block, -1) {
					if !buttons[m[1]] && !slices.Contains(noticeread.ShareNoticeTextKeys, m[1]) {
						t.Errorf("%s: %s is in a sharing block but not in noticeread.ShareNoticeTextKeys", f, m[1])
					}
				}
			}
		}
	}
	if blocks != 3 {
		t.Fatalf("found %d sharing blocks, want 3 (wizard, Shop details paid and unpaid)", blocks)
	}
	for _, k := range rendered {
		if !slices.Contains(noticeread.ShareNoticeTextKeys, k) {
			t.Errorf("%s is rendered but not in noticeread.ShareNoticeTextKeys", k)
		}
	}
	en := readEN(t)
	for _, k := range noticeread.ShareNoticeTextKeys {
		if en[k] == "" {
			t.Errorf("%s is listed but has no English text", k)
		}
		if !slices.Contains(rendered, k) {
			t.Errorf("%s is listed but no template renders it", k)
		}
		if slices.Contains(noticeread.NoticeTextKeys, k) {
			t.Errorf("%s is in both notice groups", k)
		}
	}
}

// The sharing notice is wholly one language too, apart from the privacy one.
func TestShareNoticeIsWhollyOneLanguage_9045(t *testing.T) {
	wizardKeys := []string{"setup.details.share_heading", "setup.details.share_notice", "setup.details.share_stop", "setup.details.share_more", "setup.details.kept_local"}
	choiceKeys := []string{"setup.details.share_notice", "setup.details.share_stop", "settings.shop_details.unshare_confirm"}
	for _, tc := range []struct {
		name, privacy, share string
		missing              []string
	}{
		{"a sharing line missing", "ar", "en", []string{"settings.shop_details.paid_notice"}},
		{"a privacy line missing", "en", "ar", []string{"notice.read.why"}},
		{"all translated", "ar", "ar", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupMux, _, d := newFullAuthDeps(t)
			pageMux := http.NewServeMux()
			registerNoticeRead(pageMux, d)
			registerSettings(pageMux, d)
			wireNoticeLocale(t, tc.missing...)
			attrs := func(l string) string {
				if l == "ar" {
					return `lang="ar" dir="rtl"`
				}
				return `lang="en" dir="ltr"`
			}
			want := attrs(tc.share)

			wizard := getSetup(setupMux, "?lang=ar", "").Body.String()
			assertNoticeLanguage(t, "wizard", wizard, []string{"notice.read.lead"}, tc.privacy)
			assertNoticeLanguage(t, "wizard", wizard, wizardKeys, tc.share)
			page := managerGet(pageMux, "/notice-read?lang=ar")
			assertNoticeLanguage(t, "/notice-read", page, choiceKeys, tc.share)
			settingsPage := managerGet(pageMux, "/settings?lang=ar")
			assertNoticeLanguage(t, "settings", settingsPage, choiceKeys, tc.share)
			// What is shared now, and how to stop: part of the same notice.
			assertNoticeLanguage(t, "settings", settingsPage, []string{"settings.shop_details.status_off", "settings.shop_details.remove_hint"}, tc.share)

			for _, c := range []struct{ page, body, marker string }{
				{"wizard", wizard, `class="setup-share"`},
				{"wizard hint", wizard, `class="hint-text" lang=`},
				{"/notice-read share label", page, `class="setup-share-tick notice-read-tick"`},
				{"/notice-read notice", page, `id="notice-read-share-notice"`},
				{"/notice-read stop", page, `id="notice-read-share-stop"`},
				{"settings heading", settingsPage, `class="setup-share-heading"`},
				{"settings label", settingsPage, `class="setup-share-tick"`},
				{"settings notice", settingsPage, `id="shop-details-notice-text"`},
				{"settings hint", settingsPage, `class="hint-text" lang=`},
				{"settings status", settingsPage, `data-testid="shop-details-status"`},
				{"settings how to stop", settingsPage, `data-testid="shop-details-remove-hint"`},
			} {
				if tag := tagWith(t, c.body, c.marker); !strings.Contains(tag, want) {
					t.Errorf("%s: %s lacks %s", c.page, tag, want)
				}
			}
		})
	}
}

// Read/registration status texts fall back to English one by one, and then
// read left to right.
func TestTextsBesideTheNoticeCarryTheirLanguage_9045(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		missing    []string
	}{
		{"untranslated", `lang="en" dir="ltr"`, besideNoticeKeys},
		{"translated", `lang="ar" dir="rtl"`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, d := noticePageMux(t)
			registerSettings(mux, d)
			wireNoticeLocale(t, tc.missing...)
			before := managerGet(mux, "/settings?lang=ar")
			for _, marker := range []string{`data-testid="cloud-record-status"`, `data-testid="cloud-record-last-checkin"`} {
				if tag := tagWith(t, before, marker); !strings.Contains(tag, tc.want) {
					t.Errorf("%s lacks %s", tag, tc.want)
				}
			}
			postForm(mux, "/api/notice-read/confirm?lang=ar", confirmForm(nil), &mgrUser)
			for _, path := range []string{"/settings?lang=ar", "/notice-read?lang=ar"} {
				if tag := tagWith(t, managerGet(mux, path), `data-testid="notice-read-done"`); !strings.Contains(tag, tc.want) {
					t.Errorf("%s: %s lacks %s", path, tag, tc.want)
				}
			}
		})
	}
}
