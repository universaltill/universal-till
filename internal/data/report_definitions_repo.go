package data

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// ReportDefinition is one stored report definition (ut-docs#7947, migration
// 171), keyed by (Source, ID). The till never trusts it as runnable:
// reportlib decodes and validates SpecJSON and checks shop type, plan and
// catalogue version on every list and run.
type ReportDefinition struct {
	Source           string // builtin | shop
	ID               string
	Version          int
	Title            string
	Description      string
	SpecJSON         string
	Plans            string
	ShopTypes        string // JSON list, e.g. ["all"] or ["barber","service"]
	CatalogueVersion int
	Print            string // JSON list of "receipt" and/or "a4"; "" or [] = not printable (migration 172)
	SHA256           string
	FetchedAt        string
}

// ReportDefinitionsRepo stores the till's report definitions.
type ReportDefinitionsRepo struct{ db *sql.DB }

// NewReportDefinitionsRepo returns the repo over db.
func NewReportDefinitionsRepo(db *sql.DB) *ReportDefinitionsRepo {
	return &ReportDefinitionsRepo{db: db}
}

const reportDefCols = `source, id, version, title, description, spec_json, plans, shop_types, catalogue_version, print, sha256, fetched_at`

func scanReportDef(sc interface{ Scan(...any) error }) (ReportDefinition, error) {
	var d ReportDefinition
	err := sc.Scan(&d.Source, &d.ID, &d.Version, &d.Title, &d.Description, &d.SpecJSON, &d.Plans, &d.ShopTypes, &d.CatalogueVersion, &d.Print, &d.SHA256, &d.FetchedAt)
	return d, err
}

// List returns every definition: built-ins first, then by title.
func (r *ReportDefinitionsRepo) List(ctx context.Context) ([]ReportDefinition, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+reportDefCols+` FROM report_definitions
ORDER BY CASE source WHEN 'builtin' THEN 0 ELSE 1 END, title, id`)
	if err != nil {
		return nil, fmt.Errorf("list report definitions: %w", err)
	}
	defer rows.Close()
	var out []ReportDefinition
	for rows.Next() {
		d, err := scanReportDef(rows)
		if err != nil {
			return nil, fmt.Errorf("scan report definition: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Get returns one definition.
func (r *ReportDefinitionsRepo) Get(ctx context.Context, source, id string) (ReportDefinition, bool, error) {
	d, err := scanReportDef(r.db.QueryRowContext(ctx, `SELECT `+reportDefCols+` FROM report_definitions WHERE source = ? AND id = ?`, source, id))
	if err == sql.ErrNoRows {
		return ReportDefinition{}, false, nil
	}
	if err != nil {
		return ReportDefinition{}, false, fmt.Errorf("get report definition: %w", err)
	}
	return d, true, nil
}

// HasBuiltin reports whether any built-in is stored (the seed has run).
func (r *ReportDefinitionsRepo) HasBuiltin(ctx context.Context) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_definitions WHERE source = 'builtin')`).Scan(&n); err != nil {
		return false, fmt.Errorf("report definitions has builtin: %w", err)
	}
	return n == 1, nil
}

// Seed stores a built-in from the till's packed templates: inserted when new,
// replaced only by a higher version. Only Seed writes built-ins.
func (r *ReportDefinitionsRepo) Seed(ctx context.Context, d ReportDefinition) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO report_definitions (`+reportDefCols+`)
VALUES ('builtin', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(source, id) DO UPDATE SET version = excluded.version, title = excluded.title,
  description = excluded.description, spec_json = excluded.spec_json, plans = excluded.plans,
  shop_types = excluded.shop_types, catalogue_version = excluded.catalogue_version, print = excluded.print,
  sha256 = excluded.sha256, fetched_at = excluded.fetched_at
WHERE report_definitions.version < excluded.version`,
		d.ID, d.Version, d.Title, d.Description, d.SpecJSON, d.Plans, shopTypesOrAll(d.ShopTypes), d.CatalogueVersion, printOrNone(d.Print), d.SHA256, nowText())
	if err != nil {
		return fmt.Errorf("seed report definition: %w", err)
	}
	return nil
}

// ReplaceShop makes defs the shop's own reports (source "shop"), in one
// transaction: the feed's answer is the full set. Built-ins are untouched.
func (r *ReportDefinitionsRepo) ReplaceShop(ctx context.Context, defs []ReportDefinition) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("replace shop reports: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM report_definitions WHERE source = 'shop'`); err != nil {
		return fmt.Errorf("replace shop reports: %w", err)
	}
	now := nowText()
	for _, d := range defs {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO report_definitions (`+reportDefCols+`)
VALUES ('shop', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			d.ID, d.Version, d.Title, d.Description, d.SpecJSON, d.Plans, shopTypesOrAll(d.ShopTypes), d.CatalogueVersion, printOrNone(d.Print), d.SHA256, now); err != nil {
			return fmt.Errorf("replace shop report: %w", err)
		}
	}
	return tx.Commit()
}

func nowText() string { return time.Now().UTC().Format("2006-01-02T15:04:05Z") }

func shopTypesOrAll(s string) string {
	if s == "" {
		return `["all"]`
	}
	return s
}

func printOrNone(s string) string {
	if s == "" {
		return `[]`
	}
	return s
}
