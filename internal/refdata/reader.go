package refdata

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/countries"
	"github.com/universaltill/universal-till/internal/data"
)

var reader = data.NewRefReader()

// Reader is the till's one reader of the installed packs.
func Reader() *data.RefReader { return reader }

// BasePath is the base pack's file when it is installed, "" when not yet.
func BasePath() string {
	s := SharedStore()
	if s.Available("base") {
		return s.PackPath("base")
	}
	return ""
}

// CountryPath is a country pack's file when it is installed, "" when not.
func CountryPath(cc string) string {
	cc = strings.ToUpper(strings.TrimSpace(cc))
	if len(cc) != 2 {
		return ""
	}
	s := SharedStore()
	if s.Available(cc) {
		s.Touch(cc, time.Now())
		return s.PackPath(cc)
	}
	return ""
}

// DataCredit is the credit line of the legal record 2026-12-12 and ADR-0256
// decision 12, in the wording of its second read (2026-12-31), word for word. It is never translated, so it is not a locale key.
// UK and Singapore postcodes are not part of the data, so they have no line of their own.
const DataCredit = "Place and postcode data: GeoNames (geonames.org), CC BY 4.0 (creativecommons.org/licenses/by/4.0/), filtered and reformatted by Universal Till, provided as is without warranty. Country names: Unicode CLDR."

// Attribution is the credit line of the lists of one country, unaltered: the one
// its pack (path, "" = none) carries, else the manifest's ("" when unknown).
func Attribution(ctx context.Context, path string) string {
	if path != "" {
		if m, err := reader.Meta(ctx, path); err == nil && m.Attribution != "" {
			return m.Attribution
		}
	}
	if m := SharedStore().Load().Manifest; m != nil {
		return m.Attribution
	}
	return ""
}

// CLDRCopyright is the copyright line of that licence, "" when there is none.
func CLDRCopyright(ctx context.Context) string {
	for _, l := range strings.Split(CLDRLicense(ctx), "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "Copyright ©") {
			return l
		}
	}
	return ""
}

// CLDRLicense is the licence text that came with the country names of the
// installed base pack, "" when there are none.
func CLDRLicense(ctx context.Context) string {
	p := BasePath()
	if p == "" {
		return ""
	}
	m, err := reader.Meta(ctx, p)
	if err != nil {
		return ""
	}
	return m.CLDRLicense
}

type namesKey struct {
	locale string
	mod    time.Time
	size   int64
}

var (
	namesMu    sync.Mutex
	namesCache = map[namesKey][]data.RefName{}
)

// CountryList is every country of the base pack named in locale and sorted by
// the viewer's collation; nil until the base pack has been downloaded (the
// address form then shows a plain country box).
func CountryList(locale string) []data.RefName {
	p := BasePath()
	if p == "" {
		return nil
	}
	st, err := os.Stat(p)
	if err != nil {
		return nil
	}
	k := namesKey{locale, st.ModTime(), st.Size()}
	namesMu.Lock()
	defer namesMu.Unlock()
	if v, ok := namesCache[k]; ok {
		return v
	}
	list, err := reader.CountryNames(context.Background(), p, locale)
	if err != nil || len(list) == 0 {
		return nil
	}
	byCode := make(map[string]string, len(list))
	codes := make([]string, 0, len(list))
	for _, n := range list {
		byCode[n.Code] = n.Name
		codes = append(codes, n.Code)
	}
	countries.SortByName(codes, locale, func(c string) string { return byCode[c] })
	out := make([]data.RefName, 0, len(codes))
	for _, c := range codes {
		out = append(out, data.RefName{Code: c, Name: byCode[c]})
	}
	for old := range namesCache { // one generation per locale is plenty
		if old.locale == locale {
			delete(namesCache, old)
		}
	}
	namesCache[k] = out
	return out
}

// CountryName is the pack's name for an ISO code in locale, "" when the pack
// is not installed or does not know it.
func CountryName(locale, code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	for _, n := range CountryList(locale) {
		if n.Code == code {
			return n.Name
		}
	}
	return ""
}
