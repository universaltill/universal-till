package pages

import (
	"context"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// A change of the end-of-day schedule from my. (ut-docs#8963).
//
// The scheduler closes as soon as the clock is past the closing time and today
// has no close yet. That is right for a till that was off at closing time, but
// a schedule change made from my. at three in the afternoon to a time that has
// already passed would close the running day at once and split it in two.
// eodCarryFor decides, at the moment of the change, what happens to TODAY's
// close; the new schedule applies from the next day on. The local form keeps
// its own rule (the operator stands at the till) and clears the carry.

// keyEODCarry holds "YYYY-MM-DD HH:MM" (close today at this time, not at the
// new one) or "YYYY-MM-DD skip" (no automatic close today). It is read only on
// its own day. Per till like every reports.eod_ key; "_state" keeps it out of
// the setting history: it is bookkeeping, not a choice.
const keyEODCarry = "reports.eod_carry_state"

const eodCarrySkip = "skip"

type eodSchedule struct {
	on   bool
	time string // "HH:MM", "" = none
}

// eodTimeToday is the closing time in force on now's day: the carried one, ""
// when today is skipped, else the schedule's own.
func eodTimeToday(now time.Time, hhmm, carry string) string {
	day, at, ok := strings.Cut(strings.TrimSpace(carry), " ")
	if !ok || day != now.Format("2006-01-02") {
		return hhmm
	}
	if at == eodCarrySkip {
		return ""
	}
	if !eodTimeRe.MatchString(at) {
		return hhmm
	}
	return at
}

// eodCarryFor returns the carry a change from old (with oldCarry) to next
// needs; "" when the new schedule can simply apply. done: today has a close.
func eodCarryFor(now time.Time, old eodSchedule, oldCarry string, next eodSchedule, businessDayStart string, done bool) string {
	hm := now.Format("15:04")
	if !next.on || done || !eodTimeRe.MatchString(next.time) || hm < next.time {
		return "" // off, already closed, or the new time is still to come today
	}
	day := now.Format("2006-01-02")
	pending := ""
	if old.on {
		pending = eodTimeToday(now, old.time, oldCarry)
	}
	if !eodTimeRe.MatchString(pending) {
		return day + " " + eodCarrySkip // nothing was due today: start tomorrow
	}
	if hm >= pending {
		return "" // the old close is overdue and runs on the next tick anyway
	}
	// Today's close is still to come. Keep it, unless the new time's next run
	// (tomorrow) belongs to the same trading day: 23:00 moved to 02:00 with a
	// day that starts at 05:00 means one close at 02:00, not two.
	if eodTimeRe.MatchString(businessDayStart) && next.time < businessDayStart && pending >= businessDayStart {
		return day + " " + eodCarrySkip
	}
	return day + " " + pending
}

// carryEODChange stores the carry for a change of key (reports.eod_time or
// reports.eod_enabled) to value and returns a function that puts the old carry
// back when the change itself is not written. The carry is stored BEFORE the
// change, so a scheduler tick between the two never sees the new time alone.
func carryEODChange(ctx context.Context, d *common.Deps, key, value string) (undo func(), err error) {
	get := func(k string) string {
		v, _, _ := d.Settings.Get(ctx, k)
		return strings.TrimSpace(v)
	}
	old := eodSchedule{on: get(keyEODEnabled) == "true", time: get(keyEODTime)}
	next := old
	switch key {
	case keyEODEnabled:
		next.on = value == "true"
	case keyEODTime:
		next.time = value
	}
	if next == old {
		return func() {}, nil
	}
	now := time.Now()
	latest, err := data.NewPOSRepo(d.Db).LatestArchivedAt(ctx, "eod")
	if err != nil {
		return nil, err // without it a close could run twice: change nothing
	}
	before := get(keyEODCarry)
	carry := eodCarryFor(now, old, before, next, get(keyReportsBusinessDayStart), eodDoneToday(latest, now))
	if carry == before {
		return func() {}, nil
	}
	// settings-write:allow per-till bookkeeping of this till's own schedule, written by a cloud change already checked by cloudSetTillSettingCond
	if err := d.Settings.Set(ctx, keyEODCarry, carry); err != nil {
		return nil, err
	}
	return func() {
		// settings-write:allow puts this till's own bookkeeping back after a refused change
		_ = d.Settings.Set(ctx, keyEODCarry, before)
	}, nil
}
