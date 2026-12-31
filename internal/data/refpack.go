package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"

	_ "modernc.org/sqlite" // driver, also registered by internal/db
)

// Reference data packs (countries, regions, cities, postcodes) are downloaded
// SQLite files, never part of the binary. They are opened read-only and kept
// separate from the till's database; this is the only place their SQL lives.

// RefPackSchemaVersion is the pack schema this till reads.
const RefPackSchemaVersion = 1

// RefPackMeta is what ref_meta says about a pack.
type RefPackMeta struct {
	SchemaVersion int
	Kind          string // "base" | "country"
	Country       string
	Version       string
	RegionLevel   int
	HasRegions    bool
	PostcodeScope string
	Attribution   string
	// LocalNames: the pack has ref_city_name and ref_admin_name (places in the
	// country's own languages, and every name that finds them).
	LocalNames bool
	// CLDRLicense is the Unicode licence text that came with the country names
	// (base pack only, "" when the pack has none of them).
	CLDRLicense string
}

// OpenRefPack opens a pack file read-only.
func OpenRefPack(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&immutable=1&_pragma=busy_timeout(2000)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	return db, nil
}

// ReadRefPackMeta reads ref_meta; an unknown schema_version is an error.
func ReadRefPackMeta(ctx context.Context, db *sql.DB) (RefPackMeta, error) {
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM ref_meta`)
	if err != nil {
		return RefPackMeta{}, fmt.Errorf("ref pack meta: %w", err)
	}
	defer rows.Close()
	kv := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return RefPackMeta{}, err
		}
		kv[k] = v
	}
	if err := rows.Err(); err != nil {
		return RefPackMeta{}, err
	}
	m := RefPackMeta{Kind: kv["kind"], Country: kv["country"], Version: kv["version"], PostcodeScope: kv["postcode_scope"], Attribution: kv["attribution"], CLDRLicense: kv["cldr_license"], HasRegions: kv["has_regions"] == "true", LocalNames: kv["local_names"] == "1"}
	m.SchemaVersion, _ = strconv.Atoi(kv["schema_version"])
	m.RegionLevel, _ = strconv.Atoi(kv["region_level"])
	if m.SchemaVersion != RefPackSchemaVersion {
		return m, fmt.Errorf("ref pack: unknown schema_version %d", m.SchemaVersion)
	}
	if m.Kind != "base" && m.Kind != "country" {
		return m, fmt.Errorf("ref pack: unknown kind %q", m.Kind)
	}
	return m, nil
}

// ValidateRefPack opens a downloaded file and checks that it is a pack this
// till can read (known schema, expected id). id is "base" or an ISO code.
func ValidateRefPack(path, id string) error {
	db, err := OpenRefPack(path)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	m, err := ReadRefPackMeta(ctx, db)
	if err != nil {
		return err
	}
	if id == "base" && m.Kind != "base" || id != "base" && (m.Kind != "country" || !equalFold(m.Country, id)) {
		return fmt.Errorf("ref pack: %q is not pack %q", m.Kind+" "+m.Country, id)
	}
	return nil
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'a' <= x && x <= 'z' {
			x -= 32
		}
		if 'a' <= y && y <= 'z' {
			y -= 32
		}
		if x != y {
			return false
		}
	}
	return true
}

// RefReader reads installed packs. It keeps one read-only handle per file and
// reopens it when the file is replaced (a newer pack is renamed in atomically).
type RefReader struct {
	mu  sync.Mutex
	dbs map[string]*refHandle
}

type refHandle struct {
	db  *sql.DB
	mod time.Time
	sz  int64
}

// NewRefReader returns an empty reader.
func NewRefReader() *RefReader { return &RefReader{dbs: map[string]*refHandle{}} }

func (r *RefReader) open(path string) (*sql.DB, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.dbs[path]; h != nil {
		if h.mod.Equal(st.ModTime()) && h.sz == st.Size() {
			return h.db, nil
		}
		_ = h.db.Close()
		delete(r.dbs, path)
	}
	db, err := OpenRefPack(path)
	if err != nil {
		return nil, err
	}
	r.dbs[path] = &refHandle{db: db, mod: st.ModTime(), sz: st.Size()}
	return db, nil
}

// Release closes the handle held for path, if any. The store calls it before a
// pack file is replaced or removed: on Windows an open file cannot be renamed
// over or deleted.
func (r *RefReader) Release(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.dbs[path]; h != nil {
		_ = h.db.Close()
		delete(r.dbs, path)
	}
}

// Meta reads what an installed pack says about itself.
func (r *RefReader) Meta(ctx context.Context, path string) (RefPackMeta, error) {
	db, err := r.open(path)
	if err != nil {
		return RefPackMeta{}, err
	}
	return ReadRefPackMeta(ctx, db)
}

// RefName is a country (ISO alpha-2) with its name in the viewer's language.
type RefName struct{ Code, Name string }

// CountryNames lists every country of the base pack, named in locale (falling
// back to its language, then English, then the pack's English name). The order
// is the pack's; the caller sorts by the viewer's collation.
func (r *RefReader) CountryNames(ctx context.Context, basePath, locale string) ([]RefName, error) {
	db, err := r.open(basePath)
	if err != nil {
		return nil, err
	}
	lang := strings.ToLower(locale)
	if i := strings.IndexAny(lang, "-_"); i > 0 {
		lang = lang[:i]
	}
	rows, err := db.QueryContext(ctx, `
SELECT c.iso2, COALESCE(
  (SELECT name FROM ref_country_name n WHERE n.iso2 = c.iso2 AND n.locale = ?),
  (SELECT name FROM ref_country_name n WHERE n.iso2 = c.iso2 AND n.locale = ?),
  (SELECT name FROM ref_country_name n WHERE n.iso2 = c.iso2 AND n.locale = 'en'),
  c.name_en, c.iso2)
FROM ref_country c ORDER BY c.iso2`, strings.ToLower(strings.ReplaceAll(locale, "_", "-")), lang)
	if err != nil {
		return nil, fmt.Errorf("ref country names: %w", err)
	}
	defer rows.Close()
	var out []RefName
	for rows.Next() {
		var n RefName
		if err := rows.Scan(&n.Code, &n.Name); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// RefRegion is one choice of the region list: Code is the code_path (narrows
// the city suggestions), Name is what is stored on the address, Also are its
// other names (another language of the country, English).
type RefRegion struct {
	Code, Name string
	Also       []string
}

// RefRegions is the region list of a country: Level is the admin level that
// maps to the address region (1 to 3).
type RefRegions struct {
	Level      int
	HasRegions bool
	Regions    []RefRegion
}

// Regions lists the regions of a country from its pack (or the base pack): the
// ref_admin rows at the pack's region_level. HasRegions false = free text. lang
// is the shop's language (any locale tag), here and below: a country with several
// languages of its own answers in it when it is one of them, else with the main
// local name. ut-cloud internal/data/refpack answers my. the same way.
func (r *RefReader) Regions(ctx context.Context, path, country, lang string) (RefRegions, error) {
	db, err := r.open(path)
	if err != nil {
		return RefRegions{}, err
	}
	m, err := ReadRefPackMeta(ctx, db)
	if err != nil {
		return RefRegions{}, err
	}
	level, has := m.RegionLevel, m.HasRegions
	if m.Kind == "base" {
		has, level = false, 0
		var h, l sql.NullInt64
		if err := db.QueryRowContext(ctx, `SELECT has_regions, region_level FROM ref_country WHERE iso2 = ?`, strings.ToUpper(country)).Scan(&h, &l); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return RefRegions{}, err
		}
		has, level = h.Int64 == 1, int(l.Int64)
	}
	out := RefRegions{Level: level, HasRegions: has && level >= 1 && level <= 3}
	if !out.HasRegions {
		return out, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT code_path, name FROM ref_admin WHERE country = ? AND level = ? ORDER BY ascii_name, name`, strings.ToUpper(country), level)
	if err != nil {
		return RefRegions{}, fmt.Errorf("ref regions: %w", err)
	}
	at := map[string]int{}
	for rows.Next() {
		var x RefRegion
		if err := rows.Scan(&x.Code, &x.Name); err != nil {
			rows.Close()
			return RefRegions{}, err
		}
		at[x.Code] = len(out.Regions)
		out.Regions = append(out.Regions, x)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return RefRegions{}, err
	}
	if m.LocalNames {
		if err := localRegionNames(ctx, db, level, lang, out.Regions, at); err != nil {
			return RefRegions{}, err
		}
	}
	c := collate.New(language.Make(lang))
	sort.SliceStable(out.Regions, func(i, j int) bool { return c.CompareString(out.Regions[i].Name, out.Regions[j].Name) < 0 })
	return out, nil
}

// localRegionNames puts the name in lang on the regions that have one and
// collects the others.
func localRegionNames(ctx context.Context, db *sql.DB, level int, lang string, list []RefRegion, at map[string]int) error {
	rows, err := db.QueryContext(ctx, `SELECT code_path, lang, name FROM ref_admin_name WHERE level = ? AND name <> '' ORDER BY rowid`, level)
	if err != nil {
		return fmt.Errorf("ref region names: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var code, l, name string
		if err := rows.Scan(&code, &l, &name); err != nil {
			return err
		}
		i, ok := at[code]
		if !ok {
			continue
		}
		if l != "" && l == plainLang(lang) {
			name, list[i].Name = list[i].Name, name
		}
		if name != list[i].Name && !slices.Contains(list[i].Also, name) {
			list[i].Also = append(list[i].Also, name)
		}
	}
	return rows.Err()
}

// plainLang is the language of a locale tag ("nl-BE" = "nl").
func plainLang(locale string) string {
	l, _, _ := strings.Cut(strings.ToLower(strings.ReplaceAll(strings.TrimSpace(locale), "_", "-")), "-")
	return l
}

// regionName is the shown name of a region code, "" when the pack has none.
func regionName(ctx context.Context, db *sql.DB, m RefPackMeta, country string, level int, code, lang string) (name string) {
	if m.LocalNames {
		_ = db.QueryRowContext(ctx, `SELECT name FROM ref_admin_name WHERE level = ? AND code_path = ? AND lang <> '' AND lang = ?`, level, code, plainLang(lang)).Scan(&name)
	}
	if name == "" {
		_ = db.QueryRowContext(ctx, `SELECT name FROM ref_admin WHERE country = ? AND level = ? AND code_path = ?`, country, level, code).Scan(&name)
	}
	return name
}

// shownCity is the SQL of a city's name in a language (its one argument).
func shownCity(m RefPackMeta) string {
	if !m.LocalNames {
		return `COALESCE(NULLIF(?, ''), name)` // called with "": the one name
	}
	return `COALESCE((SELECT n.name FROM ref_city_name n WHERE n.geonameid = ref_city.geonameid AND n.lang <> '' AND n.lang = ?), name)`
}

func shownCityArg(m RefPackMeta, lang string) string {
	if !m.LocalNames {
		return ""
	}
	return plainLang(lang)
}

// cityNamed matches the cities one of whose names is like the text; tail is "%"
// for "begins with", "" for the whole name.
func cityNamed(m RefPackMeta, text, tail string) (q string, args []any) {
	fold, typed := likeEscape(foldName(text))+tail, likeEscape(strings.TrimSpace(norm.NFC.String(text)))+tail
	q, args = `(ascii_name LIKE ? ESCAPE '\' OR name LIKE ? ESCAPE '\'`, []any{fold, typed}
	if m.LocalNames {
		q, args = q+` OR geonameid IN (SELECT geonameid FROM ref_city_name WHERE fold LIKE ? ESCAPE '\')`, append(args, fold)
	}
	return q + `)`, args
}

// RefCity is one city suggestion with the name and code of its region (at the
// pack's region level; empty when the pack does not know it).
type RefCity struct{ Name, Region, RegionCode string }

// foldLetters are the letters Unicode does not take apart, and the letters of
// Arabic keyboards that Persian writes with another code point.
var foldLetters = strings.NewReplacer("ı", "i", "ł", "l", "ø", "o", "đ", "d", "ð", "d", "ß", "ss", "æ", "ae", "œ", "oe", "þ", "th", "ə", "e",
	"ي", "ی", "ى", "ی", "ك", "ک", "\u0640", "", "\u200c", "", "\u200d", "")

// foldName is how names are compared: lower case, no accents or vowel marks, so
// "zur" finds Zürich and "istanbul" İstanbul. The packs carry names folded in
// exactly this way (ut-cloud internal/data/refpack Fold): change both or none.
func foldName(s string) string {
	t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	out, _, err := transform.String(t, s)
	if err != nil {
		out = s
	}
	return strings.TrimSpace(foldLetters.Replace(strings.ToLower(out)))
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// codeFilter splits a region code_path ("CA", "CA.001") into admin1..admin3 filters.
func codeFilter(code string) (q string, args []any) {
	for i, part := range strings.Split(code, ".") {
		if i > 2 || part == "" {
			break
		}
		q += fmt.Sprintf(" AND admin%d = ?", i+1)
		args = append(args, part)
	}
	return
}

// Cities suggests cities one of whose names starts with prefix (the local one,
// the English one, GeoNames' ASCII one: Köln, Cologne, Koeln), narrowed by the chosen region
// (regionCode "" = none), most populous first. Nothing typed is every city.
func (r *RefReader) Cities(ctx context.Context, path, country, lang, regionCode, prefix string, limit int) ([]RefCity, error) {
	if foldName(prefix) == "" && strings.TrimSpace(prefix) != "" || limit <= 0 {
		return nil, nil
	}
	db, err := r.open(path)
	if err != nil {
		return nil, err
	}
	m, err := ReadRefPackMeta(ctx, db)
	if err != nil {
		return nil, err
	}
	filter, fargs := codeFilter(regionCode)
	match, margs := cityNamed(m, prefix, "%")
	args := append(append([]any{shownCityArg(m, lang), strings.ToUpper(country)}, margs...), fargs...)
	rows, err := db.QueryContext(ctx, `SELECT `+shownCity(m)+`, COALESCE(admin1,''), COALESCE(admin2,''), COALESCE(admin3,'') FROM ref_city
WHERE country = ? AND `+match+filter+` ORDER BY pop DESC, name LIMIT ?`, append(args, limit*3)...)
	if err != nil {
		return nil, fmt.Errorf("ref cities: %w", err)
	}
	type raw struct{ name, a1, a2, a3 string }
	var found []raw
	for rows.Next() {
		var x raw
		if err := rows.Scan(&x.name, &x.a1, &x.a2, &x.a3); err != nil {
			rows.Close()
			return nil, err
		}
		found = append(found, x)
	}
	rows.Close()
	level := m.RegionLevel
	if m.Kind == "base" {
		_ = db.QueryRowContext(ctx, `SELECT COALESCE(region_level,0) FROM ref_country WHERE iso2 = ?`, strings.ToUpper(country)).Scan(&level)
	}
	var out []RefCity
	seen := map[string]bool{}
	for _, x := range found {
		c := RefCity{Name: x.name}
		if level >= 1 && level <= 3 {
			parts := []string{x.a1, x.a2, x.a3}[:level]
			if !slicesContainsEmpty(parts) {
				c.RegionCode = strings.Join(parts, ".")
				c.Region = regionName(ctx, db, m, strings.ToUpper(country), level, c.RegionCode, lang)
			}
		}
		k := c.Name + "|" + c.RegionCode
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// RefKnown says what a pack knows of a typed town and postcode.
type RefKnown struct {
	City, Postcode bool
	HasPostcodes   bool // the pack has postcodes of the country at all
}

// Known reports whether city and postcode are places of the country, or of its
// region regionCode when that is given. A town counts by any of its
// names, or as the place of a postcode.
func (r *RefReader) Known(ctx context.Context, path, country, regionCode, city, postcode string) (RefKnown, error) {
	var k RefKnown
	db, err := r.open(path)
	if err != nil {
		return k, err
	}
	m, err := ReadRefPackMeta(ctx, db)
	if err != nil {
		return k, err
	}
	country = strings.ToUpper(country)
	// A place the pack gives no region for is not taken for one of another region.
	filter, fargs := codeFilter(regionCode)
	filter = strings.ReplaceAll(filter, "= ?", "IN (?, '')")
	for _, a := range []string{"admin1", "admin2", "admin3"} {
		filter = strings.ReplaceAll(filter, a, "COALESCE("+a+", '')")
	}
	if typed := strings.TrimSpace(norm.NFC.String(city)); typed != "" {
		match, margs := cityNamed(m, city, "")
		args := append(append([]any{country}, margs...), fargs...)
		args = append(append(args, country, likeEscape(typed)), fargs...)
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ref_city WHERE country = ? AND `+match+filter+`)
OR EXISTS (SELECT 1 FROM ref_postcode WHERE country = ? AND place LIKE ? ESCAPE '\'`+filter+`)`, args...).Scan(&k.City); err != nil {
			return k, fmt.Errorf("ref known city: %w", err)
		}
	}
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ref_postcode WHERE country = ?)`, country).Scan(&k.HasPostcodes); err != nil {
		return k, fmt.Errorf("ref known postcodes: %w", err)
	}
	for _, cand := range postcodeCandidates(postcode) {
		var here bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ref_postcode WHERE country = ? AND postcode_norm = ?),
EXISTS (SELECT 1 FROM ref_postcode WHERE country = ? AND postcode_norm = ?`+filter+`)`, append([]any{country, cand, country, cand}, fargs...)...).Scan(&here, &k.Postcode); err != nil {
			return k, fmt.Errorf("ref known postcode: %w", err)
		}
		if here {
			break
		}
	}
	return k, nil
}

func slicesContainsEmpty(p []string) bool {
	for _, s := range p {
		if s == "" {
			return true
		}
	}
	return false
}

// RefPlace is what a postcode tells: a place and its region (a suggestion,
// never validation).
type RefPlace struct{ Place, Region, RegionCode string }

// postcodeCandidates are the codes a typed postcode is looked up as: the whole
// one, then shorter first parts. None for text that is too short or too long.
func postcodeCandidates(postcode string) []string {
	var b strings.Builder
	for _, c := range strings.ToUpper(postcode) {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			b.WriteRune(c)
		}
	}
	norm := b.String()
	if len(norm) < 2 || len(norm) > 12 {
		return nil
	}
	cands := []string{norm}
	if len(norm) >= 5 {
		cands = append(cands, norm[:len(norm)-3])
	}
	for _, n := range []int{4, 3, 2} {
		if len(norm) > n {
			cands = append(cands, norm[:n])
		}
	}
	return cands
}

// Postcode looks a postcode up in a country pack. A pack with outward-only
// codes (GB, IE, CA, NL, MT) answers for the first part, so shorter prefixes
// are tried after the full code. scope is the pack's postcode_scope. Region and
// place carry the names the lists show, where the pack knows them.
func (r *RefReader) Postcode(ctx context.Context, path, country, lang, postcode string) (places []RefPlace, scope string, err error) {
	db, err := r.open(path)
	if err != nil {
		return nil, "", err
	}
	m, err := ReadRefPackMeta(ctx, db)
	if err != nil {
		return nil, "", err
	}
	level := m.RegionLevel
	for _, cand := range postcodeCandidates(postcode) {
		rows, qerr := db.QueryContext(ctx, `SELECT COALESCE(place,''), COALESCE(region_name,''), COALESCE(admin1,''), COALESCE(admin2,''), COALESCE(admin3,'') FROM ref_postcode WHERE country = ? AND postcode_norm = ? LIMIT 5`, strings.ToUpper(country), cand)
		if qerr != nil {
			return nil, m.PostcodeScope, fmt.Errorf("ref postcode: %w", qerr)
		}
		for rows.Next() {
			var p RefPlace
			var a1, a2, a3 string
			if err := rows.Scan(&p.Place, &p.Region, &a1, &a2, &a3); err != nil {
				rows.Close()
				return nil, m.PostcodeScope, err
			}
			if level >= 1 && level <= 3 {
				parts := []string{a1, a2, a3}[:level]
				if !slicesContainsEmpty(parts) {
					p.RegionCode = strings.Join(parts, ".")
				}
			}
			places = append(places, p)
		}
		rows.Close()
		if len(places) > 0 {
			break
		}
	}
	if m.LocalNames {
		for i, p := range places {
			if p.RegionCode == "" {
				continue
			}
			if n := regionName(ctx, db, m, strings.ToUpper(country), level, p.RegionCode, lang); n != "" {
				places[i].Region = n
			}
			if foldName(p.Place) == "" {
				continue
			}
			match, margs := cityNamed(m, p.Place, "")
			filter, fargs := codeFilter(p.RegionCode)
			args := append(append([]any{shownCityArg(m, lang), strings.ToUpper(country)}, margs...), fargs...)
			var n string
			if err := db.QueryRowContext(ctx, `SELECT `+shownCity(m)+` FROM ref_city WHERE country = ? AND `+match+filter+` ORDER BY pop DESC LIMIT 1`, args...).Scan(&n); err == nil && n != "" {
				places[i].Place = n
			}
		}
	}
	return places, m.PostcodeScope, nil
}

// AddressCountries lists the distinct countries saved on current customer
// addresses (ISO alpha-2), most used first.
func AddressCountries(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT UPPER(country) FROM customer_address WHERE valid_to IS NULL AND country IS NOT NULL AND LENGTH(country) = 2 GROUP BY UPPER(country) ORDER BY COUNT(*) DESC, 1`)
	if err != nil {
		return nil, fmt.Errorf("address countries: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
