package testsupport

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// RefPackSchema is the reference data pack schema (contract: reference data
// packs, schema_version 1). A country pack with ref_meta local_names = 1 fills
// ref_city_name and ref_admin_name too.
const RefPackSchema = `
CREATE TABLE ref_meta(key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE ref_country(iso2 TEXT PRIMARY KEY, iso3 TEXT, name_en TEXT, capital TEXT, currency TEXT, phone_prefix TEXT, postcode_regex TEXT, has_regions INTEGER, region_level INTEGER);
CREATE TABLE ref_country_name(locale TEXT, iso2 TEXT, name TEXT, PRIMARY KEY(locale, iso2));
CREATE TABLE ref_admin(country TEXT, level INTEGER, code_path TEXT, name TEXT, ascii_name TEXT, parent_path TEXT, PRIMARY KEY(country, level, code_path));
CREATE TABLE ref_city(geonameid INTEGER PRIMARY KEY, country TEXT, name TEXT, ascii_name TEXT, admin1 TEXT, admin2 TEXT, admin3 TEXT, lat REAL, lon REAL, pop INTEGER);
CREATE TABLE ref_postcode(country TEXT, postcode_norm TEXT, place TEXT, region_name TEXT, admin1 TEXT, admin2 TEXT, admin3 TEXT, lat REAL, lon REAL);
CREATE TABLE ref_city_name(geonameid INTEGER NOT NULL, lang TEXT NOT NULL, name TEXT NOT NULL, fold TEXT NOT NULL);
CREATE TABLE ref_admin_name(level INTEGER NOT NULL, code_path TEXT NOT NULL, lang TEXT NOT NULL, name TEXT NOT NULL, fold TEXT NOT NULL);
CREATE INDEX ref_city_ascii ON ref_city(country, admin1, ascii_name);
CREATE INDEX ref_admin_parent ON ref_admin(country, level, parent_path);
CREATE INDEX ref_postcode_norm ON ref_postcode(country, postcode_norm);
`

// BuildRefPack writes a SQLite pack file with the schema, then runs the extra
// statements (rows) and the ref_meta pairs. kind is "base" or "country".
func BuildRefPack(t testing.TB, path string, meta map[string]string, stmts ...string) {
	t.Helper()
	_ = os.Remove(path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(RefPackSchema); err != nil {
		t.Fatal(err)
	}
	for k, v := range meta {
		if _, err := db.Exec(`INSERT INTO ref_meta(key, value) VALUES (?, ?)`, k, v); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// GzipFile gzips a file and returns the gz bytes with their sha256 (hex).
func GzipFile(t testing.TB, path string) ([]byte, string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

// TempRefPack builds a pack in a temp dir and returns its gz bytes and sha256.
func TempRefPack(t testing.TB, meta map[string]string, stmts ...string) ([]byte, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pack.db")
	BuildRefPack(t, p, meta, stmts...)
	return GzipFile(t, p)
}
