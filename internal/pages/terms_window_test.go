package pages

// Owner, 2 January 2027 (ut-docs#9081): the question about the terms is a small
// window that blocks the till for a manager until one of the three answers is pressed.

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

// signedView: the answer to Accept is the window's last view, which names what
// was signed and where the person goes on to.
func signedView(rec *httptest.ResponseRecorder, next string) bool {
	b := plainText(rec)
	return rec.Code == http.StatusOK && rec.Header().Get("HX-Redirect") == "" && rec.Header().Get("HX-Retarget") == "#terms-sign-window" &&
		strings.Contains(b, "Signed, thank you") && strings.Contains(b, "Merchant Terms") && strings.Contains(b, enroll.TermsVersion) &&
		strings.Contains(b, "Data Processing Agreement") && strings.Contains(b, "dpa-v9.9") && strings.Contains(b, `href="`+next+`"`)
}

// pollFrom is the status bar's own poll from an open page: what it is told.
func pollFrom(h http.Handler, page string, u *auth.User) string {
	rec := serveGate(h, gateReq("GET", "/ui/main-till-status", map[string]string{"HX-Request": "true", "HX-Current-URL": "http://127.0.0.1:8080" + page}), u)
	return rec.Header().Get("HX-Trigger")
}

func TestTermsWindow_BlocksAndLosesNoSentence(t *testing.T) {
	h, _ := openingTill(t, termsTestAsk())
	body := plainText(openPage(h, termsSignPath, &mgrUser))
	win := body[strings.Index(body, `<dialog id="terms-sign-window"`):]
	head := win[:strings.Index(win, ">")]
	win = win[:strings.Index(win, "</dialog>")]
	for _, want := range []string{" open", "data-ut-focus-trap", "aria-labelledby=", `aria-modal="true"`} {
		if !strings.Contains(head, want) {
			t.Errorf("the window lacks %q: %s", want, head)
		}
	}
	for _, not := range []string{"data-ut-escape-close", "data-ut-scrim-dismiss", "data-ut-no-scrim", "data-action=\"close", "common.close"} {
		if strings.Contains(win, not) {
			t.Errorf("the window can be closed without an answer: %s", not)
		}
	}
	if strings.Count(win, "data-testid=\"terms-sign-qr-button-") != 2 || strings.Count(win, `data-testid="terms-sign-doc-`) != 2 {
		t.Error("each document has its link and its QR button")
	}
	// Short: nothing long stands outside a "What happens if"; everything else is inside one.
	en, rest := readEN(t), win
	var more strings.Builder
	for {
		i := strings.Index(rest, `<details class="terms-sign-more"`)
		if i < 0 {
			break
		}
		j := i + strings.Index(rest[i:], "</details>")
		more.WriteString(rest[i:j])
		rest = rest[:i] + rest[j:]
	}
	for _, key := range []string{"terms.sign.why", "terms.sign.without_text", "terms.sign.export", "terms.sign.after_day"} {
		text := strings.ReplaceAll(en[key], "%s", isoDay("2025-04-01", "en"))
		if !strings.Contains(more.String(), text) || strings.Contains(rest, text) {
			t.Errorf("%s stands not behind a visible question", key)
		}
	}
	for _, key := range []string{"terms.sign.title", "terms.sign.by_day", "terms.sign.accept_lead", "terms.sign.who", "terms.accept.authority", "terms.sign.without", "terms.sign.undecided", "terms.sign.questions"} {
		if text := strings.ReplaceAll(en[key], "%s", isoDay("2025-04-01", "en")); !strings.Contains(rest, text) {
			t.Errorf("%s is not in sight", key)
		}
	}
}

// Every sentence of the window, in both of its forms, is in what the record names.
func TestTermsWindow_TheHashCoversEverySentence(t *testing.T) {
	en := readEN(t)
	for _, locked := range []bool{false, true} {
		n := termsTestAsk()
		if n.Locked = locked; locked {
			n.ChoiceDay = "2025-02-20"
		}
		h, _ := openingTill(t, n)
		body := plainText(openPage(h, termsSignPath, &mgrUser))
		win := body[strings.Index(body, `<dialog id="terms-sign-window"`):]
		win = win[:strings.Index(win, "</dialog>")]
		covered := map[string]bool{}
		for _, k := range termsSignTextKeys(n) {
			covered[k] = true
		}
		for k, v := range en {
			if !strings.HasPrefix(k, "terms.sign.") && !strings.HasPrefix(k, "terms.accept.") || covered[k] {
				continue
			}
			day := "2025-04-01"
			if locked {
				day = n.ChoiceDay
			}
			if text := strings.ReplaceAll(v, "%s", isoDay(day, "en")); strings.Contains(win, ">"+text+"<") {
				t.Errorf("locked %v: the window says %s, the hash does not cover it", locked, k)
			}
		}
	}
	open, locked := termsTestAsk(), termsTestAsk()
	if locked.Locked = true; choiceTextHash(open) == choiceTextHash(locked) {
		t.Error("the locked window has the record of the other one")
	}
}

func TestTermsWindow_ASecondPressGoesOn(t *testing.T) {
	h, d := openingTill(t, termsTestAsk())
	openPage(h, termsSignPath, &mgrUser)
	f := signForm()
	f.Set("next", "/items")
	for i := range 2 {
		if rec := openingPost(h, termsSignPathAccept, f, &mgrUser); !signedView(rec, "/items") {
			t.Fatalf("press %d = %d %q %s", i+1, rec.Code, rec.Header().Get("HX-Redirect"), rec.Body)
		}
	}
	if n, _ := auditData(t, d, "terms_accepted"); n != 1 {
		t.Errorf("%d audit rows for one signature", n)
	}
	// The other answer pressed in a second window afterwards changes nothing.
	if rec := openingPost(h, termsSignPathDecline, f, &mgrUser); rec.Header().Get("HX-Redirect") != "/items" || askEntry(t, d).DeclinedAt != "" {
		t.Error("a late press in another window is stuck or changed the answer")
	}
}

// An answer ends this opening for good, also when the cloud asks again in a minute.
func TestTermsWindow_AnAnswerEndsThisOpening(t *testing.T) {
	for _, path := range []string{termsSignPathAccept, termsSignPathDecline, termsSignPathUndecided} {
		h, d := openingTill(t, termsTestAsk())
		openPage(h, termsSignPath, &mgrUser)
		openingPost(h, path, signForm(), &mgrUser)
		_ = d.Settings.Set(t.Context(), termsnotice.KeyState, "") // as after the cloud asked again
		for _, p := range []string{"/", "/settings", "/reports", "/journal/7"} {
			if rec := openPage(h, p, &mgrUser); rec.Code != http.StatusOK {
				t.Errorf("%s: GET %s is still closed", path, p)
			}
		}
		if rec := openPage(openingHandler(d), "/", &mgrUser); !opensTerms(rec) {
			t.Errorf("%s: not asked at the next opening", path)
		}
	}
}

// What an open page hears from the status bar's poll.
func TestTermsWindow_OpenPagesHearOfTheQuestionAndOfItsAnswer(t *testing.T) {
	h, _ := openingTill(t, termsTestAsk())
	for page, want := range map[string]string{"/": "ut:terms-ask", "/settings": "ut:terms-ask", "/help/terms-notice": "", "/self-order": "", termsSignPath + "?next=/": ""} {
		if got := pollFrom(h, page, &mgrUser); got != want {
			t.Errorf("a manager on %s hears %q, want %q", page, got, want)
		}
	}
	if got := pollFrom(h, "/", &cashUser); got != "" {
		t.Errorf("a cashier hears %q", got)
	}
	if got := pollFrom(h, "/", nil); got != "" {
		t.Errorf("nobody signed in hears %q", got)
	}
	// Answered in one browser window: the other one on the page is told.
	openPage(h, termsSignPath, &mgrUser)
	openingPost(h, termsSignPathUndecided, signForm(), &mgrUser)
	if got := pollFrom(h, termsSignPath+"?next=/", &mgrUser); got != "ut:terms-passed" {
		t.Errorf("after \"I may not decide this\" the second window hears %q", got)
	}
	if got := pollFrom(h, "/", &mgrUser); got != "" {
		t.Errorf("an open till hears %q", got)
	}
	openingPost(h, termsSignPathAccept, signForm(), &mgrUser)
	if got := pollFrom(h, termsSignPath, &mgrUser); got != "ut:terms-answered" {
		t.Errorf("after the answer the second window hears %q", got)
	}
}

// A failed read: the open window is told to go, the till opens.
func TestTermsWindow_AFailedReadDoesNotCallAnybody(t *testing.T) {
	h, d := openingTill(t, termsTestAsk())
	if _, err := d.Db.Exec(`ALTER TABLE settings RENAME TO settings_gone`); err != nil {
		t.Fatal(err)
	}
	if got := pollFrom(h, "/", &mgrUser); got != "" {
		t.Errorf("an open page hears %q", got)
	}
	if rec := openPage(h, "/reports", &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("a failed read locks the till: %d", rec.Code)
	}
}

// "Open list" of the card payments line leads to /settings#settings-payments:
// the person lands on that list after the answer, not on top of Settings.
func TestTermsWindow_TheListThatWasAskedForComesAfterTheAnswer(t *testing.T) {
	h, _ := openingTill(t, termsTestAsk())
	boosted := map[string]string{"HX-Request": "true", "HX-Boosted": "true", httpx.ShellNavHeader: "1", "X-UT-Nav-Hash": "settings-payments"}
	rec := serveGate(h, gateReq("GET", "/settings", boosted), &mgrUser)
	dest := rec.Header().Get("HX-Redirect")
	u, err := url.Parse(dest)
	if err != nil || u.Path != termsSignPath || u.Query().Get("next") != "/settings#settings-payments" {
		t.Fatalf("the way to the list is lost: %q", dest)
	}
	openPage(h, dest, &mgrUser)
	f := signForm()
	f.Set("next", u.Query().Get("next"))
	if rec := openingPost(h, termsSignPathAccept, f, &mgrUser); !signedView(rec, "/settings#settings-payments") {
		t.Errorf("after Accept: %d %s", rec.Code, rec.Body)
	}
	boosted["X-UT-Nav-Hash"] = `x"><script>`
	h, _ = openingTill(t, termsTestAsk())
	if got := serveGate(h, gateReq("GET", "/settings", boosted), &mgrUser).Header().Get("HX-Redirect"); got != termsSignPath+"?next=%2Fsettings" {
		t.Errorf("a broken place is kept: %q", got)
	}
}

// A shell navigation never swaps the window into another page.
func TestTermsWindow_OpensAsAPageOfItsOwn(t *testing.T) {
	h, _ := openingTill(t, termsTestAsk())
	boosted := map[string]string{"HX-Request": "true", "HX-Boosted": "true", httpx.ShellNavHeader: "1"}
	if got := serveGate(h, gateReq("GET", termsSignPath+"?next=%2Fitems", boosted), &mgrUser).Header().Get("HX-Redirect"); got != termsSignPath+"?next=%2Fitems" {
		t.Errorf("HX-Redirect = %q", got)
	}
}

// A cashier sells on while an order is on the screen and after it.
func TestTermsWindow_ACashierIsNeverStopped(t *testing.T) {
	h, d := openingTill(t, termsTestAsk())
	for range 2 {
		for _, p := range []string{"/", "/orders", "/tables", "/shifts", "/journal/7"} {
			if rec := openPage(h, p, &cashUser); rec.Code != http.StatusOK {
				t.Errorf("GET %s stops a cashier: %d", p, rec.Code)
			}
		}
		d.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "tea", Name: "Tea", PriceCents: 250}, 1, nil)
	}
}
