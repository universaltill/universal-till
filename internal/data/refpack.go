package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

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
	m := RefPackMeta{Kind: kv["kind"], Country: kv["country"], Version: kv["version"], PostcodeScope: kv["postcode_scope"], Attribution: kv["attribution"], CLDRLicense: kv["cldr_license"], HasRegions: kv["has_regions"] == "true"}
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
// the city suggestions), Name is what is stored on the address.
type RefRegion struct{ Code, Name string }

// RefRegions is the region list of a country: Level is the admin level that
// maps to the address region (1 to 3).
type RefRegions struct {
	Level      int
	HasRegions bool
	Regions    []RefRegion
}

// Regions lists the regions of a country from its pack (or the base pack): the
// ref_admin rows at the pack's region_level. HasRegions false = free text.
func (r *RefReader) Regions(ctx context.Context, path, country string) (RefRegions, error) {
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
	defer rows.Close()
	for rows.Next() {
		var x RefRegion
		if err := rows.Scan(&x.Code, &x.Name); err != nil {
			return RefRegions{}, err
		}
		out.Regions = append(out.Regions, x)
	}
	return out, rows.Err()
}

// RefCity is one city suggestion with the name and code of its region (at the
// pack's region level; empty when the pack does not know it).
type RefCity struct{ Name, Region, RegionCode string }

// foldASCII lower-cases and strips accents so "zur" finds "Zürich" in ascii_name.
func foldASCII(s string) string {
	t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	out, _, err := transform.String(t, s)
	if err != nil {
		out = s
	}
	return strings.ToLower(strings.TrimSpace(out))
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

// Cities suggests cities whose name starts with prefix, as typed or in ASCII
// (GeoNames writes Köln as "Koeln" there), narrowed by the chosen region
// (regionCode "" = none), most populous first. Nothing typed is every city.
func (r *RefReader) Cities(ctx context.Context, path, country, regionCode, prefix string, limit int) ([]RefCity, error) {
	typed := strings.TrimSpace(norm.NFC.String(prefix))
	prefix = foldASCII(prefix)
	if prefix == "" && typed != "" || limit <= 0 {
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
	args := append([]any{strings.ToUpper(country), likeEscape(prefix) + "%", likeEscape(typed) + "%"}, fargs...)
	rows, err := db.QueryContext(ctx, `SELECT name, COALESCE(admin1,''), COALESCE(admin2,''), COALESCE(admin3,'') FROM ref_city
WHERE country = ? AND (ascii_name LIKE ? ESCAPE '\' OR name LIKE ? ESCAPE '\')`+filter+` ORDER BY pop DESC, name LIMIT ?`, append(args, limit*3)...)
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
				_ = db.QueryRowContext(ctx, `SELECT name FROM ref_admin WHERE country = ? AND level = ? AND code_path = ?`, strings.ToUpper(country), level, c.RegionCode).Scan(&c.Region)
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
// region regionCode when that is given. A town counts by its name, as typed or
// in ASCII, or as the place of a postcode.
func (r *RefReader) Known(ctx context.Context, path, country, regionCode, city, postcode string) (RefKnown, error) {
	var k RefKnown
	db, err := r.open(path)
	if err != nil {
		return k, err
	}
	country = strings.ToUpper(country)
	filter, fargs := codeFilter(regionCode)
	if typed := strings.TrimSpace(norm.NFC.String(city)); typed != "" {
		args := append([]any{country, likeEscape(foldASCII(city)), likeEscape(typed)}, fargs...)
		args = append(append(args, country, likeEscape(typed)), fargs...)
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ref_city WHERE country = ? AND (ascii_name LIKE ? ESCAPE '\' OR name LIKE ? ESCAPE '\')`+filter+`)
OR EXISTS (SELECT 1 FROM ref_postcode WHERE country = ? AND place LIKE ? ESCAPE '\'`+filter+`)`, args...).Scan(&k.City); err != nil {
			return k, fmt.Errorf("ref known city: %w", err)
		}
	}
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ref_postcode WHERE country = ?)`, country).Scan(&k.HasPostcodes); err != nil {
		return k, fmt.Errorf("ref known postcodes: %w", err)
	}
	places, _, err := r.Postcode(ctx, path, country, postcode)
	if err != nil {
		return k, err
	}
	for _, p := range places {
		if regionCode == "" || p.RegionCode == regionCode {
			k.Postcode = true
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

// Postcode looks a postcode up in a country pack. A pack with outward-only
// codes (GB, IE, CA, NL, MT) answers for the first part, so shorter prefixes
// are tried after the full code. scope is the pack's postcode_scope.
func (r *RefReader) Postcode(ctx context.Context, path, country, postcode string) (places []RefPlace, scope string, err error) {
	db, err := r.open(path)
	if err != nil {
		return nil, "", err
	}
	m, err := ReadRefPackMeta(ctx, db)
	if err != nil {
		return nil, "", err
	}
	var b strings.Builder
	for _, c := range strings.ToUpper(postcode) {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			b.WriteRune(c)
		}
	}
	norm := b.String()
	if len(norm) < 2 || len(norm) > 12 {
		return nil, m.PostcodeScope, nil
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
	level := m.RegionLevel
	for _, cand := range cands {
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
