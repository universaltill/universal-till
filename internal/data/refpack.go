package data

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"time"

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
	m := RefPackMeta{Kind: kv["kind"], Country: kv["country"], Version: kv["version"], PostcodeScope: kv["postcode_scope"], Attribution: kv["attribution"], HasRegions: kv["has_regions"] == "true"}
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
