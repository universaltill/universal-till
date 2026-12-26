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

// takeawaySwitch is what the installed rate switch charges.
type takeawaySwitch struct {
	// Active: a plugin that switches rates is installed and on.
	Active  bool
	charged map[string]int
}

func loadTakeawaySwitch(ctx context.Context, db *sql.DB) (takeawaySwitch, error) {
	owner, active, found, err := takeawayRateOwner(ctx, db)
	if err != nil || !found || !active {
		return takeawaySwitch{}, err
	}
	m, err := data.NewPluginRepo(db).JSONMapSetting(ctx, owner, takeawayOverrides)
	if err != nil {
		return takeawaySwitch{}, err
	}
	return takeawaySwitch{Active: true, charged: m}, nil
}

// Charged is the takeaway rate really charged for a code, nil = the dine-in
// rate.
func (s takeawaySwitch) Charged(id string, rateBP int) *int {
	bp, ok := s.charged[id]
	if !s.Active || !ok || bp <= 0 || bp == rateBP {
		return nil
	}
	return &bp
}

// Differs reports whether the saved takeaway rate is not the charged one.
func (s takeawaySwitch) Differs(id string, rateBP int, saved *int) bool {
	if !s.Active {
		return false
	}
	return !sameRate(s.Charged(id, rateBP), saved)
}

func sameRate(a, b *int) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// moveTakeawayTx sets the charged takeaway rate of one code (nil = the
// dine-in rate) when allowed agrees with the entry it has now, and writes the
// audit record. The caller calls takeawayChargeChanged after its commit when
// it answers true. No rate switch installed: nothing to move; the switch
// takes the saved rates when it is installed.
func moveTakeawayTx(ctx context.Context, tx *sql.Tx, db *sql.DB, actor, id string, to *int, allowed func(now *int) bool) (bool, error) {
	repo := data.NewPluginRepo(db)
	owner, _, found, err := repo.HookOwnerAnyStateTx(ctx, tx, taxRateAskEvent)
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
		if sameRate(from, to) || !allowed(from) {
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

// chargeTakeawayTx: a person chose this rate.
func chargeTakeawayTx(ctx context.Context, tx *sql.Tx, db *sql.DB, actor, id string, to *int) (bool, error) {
	return moveTakeawayTx(ctx, tx, db, actor, id, to, func(*int) bool { return true })
}

// followTakeawayTx: the code's saved rate moved from `from` to `to`. The
// charged rate follows only if it was `from`.
func followTakeawayTx(ctx context.Context, tx *sql.Tx, db *sql.DB, actor, id string, from, to *int) (bool, error) {
	if sameRate(from, to) {
		return false, nil
	}
	return moveTakeawayTx(ctx, tx, db, actor, id, to, func(now *int) bool { return sameRate(now, from) })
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
	_, _, found, err := data.NewPluginRepo(db).HookOwnerAnyStateTx(ctx, tx, taxRateAskEvent)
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
// saves. An update that leaves the takeaway rate as it was (a rename, the
// on/off button) never moves the charged rate.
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
		_, was, err := repo.TaxCodeRatesTx(ctx, tx, id)
		if err != nil {
			return false, err
		}
		moves := !sameRate(was, takeawayBP)
		if moves {
			if err := refuseZeroTakeawayTx(ctx, tx, db, takeawayBP); err != nil {
				return false, err
			}
		}
		if err := repo.UpdateTaxCodeTx(ctx, tx, id, name, rateBP, takeawayBP, active); err != nil || !moves {
			return false, err
		}
		return chargeTakeawayTx(ctx, tx, db, actor, id, takeawayBP)
	})
}

// settleTakeaway ends a difference between the saved and the charged
// takeaway rate: useSaved charges the saved rate, else the code takes the
// rate that is charged and nothing a customer pays changes.
func settleTakeaway(ctx context.Context, db *sql.DB, actor, id string, useSaved bool, refused func(rateBP int, takeawayBP *int) bool) error {
	repo := data.NewCatalogRepo(db)
	sw, err := loadTakeawaySwitch(ctx, db)
	if err != nil {
		return err
	}
	return withTakeawayTx(ctx, db, func(tx *sql.Tx) (bool, error) {
		rate, saved, err := repo.TaxCodeRatesTx(ctx, tx, id)
		if err != nil || !sw.Active {
			return false, err
		}
		if useSaved {
			if saved != nil && *saved <= 0 {
				return false, errTakeawayZero
			}
			return chargeTakeawayTx(ctx, tx, db, actor, id, saved)
		}
		save := data.TaxCodeSave{ID: id, TakeawayBP: sw.Charged(id, rate)}
		save.ClearTakeaway = save.TakeawayBP == nil
		_, err = repo.SaveTaxCodeTx(ctx, tx, save, refused)
		return false, err
	})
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
