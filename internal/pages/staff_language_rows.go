package pages

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/langstats"
	"github.com/universaltill/universal-till/internal/localetag"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Languages shown to staff (ut-docs#3086) lists every language of the
// translation project with how much of the till is translated, not only the
// installed ones. A language that is installed can be ticked at once; one the
// marketplace catalog offers is downloaded when saved (the staff list keeps
// the choice and shows it once the pack has arrived); one that is not
// published yet (below the publish bar, ADR-0160) is shown with its
// percentage and cannot be chosen. The manager decides for a low percentage:
// the rest of the text stays English.

// publishBarPercent is the bar a language must reach to be published as a
// pack (ADR-0160 §5); used only to word the hint, never to block a choice.
const publishBarPercent = 95

type staffLangRow struct {
	Locale     string // base code submitted with the form: "de", "zh"
	Name       string // the language's own name
	Percent    float64
	HasPercent bool
	Installed  bool
	Offered    bool // not installed, but the catalog has a pack to download
	Checked    bool
	Default    bool // the shop's default language, always on
	Low        bool // translated below the publish bar
	// Variant is a regional spelling of a language ("en-GB"): shown with its
	// own percentage, never submitted (it has no pack of its own yet). Same
	// is true when the base language is installed and the variant is complete:
	// staff already get it through the base language ("uses English").
	Variant bool
	Same    bool
}

// Selectable: every row can be ticked (nothing is greyed out). What ticking
// does depends on State.
func (r staffLangRow) Selectable() bool { return true }

// State is what ticking the row means: "installed" (just ticks), "offered"
// (the pack is downloaded after a confirm) or "unpublished" (no pack exists
// yet: the page says so and unticks).
func (r staffLangRow) State() string {
	switch {
	case r.Installed || r.Same:
		return "installed"
	case r.Offered:
		return "offered"
	}
	return "unpublished"
}

var weblateStats = &langstats.Cache{Fetch: func(ctx context.Context) ([]langstats.Lang, error) {
	return langstats.Fetch(ctx, netaccess.NewClient(4*time.Second), langstats.URL)
}}

// staffLanguageRows builds the card's rows from the project statistics, or nil
// when there are none yet (offline, first render): the template then shows the
// installed languages as before.
func staffLanguageRows(ctx context.Context, d *common.Deps, stored string) []staffLangRow {
	stats := weblateStats.Get(time.Now(), func() func() { d.AsyncWork.Add(1); return d.AsyncWork.Done })
	return buildStaffLanguageRows(stats, httpx.AvailableLocales(), offeredLocaleSet(ctx, d), stored, httpx.DefaultStaffLocale())
}

func offeredLocaleSet(ctx context.Context, d *common.Deps) map[string]bool {
	out := map[string]bool{}
	for _, l := range settingsInstallableLanguagesCached(ctx, d) {
		out[l.Locale] = true
	}
	return out
}

// buildStaffLanguageRows is staffLanguageRows without I/O (tests).
func buildStaffLanguageRows(stats []langstats.Lang, available []string, offered map[string]bool, stored, def string) []staffLangRow {
	if len(stats) == 0 {
		return nil
	}
	chosen := map[string]bool{}
	for _, c := range httpx.ParseStaffLocales(stored) {
		chosen[baseLang(strings.ReplaceAll(c, "_", "-"))] = true
	}
	if len(chosen) == 0 {
		chosen["en"] = true // the unset default (StaffLocalesFor)
	}
	// Installed rows are ticked by the exact language the stored list means:
	// "ar-qa" does not tick "ar" (ut-docs#8880).
	picked := httpx.ParseStaffLocales(stored)
	if len(picked) == 0 {
		picked = []string{"en"}
	}
	ticked := map[string]bool{}
	for _, c := range picked {
		if !offered[localetag.Normalize(c)] { // still downloading: not its base language
			ticked[httpx.MatchLocale(c, available)] = true
		}
	}
	type best struct {
		name    string
		percent float64
	}
	byBase := map[string]best{}
	var variants []langstats.Lang
	for _, s := range stats {
		code := strings.ReplaceAll(s.Code, "_", "-")
		own := localetag.Normalize(code)
		if strings.Contains(code, "-") && (hasBase(stats, baseLang(code)) || offered[own] || slices.Contains(available, own)) {
			variants = append(variants, s) // en_GB next to en: its own visible row
			continue
		}
		b := baseLang(code)
		if _, ok := byBase[b]; !ok {
			byBase[b] = best{name: s.Name, percent: s.Percent}
		}
	}
	var rows []staffLangRow
	seen := map[string]bool{}
	for b, v := range byBase {
		inst := httpx.MatchLocale(b, available)
		row := staffLangRow{Locale: b, Percent: v.percent, HasPercent: true, Installed: inst != "", Offered: inst == "" && offered[b], Low: v.percent < publishBarPercent}
		row.Name = httpx.NativeLanguageName(b)
		if row.Name == b && v.name != "" {
			row.Name = v.name
		}
		if inst != "" {
			row.Locale = inst
			row.Default = inst == def
			row.Checked = ticked[inst] || row.Default
		} else {
			row.Checked = chosen[b] && row.Offered
		}
		seen[row.Locale] = true
		rows = append(rows, row)
	}
	for _, v := range variants {
		code := strings.ReplaceAll(v.Code, "_", "-")
		b := baseLang(code)
		// a variant with its own installed pack is a language like any other
		if own := localetag.Normalize(code); slices.Contains(available, own) {
			seen[own] = true
			rows = append(rows, staffLangRow{
				Locale: own, Name: httpx.NativeLanguageName(own), Percent: v.Percent, HasPercent: true, Installed: true,
				Low: v.Percent < publishBarPercent, Checked: ticked[own] || own == def, Default: own == def,
			})
			continue
		}
		if own := localetag.Normalize(code); offered[own] {
			seen[own] = true
			rows = append(rows, staffLangRow{
				Locale: own, Name: httpx.NativeLanguageName(own), Percent: v.Percent, HasPercent: true, Offered: true,
				Low: v.Percent < publishBarPercent, Checked: slices.ContainsFunc(picked, func(c string) bool { return localetag.Normalize(c) == own }),
			})
			continue
		}
		baseInstalled := httpx.MatchLocale(b, available) != ""
		rows = append(rows, staffLangRow{
			Locale: code, Name: v.Name, Percent: v.Percent, HasPercent: true, Variant: true,
			Low: v.Percent < publishBarPercent, Same: baseInstalled && v.Percent >= publishBarPercent,
			Checked: baseInstalled && chosen[b] && v.Percent >= publishBarPercent,
		})
	}
	for _, a := range available { // installed here but not in the project: no percentage
		if seen[a] {
			continue
		}
		rows = append(rows, staffLangRow{Locale: a, Name: httpx.NativeLanguageName(a), Installed: true, Checked: ticked[a] || a == def, Default: a == def})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Locale < rows[j].Locale })
	return rows
}

// hasBase reports whether the project lists the plain base language itself.
func hasBase(stats []langstats.Lang, base string) bool {
	for _, s := range stats {
		if strings.EqualFold(s.Code, base) {
			return true
		}
	}
	return false
}

// staffLanguageDownloadView is the status chip next to a language row.
type staffLanguageDownloadView struct {
	State      string // installing | ready | unavailable
	NativeName string
}

// staffLanguageDownloadState: ready when installed, installing while the pack
// is queued, else unavailable (the pack left the queue without arriving: no
// listing for it right now).
func staffLanguageDownloadState(ctx context.Context, d *common.Deps, locale string) staffLanguageDownloadView {
	locale = localetag.Normalize(strings.TrimSpace(locale))
	v := staffLanguageDownloadView{NativeName: httpx.NativeLanguageName(locale)}
	if httpx.InstalledLocale(locale) {
		v.State = "ready"
		return v
	}
	if queued, err := languagePackQueued(ctx, d, locale); err != nil || queued {
		v.State = "installing" // unknown: keep waiting rather than give up
		return v
	}
	if installedLocaleFor(locale) != "" {
		v.State = "ready"
		return v
	}
	v.State = "unavailable"
	return v
}

func registerStaffLanguageDownload(mux *http.ServeMux, d *common.Deps) {
	serve := func(w http.ResponseWriter, r *http.Request, v staffLanguageDownloadView) {
		w.Header().Set("Cache-Control", "no-store")
		httpx.RenderPartial("ui/partials/staff_language_download.html", v)(w, r)
	}
	// POST: queue the pack (only a locale the catalog offers); answers the chip.
	mux.HandleFunc("POST /ui/settings/staff-language-download", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) || !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		locale := localetag.Normalize(strings.TrimSpace(r.PostFormValue("locale")))
		v := staffLanguageDownloadView{NativeName: httpx.NativeLanguageName(locale)}
		switch {
		case locale == "" || len(locale) > 12:
			w.WriteHeader(http.StatusBadRequest)
			return
		case httpx.InstalledLocale(locale):
			v.State = "ready"
		case queueLanguageDownload(r.Context(), d, locale):
			v.State = "installing"
		case installedLocaleFor(locale) != "":
			v.State = "ready"
		default:
			v.State = "unavailable"
		}
		serve(w, r, v)
	})
	mux.HandleFunc("GET /ui/settings/staff-language-download", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusOK)
			return
		}
		locale := localetag.Normalize(strings.TrimSpace(r.URL.Query().Get("locale")))
		if locale == "" || len(locale) > 12 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		serve(w, r, staffLanguageDownloadState(r.Context(), d, locale))
	})
}
