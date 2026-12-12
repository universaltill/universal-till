package pages

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/langstats"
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

// Selectable: the checkbox is enabled for it.
func (r staffLangRow) Selectable() bool { return !r.Variant && (r.Installed || r.Offered) }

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
	type best struct {
		name    string
		percent float64
	}
	byBase := map[string]best{}
	var variants []langstats.Lang
	for _, s := range stats {
		code := strings.ReplaceAll(s.Code, "_", "-")
		if strings.Contains(code, "-") && hasBase(stats, baseLang(code)) {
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
			row.Checked = chosen[baseLang(inst)] || row.Default
		} else {
			row.Checked = chosen[b] && row.Offered
		}
		seen[baseLang(row.Locale)] = true
		rows = append(rows, row)
	}
	for _, v := range variants {
		code := strings.ReplaceAll(v.Code, "_", "-")
		b := baseLang(code)
		baseInstalled := httpx.MatchLocale(b, available) != ""
		rows = append(rows, staffLangRow{
			Locale: code, Name: v.Name, Percent: v.Percent, HasPercent: true, Variant: true,
			Low: v.Percent < publishBarPercent, Same: baseInstalled && v.Percent >= publishBarPercent,
			Checked: baseInstalled && chosen[b] && v.Percent >= publishBarPercent,
		})
	}
	for _, a := range available { // installed here but not in the project: no percentage
		if seen[baseLang(a)] {
			continue
		}
		rows = append(rows, staffLangRow{Locale: a, Name: httpx.NativeLanguageName(a), Installed: true, Checked: chosen[baseLang(a)] || a == def, Default: a == def})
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
