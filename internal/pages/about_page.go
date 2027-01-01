package pages

import (
	"net/http"
	"runtime"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/refdata"
	"github.com/universaltill/universal-till/web"
)

// The About screen (ut-docs#6402, ADR-0194 §2.3, legal record 6380): the
// links a store review and a privacy regulator expect inside the app. They
// exist on EVERY channel and for every signed-in role, because they are
// links, not manager content. None of them leads to checkout or plans.
//
// The links open the website's chrome-less in-app legal view (/app/legal/, no
// Pricing or sign-up in the header; ut-website, review M1). The website legal pages carry the locale in the URL (en-gb: English is the
// operative text, same rule as enroll.TermsURL).
const (
	// The in-app privacy notice is the app notice (card #6398), not the
	// website/billing policy.
	aboutPrivacyURL = "https://universaltill.com/en-gb/app/legal/app-privacy/"
	aboutTermsURL   = "https://universaltill.com/en-gb/app/legal/terms/"
	// Universal Till ID deletion (ut-docs#6399; Apple 5.1.1(v)): the page on my.
	// where the person signs in and deletes the account. It is not behind
	// accountLinkOutAllowed: that rule is about links that lead to checkout, and
	// the stores want this one to be there.
	aboutDeleteAccountURL = "https://my.universaltill.com/en-gb/account/delete"
	// aboutLicencesPath is an in-app page (inside the till layout, with a back
	// link): a raw .txt in a new window would be a dead end on a kiosk or the
	// desktop webview. The text is generated at build time (tools/gen-licenses,
	// `make licenses`) and embedded with web/public.
	aboutLicencesPath = "/about/licences"
)

// aboutGOOS is the running system; a var for its test.
var aboutGOOS = runtime.GOOS

// aboutLinksOpen: whether a website link on About opens somewhere the person can
// come back from. The iPhone, iPad and Android apps hand it to the system
// browser (TillWebView.openExternally, MainActivity.openInSystemBrowser), so
// the stores' reviewers and users get a real link to the account-deletion
// page. The on-reader app has no browser.
func aboutLinksOpen() bool {
	if aboutGOOS == "ios" || aboutGOOS == "android" {
		return !buildinfo.OnReaderApp()
	}
	return httpx.CrossDeviceLinkActionable()
}

// settingsDeleteAccountURL is the address behind the "Delete account" row of
// Settings, or "" where there is none. The row is for the iPhone, iPad and
// Android apps, whose stores want deletion to be easy to find in the app.
func settingsDeleteAccountURL() string {
	if (aboutGOOS == "ios" || aboutGOOS == "android") && aboutLinksOpen() {
		return aboutDeleteAccountURL
	}
	return ""
}

func registerAbout(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /about/licences", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		text, err := web.FS.ReadFile("public/licenses.txt")
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "sync.error.server", err)
			return
		}
		data := map[string]any{
			"title":        httpx.T(locale, "about.licences_link"),
			"licencesText": string(text),
			// The country names are downloaded, so their licence comes with them.
			"dataLicence": refdata.CLDRLicense(r.Context()),
		}
		if d != nil {
			data["theme"] = d.ResolvedTheme(r)
			data["menuItems"] = d.MenuSnapshot()
		}
		httpx.Render("ui/pages/about_licences.html", data)(w, r)
	})
	mux.HandleFunc("GET /about", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		data := map[string]any{
			"title":        httpx.T(locale, "about.title"),
			"privacyURL":   aboutPrivacyURL,
			"termsURL":     aboutTermsURL,
			"deleteURL":    aboutDeleteAccountURL,
			"licencesPath": aboutLicencesPath,
			"linksOpen":    aboutLinksOpen(),
			// An Android till may have no browser, or be pinned to this app: a
			// tap then goes nowhere, so the address is readable as well.
			"showAddresses": !aboutLinksOpen() || aboutGOOS == "android",
			"dataCredit":    refdata.DataCredit,
			"namesCredit":   refdata.CLDRCopyright(r.Context()),
		}
		if d != nil {
			data["theme"] = d.ResolvedTheme(r)
			data["menuItems"] = d.MenuSnapshot()
		}
		httpx.Render("ui/pages/about.html", data)(w, r)
	})
}
