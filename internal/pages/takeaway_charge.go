package pages

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/plugins"
)

// A tax code holds a takeaway rate, but a takeaway sale is charged the rate
// in the tax plugin's own takeaway_rate_overrides setting (ADR-0151: core
// pricing never reads the code's column). This file keeps the two in step:
//
//   - a person typing a takeaway rate (the Tax codes screen, save_tax_code
//     from my.) makes it the charged rate: chargeTakeawayTx;
//   - a rate arriving with the cloud catalogue moves the charged rate only
//     while the two were in step: followTakeawayTx. A shop whose values
//     already differed keeps what it charges; the Tax codes screen and my.
//     show both and let a person settle it.
//
// The plugin is found by its tax.rate.ask hook, never by an id or a country.

const takeawayOverrides = "takeaway_rate_overrides"

// errTakeawayZero: the rate switch reads a rate of 0 or less as "no opinion"
// (ut-docs#1351), so 0 % takeaway would be saved and never charged.
var errTakeawayZero = errors.New("the takeaway rate cannot be 0: leave it out to charge the dine-in rate")

// takeawayRateOwnerTx resolves the plugin that switches rates by order type
// through a takeaway_rate_overrides setting: it holds the tax.rate.ask hook
// (ADR-0129 §2) AND its manifest declares the setting. The hook alone is not
// enough: the UK tax plugin holds it and switches rates its own way. An
// enabled plugin wins over a disabled one. found=false: none is installed;
// active=false: installed but disabled (ut-docs#531). tx may be nil.
func takeawayRateOwnerTx(ctx context.Context, tx *sql.Tx, db *sql.DB) (id string, active, found bool, err error) {
	holders, err := data.NewPluginRepo(db).HookHoldersTx(ctx, tx, taxRateAskEvent)
	if err != nil {
		return "", false, false, err
	}
	for _, h := range holders {
		ok, err := plugins.VersionDeclaresSetting(h.ID, h.Version, takeawayOverrides)
		if err != nil {
			// An unreadable manifest: the plugin can't be loaded either.
			log.Printf("[tax] manifest of %s %s: %v", h.ID, h.Version, err)
			continue
		}
		if ok {
			return h.ID, h.Active, true, nil
		}
	}
	return "", false, false, nil
}

func takeawayRateOwner(ctx context.Context, db *sql.DB) (id string, active, found bool, err error) {
	return takeawayRateOwnerTx(ctx, nil, db)
}

// takeawaySwitch is what the installed rate switch charges.
type takeawaySwitch struct {
	// Active: a plugin that switches rates is installed and on.
	Active  bool
	charged map[string]int
}

// loadTakeawaySwitchTx reads the switch; tx may be nil. A disabled plugin's
// map is read too, for inStep; it charges nothing (Active false).
func loadTakeawaySwitchTx(ctx context.Context, tx *sql.Tx, db *sql.DB) (takeawaySwitch, error) {
	owner, active, found, err := takeawayRateOwnerTx(ctx, tx, db)
	if err != nil || !found {
		return takeawaySwitch{}, err
	}
	m, err := data.NewPluginRepo(db).JSONMapSettingTx(ctx, tx, owner, takeawayOverrides)
	if err != nil {
		return takeawaySwitch{}, err
	}
	return takeawaySwitch{Active: active, charged: m}, nil
}

func loadTakeawaySwitch(ctx context.Context, db *sql.DB) (takeawaySwitch, error) {
	return loadTakeawaySwitchTx(ctx, nil, db)
}

// Charged is the takeaway rate really charged for a code, nil = the dine-in
// rate.
func (s takeawaySwitch) Charged(id string, rateBP int) *int {
	if !s.Active {
		return nil
	}
	return s.entry(id, rateBP)
}

func (s takeawaySwitch) entry(id string, rateBP int) *int {
	bp, ok := s.charged[id]
	if !ok || bp <= 0 {
		return nil
	}
	return ownTakeawayRate(rateBP, &bp)
}

// ownTakeawayRate is nil when takeaway has no rate of its own: none, or the
// dine-in rate.
func ownTakeawayRate(rateBP int, takeawayBP *int) *int {
	if takeawayBP == nil || *takeawayBP == rateBP {
		return nil
	}
	return takeawayBP
}

// Differs reports whether the saved takeaway rate is not the charged one.
func (s takeawaySwitch) Differs(id string, rateBP int, saved *int) bool {
	return s.Active && !s.inStep(id, rateBP, saved)
}

// inStep: the plugin holds the saved rate, on or off.
func (s takeawaySwitch) inStep(id string, rateBP int, saved *int) bool {
	return sameRate(s.entry(id, rateBP), ownTakeawayRate(rateBP, saved))
}

func sameRate(a, b *int) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// chargeTakeawayTx sets the charged takeaway rate of one code (nil = the
// dine-in rate) and writes the audit record. The caller calls
// takeawayChargeChanged after its commit when it answers true. No rate switch
// installed: nothing to move; a first install takes the saved rates.
func chargeTakeawayTx(ctx context.Context, tx *sql.Tx, db *sql.DB, actor, id string, to *int) (bool, error) {
	repo := data.NewPluginRepo(db)
	owner, _, found, err := takeawayRateOwnerTx(ctx, tx, db)
	if err != nil || !found {
		return false, err
	}
	if to != nil && *to <= 0 {
		to = nil
	}
	var from *int
	n, err := repo.EditJSONMapSettingTx(ctx, tx, owner, takeawayOverrides, func(m map[string]int) int {
		if v, ok := m[id]; ok {
			from = &v
		}
		if sameRate(from, to) {
			return 0
		}
		if to == nil {
			delete(m, id)
		} else {
			m[id] = *to
		}
		return 1
	})
	if err != nil || n == 0 {
		return false, err
	}
	err = data.NewPOSRepo(db).InsertAudit(ctx, tx, actor, "tax_code", id, "takeaway_rate_charged",
		map[string]any{"from_bp": from, "to_bp": to}, time.Now().UTC().Format(time.RFC3339), "")
	if err != nil {
		return false, fmt.Errorf("takeaway rate audit: %w", err)
	}
	return true, nil
}

// followTakeawayTx: a tax code was saved without anybody choosing its takeaway
// rate. The charge follows only if saved and charged rate were in step before.
// An entry equal to the old dine-in rate is in step with "no takeaway rate":
// it goes away with that rate instead of waking up as a rate nobody chose.
func followTakeawayTx(ctx context.Context, tx *sql.Tx, db *sql.DB, actor, id string, from, to data.TaxRates) (bool, error) {
	if from.RateBP == to.RateBP && sameRate(from.TakeawayBP, to.TakeawayBP) {
		return false, nil
	}
	sw, err := loadTakeawaySwitchTx(ctx, tx, db)
	if err != nil || !sw.inStep(id, from.RateBP, from.TakeawayBP) {
		return false, err
	}
	return chargeTakeawayTx(ctx, tx, db, actor, id, to.TakeawayBP)
}

// takeawayChargeChanged makes the next sale ask the plugin again: answers are
// cached per bus generation. Call it after the commit.
func takeawayChargeChanged(db *sql.DB) { plugins.SharedBus(db).BumpGeneration() }

// refuseZeroTakeawayTx is errTakeawayZero when a rate switch is installed and
// the wanted takeaway rate is 0 on a code whose dine-in rate is not.
func refuseZeroTakeawayTx(ctx context.Context, tx *sql.Tx, db *sql.DB, takeawayBP *int) error {
	if takeawayBP == nil || *takeawayBP > 0 {
		return nil
	}
	_, _, found, err := takeawayRateOwnerTx(ctx, tx, db)
	if err != nil {
		return err
	}
	if found {
		return errTakeawayZero
	}
	return nil
}

// withTakeawayTx runs fn in one transaction, so a tax code and what it
// charges are saved together or not at all; fn reports whether the charged
// rate moved.
func withTakeawayTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) (bool, error)) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	moved, err := fn(tx)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if moved {
		takeawayChargeChanged(db)
	}
	return nil
}

// createTaxCodeCharged and updateTaxCodeCharged are the Tax codes screen's
// saves. A takeaway rate the person changed is charged; anything else (a
// rename, on/off, a new dine-in rate) goes by followTakeawayTx.
func createTaxCodeCharged(ctx context.Context, db *sql.DB, actor, name string, rateBP int, takeawayBP *int) error {
	repo := data.NewCatalogRepo(db)
	return withTakeawayTx(ctx, db, func(tx *sql.Tx) (bool, error) {
		if err := refuseZeroTakeawayTx(ctx, tx, db, takeawayBP); err != nil {
			return false, err
		}
		id, err := repo.CreateTaxCodeTx(ctx, tx, name, rateBP, takeawayBP)
		if err != nil || takeawayBP == nil {
			return false, err
		}
		return chargeTakeawayTx(ctx, tx, db, actor, id, takeawayBP)
	})
}

func updateTaxCodeCharged(ctx context.Context, db *sql.DB, actor, id, name string, rateBP int, takeawayBP *int, active bool) error {
	repo := data.NewCatalogRepo(db)
	return withTakeawayTx(ctx, db, func(tx *sql.Tx) (bool, error) {
		oldRate, was, err := repo.TaxCodeRatesTx(ctx, tx, id)
		if err != nil {
			return false, err
		}
		typed := !sameRate(was, takeawayBP)
		if typed {
			if err := refuseZeroTakeawayTx(ctx, tx, db, takeawayBP); err != nil {
				return false, err
			}
		}
		if err := repo.UpdateTaxCodeTx(ctx, tx, id, name, rateBP, takeawayBP, active); err != nil {
			return false, err
		}
		if typed {
			return chargeTakeawayTx(ctx, tx, db, actor, id, takeawayBP)
		}
		return followTakeawayTx(ctx, tx, db, actor, id,
			data.TaxRates{RateBP: oldRate, TakeawayBP: was}, data.TaxRates{RateBP: rateBP, TakeawayBP: takeawayBP})
	})
}

// errTakeawayMoved: the rates are no longer the ones the person was shown.
var errTakeawayMoved = errors.New("the tax code's rates changed since the page was shown")

// settleTakeaway ends a difference between the saved and the charged
// takeaway rate: useSaved charges the saved rate, else the code takes the
// rate that is charged and this till's prices stay. shownSaved and
// shownCharged are the rates the person saw (the dine-in rate where takeaway
// has none of its own); anything else by now is errTakeawayMoved.
func settleTakeaway(ctx context.Context, db *sql.DB, actor, id string, useSaved bool, shownSaved, shownCharged int, refused func(rateBP int, takeawayBP *int) bool) error {
	repo := data.NewCatalogRepo(db)
	return withTakeawayTx(ctx, db, func(tx *sql.Tx) (bool, error) {
		rate, saved, err := repo.TaxCodeRatesTx(ctx, tx, id)
		if err != nil {
			return false, err
		}
		sw, err := loadTakeawaySwitchTx(ctx, tx, db)
		if err != nil {
			return false, err
		}
		charged := sw.Charged(id, rate)
		if !sw.Active || effectiveRate(rate, saved) != shownSaved || effectiveRate(rate, charged) != shownCharged {
			return false, errTakeawayMoved
		}
		if useSaved {
			if saved != nil && *saved <= 0 {
				return false, errTakeawayZero
			}
			return chargeTakeawayTx(ctx, tx, db, actor, id, saved)
		}
		save := data.TaxCodeSave{ID: id, TakeawayBP: charged, ClearTakeaway: charged == nil}
		_, err = repo.SaveTaxCodeTx(ctx, tx, save, refused)
		return false, err
	})
}

func effectiveRate(rateBP int, takeawayBP *int) int {
	if takeawayBP == nil {
		return rateBP
	}
	return *takeawayBP
}

// takeawaySwitchOrNone is loadTakeawaySwitch for a screen: a read error logs
// and shows no charged rates.
func takeawaySwitchOrNone(ctx context.Context, db *sql.DB) takeawaySwitch {
	sw, err := loadTakeawaySwitch(ctx, db)
	if err != nil {
		log.Printf("[tax] read the charged takeaway rates: %v", err)
		return takeawaySwitch{}
	}
	return sw
}
