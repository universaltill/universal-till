package pages

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// A tax code saved from my. (the items' codes: cloudsync_item_tax_code.go).

// taxCodeSave is a decoded save_tax_code:
//
//	{id, create?, name?, rate_bp?, takeaway_rate_bp? | clear_takeaway? |
//	 keep_charged_takeaway?, takeaway_charged_seen_bp?, active?}
//
// Any of the three takeaway fields decides what takeaway sales are charged.
// takeaway_charged_seen_bp is the rate the person saw charged (the dine-in
// rate when there was no switch): if the till charges another one by now, the
// message is refused instead of overwriting a rate the person never saw.
type taxCodeSave struct {
	data.TaxCodeSave
	KeepCharged bool
	SeenBP      *int
}

func (s taxCodeSave) setsTakeaway() bool {
	return s.TakeawayBP != nil || s.ClearTakeaway || s.KeepCharged
}

func decodeTaxCodeSave(p cloudsync.ShopSetupPayload) (taxCodeSave, error) {
	s := taxCodeSave{TaxCodeSave: data.TaxCodeSave{ID: p.ID("id")}}
	if s.ID == "" {
		return s, errors.New("missing id")
	}
	var ok bool
	if s.Name, ok = p.Str("name"); !ok {
		return s, errors.New("bad name")
	}
	for k, dst := range map[string]**int{"rate_bp": &s.RateBP, "takeaway_rate_bp": &s.TakeawayBP, "takeaway_charged_seen_bp": &s.SeenBP} {
		v, ok := p.Int(k)
		if !ok {
			return s, errors.New("bad " + k)
		}
		if v != nil {
			n := int(*v)
			*dst = &n
		}
	}
	if s.Active, ok = p.Bool("active"); !ok {
		return s, errors.New("bad active")
	}
	for k, dst := range map[string]*bool{"create": &s.Create, "clear_takeaway": &s.ClearTakeaway, "keep_charged_takeaway": &s.KeepCharged} {
		v, ok := p.Bool(k)
		if !ok {
			return s, errors.New("bad " + k)
		}
		*dst = v != nil && *v
	}
	if s.KeepCharged && (s.TakeawayBP != nil || s.ClearTakeaway) {
		return s, errors.New("a takeaway rate cannot be both set and kept")
	}
	if s.KeepCharged && s.RateBP != nil {
		// With no own takeaway rate charged, "keep" would follow the new one.
		return s, errors.New("a new dine-in rate and a kept takeaway rate cannot be sent together")
	}
	if s.Name == nil && s.RateBP == nil && s.Active == nil && !s.setsTakeaway() {
		return s, errors.New("nothing to change")
	}
	return s, nil
}

func cloudSaveTaxCode(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	s, err := decodeTaxCodeSave(p)
	if err != nil {
		return "", err
	}
	repo := data.NewCatalogRepo(d.Db)
	var res data.TaxCodeSaveResult
	err = withTakeawayTx(ctx, d.Db, func(tx *sql.Tx) (bool, error) {
		rate, saved, err := repo.TaxCodeRatesTx(ctx, tx, s.ID)
		exists := err == nil
		if err != nil && !errors.Is(err, data.ErrTaxCodeNotFound) {
			return false, err
		}
		sw, err := loadTakeawaySwitchTx(ctx, tx, d.Db)
		if err != nil {
			return false, fmt.Errorf("read the charged takeaway rates: %w", err)
		}
		charged := sw.Charged(s.ID, rate)
		codes, err := repo.ListAllTaxCodesTx(ctx, tx)
		if err != nil {
			return false, err
		}
		was := ""
		for _, c := range codes {
			if c.ID == s.ID {
				was = c.Name
			}
		}
		if exists && s.setsTakeaway() && sw.Active {
			now := rate
			if charged != nil {
				now = *charged
			}
			// Already as asked: the message was applied before and its
			// answer was lost.
			done := !s.KeepCharged && sameRate(charged, saved) && sameRate(charged, wantedTakeaway(s, rate))
			if s.SeenBP != nil && *s.SeenBP != now && !done {
				return false, errors.New("the takeaway rate charged on the till changed since this page was loaded; reload it and try again")
			}
		}
		if s.KeepCharged {
			if !exists || !sw.Active {
				return false, errors.New("no takeaway rate is charged on this till, so there is none to keep")
			}
			s.TakeawayBP, s.ClearTakeaway = charged, charged == nil
		}
		if err := refuseZeroTakeawayTx(ctx, tx, d.Db, s.TakeawayBP); err != nil {
			return false, err
		}
		if res, err = repo.SaveTaxCodeTx(ctx, tx, s.TaxCodeSave, func(rateBP int, takeawayBP *int) bool {
			return taxCodeRatesRefusedForCountry(d.CurrentState().Country, rateBP, takeawayBP)
		}); err != nil {
			return false, err
		}
		var moved bool
		if s.setsTakeaway() {
			moved, err = chargeTakeawayTx(ctx, tx, d.Db, cloudActor, s.ID, res.Rates.TakeawayBP)
		} else {
			moved, err = followTakeawayTx(ctx, tx, d.Db, cloudActor, s.ID, res.PrevRates, res.Rates)
		}
		if err != nil {
			return false, err
		}
		after, err := loadTakeawaySwitchTx(ctx, tx, d.Db)
		if err != nil {
			return false, err
		}
		row := map[string]any{"created": res.Created, "changed": res.Changed,
			"to": auditRates{Name: res.Name, RateBP: int64(res.Rates.RateBP), TakeawayBP: int64(effectiveRate(res.Rates.RateBP, after.Charged(s.ID, res.Rates.RateBP)))}}
		if exists {
			row["from"] = auditRates{Name: was, RateBP: int64(rate), TakeawayBP: int64(effectiveRate(rate, charged))}
		}
		return moved, data.NewPOSRepo(d.Db).InsertAudit(ctx, tx, cloudActor, "tax_code", s.ID, "cloud_tax_code_saved", row, time.Now().UTC().Format(time.RFC3339), "")
	})
	if err != nil {
		return "", err
	}
	if res.Created {
		return "created tax code " + res.Name, nil
	}
	return "updated tax code " + res.Name, nil
}

// wantedTakeaway is the takeaway rate the message asks for, nil = the dine-in
// rate.
func wantedTakeaway(s taxCodeSave, rateBP int) *int {
	if s.RateBP != nil {
		rateBP = *s.RateBP
	}
	if s.TakeawayBP == nil || *s.TakeawayBP == rateBP {
		return nil
	}
	return s.TakeawayBP
}
