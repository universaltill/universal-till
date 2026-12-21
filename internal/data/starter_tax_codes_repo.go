package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/data/seeddata"
)

// Starter tax codes (ADR-0275, ut-docs: 2026-12-20 plugin test). Migration
// 001 seeds every till with three tax codes whose rates are the UK's:
// tax_std "Standard VAT" 20 %, tax_red "Reduced VAT" 5 %, tax_zero
// "Zero-rated" 0 %; the opt-in sample catalogue adds tax_demo_cafe
// (20 % eat-in / 5 % takeaway). Nothing re-rated them for the shop's
// country, so a German shop's items were charged 20 %. ADR-0035 keeps a
// tax code's base rate core data; this file is where core makes the
// STARTER codes follow the shop's country.
//
// Only a starter code still exactly as seeded (same name, rate and takeaway
// rate) and not owned by the cloud catalogue (no cloud_links row) is ever
// changed: a shop's own edit, or a cloud-master row, is never overwritten.
// Names are kept (ADR-0162 §4 adopts the seed codes by name) except the
// sample café code, whose seeded name states the UK rates.

// StarterDemoCafeTaxCodeName is the sample café code's name once its rates
// follow the shop's country; remove_demo*.sql treat it as still pristine.
const StarterDemoCafeTaxCodeName = "Café dine-in / takeaway"

// ErrStarterTaxCodesTillHasSales: StarterTaxApply.OnlyIfNoSales was set and
// the till has sold. The automatic pass (setup, sample data) stops; a
// trading till changes its codes from the Tax codes warning instead.
var ErrStarterTaxCodesTillHasSales = errors.New("the till already has sales")

type starterTaxCode struct {
	id, name   string
	rate       int
	takeaway   *int
	followsStd bool // rate becomes the shop's standard rate
	followsRed bool // rate (or, with followsStd, the takeaway rate) becomes the reduced rate
	newName    string
}

func intp(v int) *int { return &v }

// starterTaxCodes are the seeded values, exactly as 001_init.sql and
// seeddata/demo_catalogue.sql write them (TestStarterTaxCodesMatchSeeds).
var starterTaxCodes = []starterTaxCode{
	{id: "tax_std", name: "Standard VAT", rate: 2000, followsStd: true},
	{id: "tax_red", name: "Reduced VAT", rate: 500, followsRed: true},
	{id: "tax_demo_cafe", name: "Café dine-in 20% / takeaway 5%", rate: 2000, takeaway: intp(500), followsStd: true, followsRed: true, newName: StarterDemoCafeTaxCodeName},
}

// StarterTaxRates are the shop's rates the starter codes should carry:
// StandardBP is the rate the operator confirmed in setup (prefilled from
// country_settings); ReducedBP only when HasReduced (the country has one
// researched single reduced rate, BuiltinStarterReducedTaxRateBP).
type StarterTaxRates struct {
	// Country selects the sample items' per-country code links
	// (seeddata/demo_country_tax.sql); blank = none.
	Country    string
	StandardBP int
	// CountryStandardBP is the country's built-in standard rate
	// (BuiltinStandardTaxRateBP), HasCountryStandard whether there is one.
	CountryStandardBP  int
	HasCountryStandard bool
	ReducedBP          int
	HasReduced         bool
	// RateAllowed, when set, is the country's fiscal rate-set check.
	RateAllowed func(bp int) bool
}

// StarterTaxCodeReview is a starter code the till does not change by
// itself; the Tax codes warning names it so the manager edits it.
type StarterTaxCodeReview struct {
	ID, Name   string
	RateBP     int
	TakeawayBP *int
	// InUse: the reduced code items use, in a country without one
	// researched reduced rate.
	InUse bool
}

// StarterTaxApply controls ApplyStarterTaxCodes. OnlyIfNoSales is the
// automatic pass's guard; ActorID and Reason go into the audit row.
type StarterTaxApply struct {
	OnlyIfNoSales bool
	ActorID       string
	Reason        string
}

// StarterTaxCodeChange is one planned or applied change.
type StarterTaxCodeChange struct {
	ID             string
	Name           string
	FromBP         int
	FromTakeawayBP *int
	ToName         string
	ToBP           int
	ToTakeawayBP   *int
	Deactivate     bool
}

// PlanStarterTaxCodes lists the changes ApplyStarterTaxCodes would make.
// Read-only; empty when every starter code already matches (or was edited).
func (r *CatalogRepo) PlanStarterTaxCodes(ctx context.Context, want StarterTaxRates) ([]StarterTaxCodeChange, error) {
	return planStarterTaxCodes(ctx, r.db, want)
}

type starterQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func planStarterTaxCodes(ctx context.Context, q starterQuerier, want StarterTaxRates) ([]StarterTaxCodeChange, error) {
	var out []StarterTaxCodeChange
	for _, s := range starterTaxCodes {
		var name string
		var rate int
		var takeaway sql.NullInt64
		var active, linked, used bool
		err := q.QueryRowContext(ctx, `
SELECT t.name, t.rate_basis_points, t.takeaway_rate_basis_points, t.is_active,
       EXISTS (SELECT 1 FROM cloud_links l WHERE l.entity = 'tax_code' AND l.local_id = t.id),
       EXISTS (SELECT 1 FROM items i WHERE i.tax_code_id = t.id)
FROM tax_codes t WHERE t.id = ?`, s.id).Scan(&name, &rate, &takeaway, &active, &linked, &used)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("starter tax code %s: %w", s.id, err)
		}
		if linked || !active || name != s.name || rate != s.rate || !sameTakeaway(takeaway, s.takeaway) {
			continue // the shop's (or the cloud's) own row now
		}
		ch := StarterTaxCodeChange{ID: s.id, Name: name, FromBP: rate, FromTakeawayBP: s.takeaway, ToName: name, ToBP: rate, ToTakeawayBP: s.takeaway}
		switch {
		case s.followsStd && s.followsRed: // the sample café pair
			ch.ToBP = want.StandardBP
			ch.ToTakeawayBP = nil
			if want.HasReduced && want.ReducedBP != want.StandardBP {
				ch.ToTakeawayBP = intp(want.ReducedBP)
			}
		case s.followsStd:
			ch.ToBP = want.StandardBP
		case s.followsRed:
			if want.HasReduced {
				ch.ToBP = want.ReducedBP
			} else if !used {
				// No researched single reduced rate: never leave the UK's
				// 5 % active as a pickable code. An item already on it
				// stays as it is (the warning keeps naming it).
				ch.Deactivate = true
			}
		}
		if s.newName != "" && (ch.ToBP != ch.FromBP || !sameIntPtr(ch.ToTakeawayBP, ch.FromTakeawayBP)) {
			ch.ToName = s.newName
		}
		if ch.ToBP == ch.FromBP && sameIntPtr(ch.ToTakeawayBP, ch.FromTakeawayBP) && !ch.Deactivate {
			continue
		}
		out = append(out, ch)
	}
	return out, nil
}

// StarterTaxCodeNeedsReview reports whether a starter code still carries a
// seeded rate that does not match want but cannot be changed automatically
// (today: the 5 % reduced code with items on it, in a country without one
// researched reduced rate). The warning names it so the shop decides.
func (r *CatalogRepo) StarterTaxCodeNeedsReview(ctx context.Context, want StarterTaxRates) ([]StarterTaxCodeReview, error) {
	if want.HasReduced {
		return nil, nil
	}
	var out []StarterTaxCodeReview
	for _, s := range starterTaxCodes {
		if !s.followsRed || s.followsStd {
			continue
		}
		var n int
		if err := r.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM tax_codes t
WHERE t.id = ? AND t.name = ? AND t.rate_basis_points = ? AND t.is_active = 1
  AND NOT EXISTS (SELECT 1 FROM cloud_links l WHERE l.entity = 'tax_code' AND l.local_id = t.id)
  AND EXISTS (SELECT 1 FROM items i WHERE i.tax_code_id = t.id)`, s.id, s.name, s.rate).Scan(&n); err != nil {
			return nil, fmt.Errorf("starter tax code review %s: %w", s.id, err)
		}
		if n > 0 {
			out = append(out, StarterTaxCodeReview{ID: s.id, Name: s.name, RateBP: s.rate, InUse: true})
		}
	}
	return out, nil
}

// ApplyStarterTaxCodes makes the planned changes in one transaction and
// writes one audit_log row per changed code (entity tax_code, action
// starter_rates_applied, before/after in data_json). Past sales are not
// touched: every sale line stores its own rate. Returns what changed.
func (r *CatalogRepo) ApplyStarterTaxCodes(ctx context.Context, want StarterTaxRates, opt StarterTaxApply) ([]StarterTaxCodeChange, error) {
	codes, _, err := r.runStarterTaxCodes(ctx, want, opt, true)
	return codes, err
}

// PlanStarterSampleItems is how many sample items ApplyStarterTaxCodes
// would move to the country's codes: a dry run in a rolled-back
// transaction (the move depends on the codes' rates after their change).
func (r *CatalogRepo) PlanStarterSampleItems(ctx context.Context, want StarterTaxRates) (int, error) {
	_, n, err := r.runStarterTaxCodes(ctx, want, StarterTaxApply{}, false)
	return n, err
}

func (r *CatalogRepo) runStarterTaxCodes(ctx context.Context, want StarterTaxRates, opt StarterTaxApply, commit bool) ([]StarterTaxCodeChange, int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("begin starter tax codes: %w", err)
	}
	defer tx.Rollback()
	if opt.OnlyIfNoSales {
		var sold bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sales)`).Scan(&sold); err != nil {
			return nil, 0, fmt.Errorf("starter tax codes: check sales: %w", err)
		}
		if sold {
			return nil, 0, ErrStarterTaxCodesTillHasSales
		}
	}
	plan, err := planStarterTaxCodes(ctx, tx, want)
	if err != nil {
		return nil, 0, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, ch := range plan {
		active := 1
		if ch.Deactivate {
			active = 0
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE tax_codes SET name = ?, rate_basis_points = ?, takeaway_rate_basis_points = ?, is_active = ?
WHERE id = ?`, ch.ToName, ch.ToBP, nullableIntPtr(ch.ToTakeawayBP), active, ch.ID); err != nil {
			if isUniqueViolation(err) {
				return nil, 0, ErrTaxCodeNameExists
			}
			return nil, 0, fmt.Errorf("starter tax code %s: %w", ch.ID, err)
		}
		payload, _ := json.Marshal(map[string]any{
			"reason": opt.Reason,
			"from":   map[string]any{"name": ch.Name, "rate_bp": ch.FromBP, "takeaway_rate_bp": ch.FromTakeawayBP, "active": true},
			"to":     map[string]any{"name": ch.ToName, "rate_bp": ch.ToBP, "takeaway_rate_bp": ch.ToTakeawayBP, "active": !ch.Deactivate},
		})
		if _, err := tx.ExecContext(ctx, `
INSERT INTO audit_log (id, actor_id, entity_type, entity_id, action, data_json, created_at)
VALUES (?, ?, 'tax_code', ?, 'starter_rates_applied', ?, ?)`, uuid.NewString(), nullIfEmpty(opt.ActorID), ch.ID, string(payload), now); err != nil {
			return nil, 0, fmt.Errorf("starter tax code %s: audit: %w", ch.ID, err)
		}
	}
	moved, err := moveSampleItemsForCountry(ctx, tx, want, opt, now)
	if err != nil {
		return nil, 0, err
	}
	if !commit {
		return plan, moved, nil // dry run: the deferred Rollback undoes it
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, fmt.Errorf("commit starter tax codes: %w", err)
	}
	return plan, moved, nil
}

// moveSampleItemsForCountry re-links sample items to the country's codes
// (seeddata/demo_country_tax.sql) while each is still sample data on its
// seeded code and the target code is active at the country's starter rate.
// One audit_log row per item (entity item, action sample_tax_code_applied).
func moveSampleItemsForCountry(ctx context.Context, tx *sql.Tx, want StarterTaxRates, opt StarterTaxApply, now string) (int, error) {
	if want.Country == "" {
		return 0, nil
	}
	if _, err := tx.ExecContext(ctx, seeddata.DemoCountryTaxSQL); err != nil {
		return 0, fmt.Errorf("sample item tax codes: load: %w", err)
	}
	defer func() { _, _ = tx.ExecContext(ctx, `DROP TABLE IF EXISTS temp.demo_country_tax`) }()
	red := -1
	if want.HasReduced {
		red = want.ReducedBP
	}
	rows, err := tx.QueryContext(ctx, `
SELECT m.item_id, m.from_code, m.to_code FROM demo_country_tax m
JOIN items i ON i.id = m.item_id AND i.is_sample_data = 1 AND i.tax_code_id = m.from_code
JOIN tax_codes t ON t.id = m.to_code AND t.is_active = 1
 AND t.rate_basis_points = CASE m.to_code WHEN 'tax_std' THEN ? WHEN 'tax_red' THEN ? ELSE -1 END
WHERE m.country = ?
ORDER BY m.item_id`, want.StandardBP, red, normaliseCountryCode(want.Country))
	if err != nil {
		return 0, fmt.Errorf("sample item tax codes: %w", err)
	}
	type move struct{ id, from, to string }
	var moves []move
	for rows.Next() {
		var m move
		if err := rows.Scan(&m.id, &m.from, &m.to); err != nil {
			rows.Close()
			return 0, fmt.Errorf("sample item tax codes: scan: %w", err)
		}
		moves = append(moves, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("sample item tax codes: %w", err)
	}
	for _, m := range moves {
		if _, err := tx.ExecContext(ctx, `UPDATE items SET tax_code_id = ? WHERE id = ?`, m.to, m.id); err != nil {
			return 0, fmt.Errorf("sample item %s: %w", m.id, err)
		}
		payload, _ := json.Marshal(map[string]any{"reason": opt.Reason, "from_tax_code_id": m.from, "to_tax_code_id": m.to})
		if _, err := tx.ExecContext(ctx, `
INSERT INTO audit_log (id, actor_id, entity_type, entity_id, action, data_json, created_at)
VALUES (?, ?, 'item', ?, 'sample_tax_code_applied', ?, ?)`, uuid.NewString(), nullIfEmpty(opt.ActorID), m.id, string(payload), now); err != nil {
			return 0, fmt.Errorf("sample item %s: audit: %w", m.id, err)
		}
	}
	return len(moves), nil
}

func sameTakeaway(got sql.NullInt64, want *int) bool {
	if want == nil {
		return !got.Valid
	}
	return got.Valid && int(got.Int64) == *want
}

func sameIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
