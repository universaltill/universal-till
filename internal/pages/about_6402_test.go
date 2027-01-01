package pages

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/httpx"
)

// ut-docs#6402: the About screen carries Privacy notice, Terms, Open-source
// licences and Delete your account on EVERY channel, for every signed-in role
// (links, not manager-gated content), and never leads to a purchase page.

func TestAboutPage_LinksOnEveryChannelAndRole(t *testing.T) {
	roles := map[string]auth.User{"manager": mgrUser, "cashier": cashUser}
	for _, c := range allChannels {
		for roleName, u := range roles {
			t.Run(string(c)+"/"+roleName, func(t *testing.T) {
				withChannel(t, c)
				mux, _ := checkNowMux(t)
				registerAbout(mux, nil)
				code, body := ppGet(mux, "/about", u)
				if code != http.StatusOK {
					t.Fatalf("GET /about = %d", code)
				}
				// The licences link and version show everywhere. The three external
				// addresses show as links where the platform can follow them and as
				// plain text on a unix kiosk (crossdevicelinkactionable), so the
				// test holds on macOS, Windows and Linux CI alike.
				for _, want := range []string{
					`data-testid="about-licences-link"`, `href="/about/licences"`,
					`data-testid="about-version"`,
					aboutPrivacyURL, aboutTermsURL,
				} {
					if !strings.Contains(body, want) {
						t.Errorf("%s About missing %s", c, want)
					}
				}
				if !strings.Contains(body, `data-testid="about-privacy-link"`) && !strings.Contains(body, `data-testid="about-addresses"`) {
					t.Errorf("%s About shows the privacy address neither as a link nor as text", c)
				}
				// #6399: the delete-account row is there on every channel and points
				// at the real page (a link, or text on a unix kiosk).
				if !strings.Contains(body, `data-testid="about-delete-account-link"`) && !strings.Contains(body, `data-testid="about-addresses"`) {
					t.Errorf("%s About shows no delete-account link or address list", c)
				}
				if !strings.Contains(body, aboutDeleteAccountURL) {
					t.Errorf("%s About does not show the delete-account address", c)
				}
				low := strings.ToLower(body)
				for _, bad := range []string{"/plans", "checkout", "pricing"} {
					if strings.Contains(low, bad) {
						t.Errorf("%s About contains %q", c, bad)
					}
				}
			})
		}
	}
}

// Review M5: through the REAL auth middleware with real sessions, not
// auth.WithUser on the bare mux. Every role reads About and the in-app
// licences page (with a back link); a stranger is sent to login.
func TestAboutPage_ThroughRealAuthMiddleware(t *testing.T) {
	for _, role := range []string{"manager", "cashier"} {
		t.Run(role, func(t *testing.T) {
			mux, svc, d := newFullAuthDeps(t)
			registerAbout(mux, d)
			id, err := svc.Repo().CreateUser(t.Context(), "u-"+role, "U "+role, role)
			if err != nil {
				t.Fatal(err)
			}
			tok, err := svc.CreateSession(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			h := auth.Middleware(mux, svc)
			get := func(path string, withCookie bool) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				if withCookie {
					req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: tok})
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				return rec
			}
			if rec := get("/about", false); rec.Code == http.StatusOK {
				t.Fatalf("anonymous GET /about = 200, want a redirect to login")
			}
			if rec := get("/about", true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-testid="about-licences-link"`) {
				t.Fatalf("%s GET /about = %d", role, rec.Code)
			}
			rec := get("/about/licences", true)
			body := rec.Body.String()
			if rec.Code != http.StatusOK {
				t.Fatalf("%s GET /about/licences = %d", role, rec.Code)
			}
			for _, want := range []string{`data-testid="about-licences-back"`, `href="/about"`, `data-testid="about-licences-text"`, "Open-source licences used by Universal Till", `id="about-licences"`} {
				if !strings.Contains(body, want) {
					t.Errorf("%s licences page missing %q", role, want)
				}
			}
			if strings.Contains(body, `target="_blank"`) {
				t.Errorf("licences page must not open a new window")
			}
		})
	}
}

// Review M5: where a followed link has no way back (unix kiosk) the website
// addresses are shown as text, never as links or new-window targets.
func TestAboutPage_KioskShowsAddressesAsText(t *testing.T) {
	orig := httpx.CrossDeviceLinkActionable
	t.Cleanup(func() { httpx.CrossDeviceLinkActionable = orig })
	for _, actionable := range []bool{true, false} {
		mux, _ := checkNowMux(t)
		registerAbout(mux, nil)
		httpx.CrossDeviceLinkActionable = func() bool { return actionable } // after the mux: its helpers snapshot/reset httpx seams
		_, body := ppGet(mux, "/about", mgrUser)
		if strings.Contains(body, `target="_blank"`) != actionable {
			t.Errorf("actionable=%v: target=_blank present=%v", actionable, !actionable)
		}
		if strings.Contains(body, `href="`+aboutPrivacyURL+`"`) != actionable {
			t.Errorf("actionable=%v: privacy href mismatch", actionable)
		}
		if !actionable && !strings.Contains(body, aboutPrivacyURL) {
			t.Errorf("kiosk must still show the privacy address as text")
		}
		if !strings.Contains(body, `href="/about/licences"`) {
			t.Errorf("licences link is in-app and must always be a link")
		}
	}
}

// The iPhone, iPad and Android apps hand an outside link to the system browser,
// so About offers links there. It used to print the addresses and say "This
// device cannot open web links", which left no way from the app to the
// account-deletion page (Apple 5.1.1(v), Google Play account deletion).
func TestAboutPage_StoreAppsLinkToAccountDeletion(t *testing.T) {
	origLink, origOS := httpx.CrossDeviceLinkActionable, aboutGOOS
	t.Cleanup(func() { httpx.CrossDeviceLinkActionable, aboutGOOS = origLink, origOS })
	for _, tc := range []struct {
		goos string
		ch   buildinfo.InstallChannel
		link bool
	}{
		{"ios", buildinfo.ChannelAppStore, true},
		{"android", buildinfo.ChannelPlay, true},
		{"android", buildinfo.ChannelReader, false}, // the S710 has no browser
		{"linux", buildinfo.ChannelDirect, false},
	} {
		mux, _ := checkNowMux(t)
		registerAbout(mux, nil)
		httpx.CrossDeviceLinkActionable = func() bool { return false }
		aboutGOOS = tc.goos
		restore := buildinfo.OverrideChannelForTest(tc.ch)
		_, body := ppGet(mux, "/about", mgrUser)
		restore()
		if got := strings.Contains(body, `href="`+aboutDeleteAccountURL+`"`); got != tc.link {
			t.Errorf("%s/%v: delete-account link = %v, want %v", tc.goos, tc.ch, got, tc.link)
		}
		// An Android till may have no browser, or be pinned to this app: the
		// address is readable there next to the link.
		if got, want := strings.Contains(body, `data-testid="about-addresses"`), !tc.link || tc.goos == "android"; got != want {
			t.Errorf("%s/%v: address list shown = %v, want %v", tc.goos, tc.ch, got, want)
		}
	}
}

func TestAboutURLs(t *testing.T) {
	if !strings.HasSuffix(aboutPrivacyURL, "/legal/app-privacy/") {
		t.Errorf("privacy link must be the app privacy notice (#6398): %s", aboutPrivacyURL)
	}
	for name, u := range map[string]string{"privacy": aboutPrivacyURL, "terms": aboutTermsURL} {
		if !strings.HasPrefix(u, "https://") || !strings.Contains(u, "/en-gb/") {
			t.Errorf("%s URL %q: want https with the locale (en-gb) in the path", name, u)
		}
	}
}

func TestAboutPage_ShowsDataCreditsOnEveryRole(t *testing.T) {
	for roleName, u := range map[string]auth.User{"manager": mgrUser, "cashier": cashUser} {
		mux, _ := checkNowMux(t)
		registerAbout(mux, nil)
		_, body := ppGet(mux, "/about", u)
		for _, want := range []string{`data-testid="about-credits"`, "Data credits", "Place data", "GeoNames (geonames.org)", "CC BY 4.0", "Country names", "Unicode CLDR", "Unicode License v3"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s About lacks %q", roleName, want)
			}
		}
	}
}

// #6399 (Apple 5.1.1(v)): the delete-account address is the page on my. where
// the person deletes the account, and is not a checkout or plans path.
func TestAboutDeleteAccountURL_RealPageNoPurchasePath(t *testing.T) {
	const want = "https://my.universaltill.com/en-gb/account/delete"
	if aboutDeleteAccountURL != want {
		t.Fatalf("aboutDeleteAccountURL = %q, want %q", aboutDeleteAccountURL, want)
	}
	low := strings.ToLower(aboutDeleteAccountURL)
	for _, bad := range []string{"/plans", "checkout", "pricing", "/start"} {
		if strings.Contains(low, bad) {
			t.Errorf("delete URL contains %q", bad)
		}
	}
}

// Apple 5.1.1(v), Google Play: account deletion is easy to find in the app, so
// Settings has it too on the iPhone, iPad and Android apps. The card reader has
// no browser, and a computer has the About screen.
func TestSettingsPage_DeleteAccountRowInTheStoreApps(t *testing.T) {
	origLink, origOS := httpx.CrossDeviceLinkActionable, aboutGOOS
	t.Cleanup(func() { httpx.CrossDeviceLinkActionable, aboutGOOS = origLink, origOS })
	for _, tc := range []struct {
		goos string
		ch   buildinfo.InstallChannel
		row  bool
	}{
		{"ios", buildinfo.ChannelAppStore, true},
		{"android", buildinfo.ChannelPlay, true},
		{"android", buildinfo.ChannelDirect, true},
		{"android", buildinfo.ChannelReader, false},
		{"darwin", buildinfo.ChannelDirect, false},
		{"linux", buildinfo.ChannelDirect, false},
	} {
		mux, _ := checkNowMux(t)
		httpx.CrossDeviceLinkActionable = func() bool { return true }
		aboutGOOS = tc.goos
		restore := buildinfo.OverrideChannelForTest(tc.ch)
		code, body := ppGet(mux, "/settings", mgrUser)
		restore()
		if code != http.StatusOK {
			t.Fatalf("%s/%v: GET /settings = %d", tc.goos, tc.ch, code)
		}
		row := regexp.MustCompile(`<a [^>]*data-testid="settings-delete-account-link"[^>]*>[^<]*</a>`).FindString(body)
		if (row != "") != tc.row {
			t.Errorf("%s/%v: Delete account row = %q, want shown=%v", tc.goos, tc.ch, row, tc.row)
		}
		if tc.row && (!strings.Contains(row, `href="`+aboutDeleteAccountURL+`"`) || !strings.Contains(row, ">Delete account<")) {
			t.Errorf("%s/%v: row = %q", tc.goos, tc.ch, row)
		}
	}
}
