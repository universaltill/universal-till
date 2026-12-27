package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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
// A cloud-linked code still on the seeded rates is listed for review
// instead (review S4). The standard rate is applied only when it is the
// country's built-in standard rate, and every target rate passes the
// country's fiscal rate-set check first (ADR-0136 Decision 8, review S3).
// Names are kept (ADR-0162 §4 adopts the seed codes by name) except the
// sample café code, whose seeded name states the UK rates.

// StarterDemoCafeTaxCodeName is the sample café code's name once its rates
// follow the shop's country; remove_demo*.sql treat it as still pristine.
const StarterDemoCafeTaxCodeName = "Café dine-in / takeaway"

type starterTaxCode struct {
	id, name   string
	rate       int
	takeaway   *int
	followsStd bool // rate becomes the shop's standard rate
	followsRed bool // rate (or, with followsStd, the takeaway rate) becomes the reduced rate
	newName    string
	// sampleOnly: sample data, which follows the country even on a till
	// that has sold (review S5); the till's own codes do not.
	sampleOnly bool
}

func intp(v int) *int { return &v }

// starterTaxCodes are the seeded values, exactly as 001_init.sql and
// seeddata/demo_catalogue.sql write them (TestStarterTaxCodesMatchSeeds).
var starterTaxCodes = []starterTaxCode{
	{id: "tax_std", name: "Standard VAT", rate: 2000, followsStd: true},
	{id: "tax_red", name: "Reduced VAT", rate: 500, followsRed: true},
	{id: "tax_demo_cafe", name: "Café dine-in 20% / takeaway 5%", rate: 2000, takeaway: intp(500), followsStd: true, followsRed: true, newName: StarterDemoCafeTaxCodeName, sampleOnly: true},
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
	// A code following the standard rate is changed only when StandardBP
	// equals it; otherwise it is listed for review.
	CountryStandardBP  int
	HasCountryStandard bool
	ReducedBP          int
	HasReduced         bool
	// RateAllowed, when set, is the country's fiscal rate-set check (the
	// one the tax-code create/update handlers use). A change to a rate it
	// refuses is not made; the code is listed for review.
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
// automatic pass's guard: on a till that has sold (sales or a reset's
// sales_archive), the till's own starter codes are left alone, while
// sample data (the café code, the sample items' links) still follows the
// country. ActorID and Reason go into the audit row.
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

	sampleOnly bool
}

type starterQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

type starterPlan struct {
	changes []StarterTaxCodeChange
	review  []StarterTaxCodeReview
}

// PlanStarterTaxCodes lists the changes ApplyStarterTaxCodes would make.
// Plain reads, no transaction; empty when every starter code already
// matches (or was edited).
func (r *CatalogRepo) PlanStarterTaxCodes(ctx context.Context, want StarterTaxRates) ([]StarterTaxCodeChange, error) {
	p, err := planStarterTaxCodes(ctx, r.db, want)
	return p.changes, err
}

// StarterTaxCodeNeedsReview lists starter codes still on a seeded rate
// that does not match want but that the till does not change by itself:
// the reduced code items use where the country has no single reduced
// rate (InUse); a cloud-linked code (S4); the standard code when the
// shop's rate is not the country's standard rate (S3); a code whose target
// rate the fiscal rate-set check refuses. The warning names each.
func (r *CatalogRepo) StarterTaxCodeNeedsReview(ctx context.Context, want StarterTaxRates) ([]StarterTaxCodeReview, error) {
	p, err := planStarterTaxCodes(ctx, r.db, want)
	return p.review, err
}

func planStarterTaxCodes(ctx context.Context, q starterQuerier, want StarterTaxRates) (starterPlan, error) {
	var p starterPlan
	for _, s := range starterTaxCodes {
		var name string
		var rate int
		var takeaway sql.NullInt64
		var active, linked, used, nameTaken bool
		err := q.QueryRowContext(ctx, `
SELECT t.name, t.rate_basis_points, t.takeaway_rate_basis_points, t.is_active,
       EXISTS (SELECT 1 FROM cloud_links l WHERE l.entity = 'tax_code' AND l.local_id = t.id),
       EXISTS (SELECT 1 FROM items i WHERE i.tax_code_id = t.id),
       EXISTS (SELECT 1 FROM tax_codes o WHERE o.name = ? AND o.id <> t.id)
FROM tax_codes t WHERE t.id = ?`, s.newName, s.id).Scan(&name, &rate, &takeaway, &active, &linked, &used, &nameTaken)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return starterPlan{}, fmt.Errorf("starter tax code %s: %w", s.id, err)
		}
		if !active || rate != s.rate || !sameTakeaway(takeaway, s.takeaway) {
			continue // the shop's (or the cloud's) own rates now
		}
		if !linked && name != s.name {
			continue // renamed by the shop: its own code now
		}
		ch := StarterTaxCodeChange{ID: s.id, Name: name, FromBP: rate, FromTakeawayBP: s.takeaway, ToName: name, ToBP: rate, ToTakeawayBP: s.takeaway, sampleOnly: s.sampleOnly}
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
			} else {
				// No researched single reduced rate: never leave the UK's
				// 5 % active as a pickable code (unless items use it, below).
				ch.Deactivate = true
			}
		}
		if ch.ToBP == ch.FromBP && sameIntPtr(ch.ToTakeawayBP, ch.FromTakeawayBP) && !ch.Deactivate {
			continue
		}
		review := StarterTaxCodeReview{ID: s.id, Name: name, RateBP: rate, TakeawayBP: s.takeaway}
		switch {
		case linked:
			// The cloud catalogue owns it (S4): never overwritten, named.
			p.review = append(p.review, review)
			continue
		case s.followsStd && (!want.HasCountryStandard || want.StandardBP != want.CountryStandardBP):
			// The shop's rate is not the country's standard rate (S3).
			p.review = append(p.review, review)
			continue
		case ch.Deactivate && used:
			review.InUse = true
			p.review = append(p.review, review)
			continue
		case !starterRatesAllowed(want, ch):
			p.review = append(p.review, review)
			continue
		}
		if s.newName != "" && !nameTaken {
			ch.ToName = s.newName
		}
		p.changes = append(p.changes, ch)
	}
	return p, nil
}

// starterRatesAllowed runs the country's fiscal rate-set check on a
// change's target rates (ADR-0136 Decision 8) before anything is written.
func starterRatesAllowed(want StarterTaxRates, ch StarterTaxCodeChange) bool {
	if want.RateAllowed == nil || ch.Deactivate {
		return true
	}
	if !want.RateAllowed(ch.ToBP) {
		return false
	}
	return ch.ToTakeawayBP == nil || want.RateAllowed(*ch.ToTakeawayBP)
}

// ApplyStarterTaxCodes makes the planned changes in one transaction and
// writes one audit_log row per changed code (entity tax_code, action
// starter_rates_applied, before/after in data_json) and per moved sample
// item (entity item, action sample_tax_code_applied). Past sales are not
// touched: every sale line stores its own rate. Returns what changed.
func (r *CatalogRepo) ApplyStarterTaxCodes(ctx context.Context, want StarterTaxRates, opt StarterTaxApply) ([]StarterTaxCodeChange, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin starter tax codes: %w", err)
	}
	defer tx.Rollback()
	sold := false
	if opt.OnlyIfNoSales {
		if err := tx.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM sales) OR EXISTS (SELECT 1 FROM sales_archive)`).Scan(&sold); err != nil {
			return nil, fmt.Errorf("starter tax codes: check sales: %w", err)
		}
	}
	plan, err := planStarterTaxCodes(ctx, tx, want)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var applied []StarterTaxCodeChange
	for _, ch := range plan.changes {
		if sold && !ch.sampleOnly {
			continue // a trading till changes its own codes from the warning
		}
		active := 1
		if ch.Deactivate {
			active = 0
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE tax_codes SET name = ?, rate_basis_points = ?, takeaway_rate_basis_points = ?, is_active = ?
WHERE id = ?`, ch.ToName, ch.ToBP, nullableIntPtr(ch.ToTakeawayBP), active, ch.ID); err != nil {
			if isUniqueViolation(err) {
				return nil, ErrTaxCodeNameExists
			}
			return nil, fmt.Errorf("starter tax code %s: %w", ch.ID, err)
		}
		payload, _ := json.Marshal(map[string]any{
			"reason": opt.Reason,
			"from":   map[string]any{"name": ch.Name, "rate_bp": ch.FromBP, "takeaway_rate_bp": ch.FromTakeawayBP, "active": true},
			"to":     map[string]any{"name": ch.ToName, "rate_bp": ch.ToBP, "takeaway_rate_bp": ch.ToTakeawayBP, "active": !ch.Deactivate},
		})
		if _, err := tx.ExecContext(ctx, `
INSERT INTO audit_log (id, actor_id, entity_type, entity_id, action, data_json, created_at)
VALUES (?, ?, 'tax_code', ?, 'starter_rates_applied', ?, ?)`, uuid.NewString(), nullIfEmpty(opt.ActorID), ch.ID, string(payload), now); err != nil {
			return nil, fmt.Errorf("starter tax code %s: audit: %w", ch.ID, err)
		}
		applied = append(applied, ch)
	}
	if err := moveSampleItemsForCountry(ctx, tx, want, opt, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit starter tax codes: %w", err)
	}
	return applied, nil
}

// PlanStarterSampleItems is how many sample items ApplyStarterTaxCodes
// (the manager's action) would move to the country's codes. Plain reads,
// no transaction and no temp table (review S2: a page view must never take
// the till's write lock): the target codes' state after the planned
// re-rate is worked out in Go, then the data file's rows are counted.
func (r *CatalogRepo) PlanStarterSampleItems(ctx context.Context, want StarterTaxRates) (int, error) {
	if !seeddata.DemoCountryTaxHasRows(normaliseCountryCode(want.Country)) {
		return 0, nil
	}
	plan, err := planStarterTaxCodes(ctx, r.db, want)
	if err != nil {
		return 0, err
	}
	targets, err := sampleTargetCodes(ctx, r.db, want, plan.changes)
	if err != nil || len(targets) == 0 {
		return 0, err
	}
	query, args := sampleMovesQuery("COUNT(*)", want, targets)
	var n int
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("sample item tax codes: count: %w", err)
	}
	return n, nil
}

// RenamedStarterSampleItems names the active sample items the country's data
// would move but for their name: the shop renamed them, so they are its own
// and stay on another country's code. The Tax codes page asks to check them.
func (r *CatalogRepo) RenamedStarterSampleItems(ctx context.Context, want StarterTaxRates) ([]string, error) {
	if !seeddata.DemoCountryTaxHasRows(normaliseCountryCode(want.Country)) {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, seeddata.DemoCountryTaxCTE+`
SELECT i.name FROM demo_country_tax m
JOIN items i ON i.id = m.item_id AND i.is_sample_data = 1 AND i.is_active = 1 AND i.tax_code_id = m.from_code AND i.name <> m.seeded_name
WHERE m.country = ?
ORDER BY i.name, i.id`, normaliseCountryCode(want.Country))
	if err != nil {
		return nil, fmt.Errorf("renamed sample items: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("renamed sample items: scan: %w", err)
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// sampleTargetCodes are the starter codes a sample item may move to: each
// active at the country's starter rate, as the codes stand plus the
// planned changes (none when called inside the apply, after the writes).
func sampleTargetCodes(ctx context.Context, q starterQuerier, want StarterTaxRates, planned []StarterTaxCodeChange) ([]string, error) {
	var out []string
	for _, s := range starterTaxCodes {
		var target int
		switch {
		case s.followsStd && s.followsRed:
			continue // the café code is re-rated, never a sample item's target
		case s.followsStd:
			target = want.StandardBP
		case s.followsRed && want.HasReduced:
			target = want.ReducedBP
		default:
			continue
		}
		var rate int
		var active bool
		err := q.QueryRowContext(ctx, `SELECT rate_basis_points, is_active FROM tax_codes WHERE id = ?`, s.id).Scan(&rate, &active)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("sample item tax codes: %s: %w", s.id, err)
		}
		for _, ch := range planned {
			if ch.ID == s.id {
				rate, active = ch.ToBP, !ch.Deactivate
			}
		}
		if active && rate == target {
			out = append(out, s.id)
		}
	}
	return out, nil
}

// sampleMovesQuery selects cols over the country's rows of
// seeddata/demo_country_tax.sql whose item is still sample data with its
// seeded name and code and whose target is one of targets.
func sampleMovesQuery(cols string, want StarterTaxRates, targets []string) (string, []any) {
	args := []any{normaliseCountryCode(want.Country)}
	for _, t := range targets {
		args = append(args, t)
	}
	return seeddata.DemoCountryTaxCTE + `
SELECT ` + cols + ` FROM demo_country_tax m
JOIN items i ON i.id = m.item_id AND i.is_sample_data = 1 AND i.tax_code_id = m.from_code AND i.name = m.seeded_name
WHERE m.country = ? AND m.to_code IN (?` + strings.Repeat(", ?", len(targets)-1) + `)`, args
}

// moveSampleItemsForCountry re-links sample items to the country's codes
// (seeddata/demo_country_tax.sql) while each is still sample data on its
// seeded code and the target code is active at the country's starter rate.
// One audit_log row per item (entity item, action sample_tax_code_applied).
func moveSampleItemsForCountry(ctx context.Context, tx *sql.Tx, want StarterTaxRates, opt StarterTaxApply, now string) error {
	if !seeddata.DemoCountryTaxHasRows(normaliseCountryCode(want.Country)) {
		return nil
	}
	targets, err := sampleTargetCodes(ctx, tx, want, nil)
	if err != nil || len(targets) == 0 {
		return err
	}
	query, args := sampleMovesQuery("m.item_id, m.from_code, m.to_code", want, targets)
	rows, err := tx.QueryContext(ctx, query+"\nORDER BY m.item_id", args...)
	if err != nil {
		return fmt.Errorf("sample item tax codes: %w", err)
	}
	type move struct{ id, from, to string }
	var moves []move
	for rows.Next() {
		var m move
		if err := rows.Scan(&m.id, &m.from, &m.to); err != nil {
			rows.Close()
			return fmt.Errorf("sample item tax codes: scan: %w", err)
		}
		moves = append(moves, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("sample item tax codes: %w", err)
	}
	for _, m := range moves {
		if _, err := tx.ExecContext(ctx, `UPDATE items SET tax_code_id = ? WHERE id = ?`, m.to, m.id); err != nil {
			return fmt.Errorf("sample item %s: %w", m.id, err)
		}
		payload, _ := json.Marshal(map[string]any{"reason": opt.Reason, "from_tax_code_id": m.from, "to_tax_code_id": m.to})
		if _, err := tx.ExecContext(ctx, `
INSERT INTO audit_log (id, actor_id, entity_type, entity_id, action, data_json, created_at)
VALUES (?, ?, 'item', ?, 'sample_tax_code_applied', ?, ?)`, uuid.NewString(), nullIfEmpty(opt.ActorID), m.id, string(payload), now); err != nil {
			return fmt.Errorf("sample item %s: audit: %w", m.id, err)
		}
	}
	return nil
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
