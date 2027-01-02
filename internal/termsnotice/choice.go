package termsnotice

// The forced choice (ADR-0289, legal read of 2026-12-31 part 2): a shop that
// uses the cloud service without an acceptance chooses, on the opening page of
// its till, between accepting and using the till without the cloud. Nothing here
// touches a sale.

import "time"

const (
	PathChoice    = "/terms-sign"
	AuditDeclined = "terms_declined"
	// AuditUndecided: "I may not decide this" was pressed.
	AuditUndecided = "terms_undecided"
)

// ChoiceShown records the first showing of that page to a manager. hash is
// the hash of its English text.
func ChoiceShown(st State, n Notice, now time.Time, hash string) (State, bool) {
	e := st[n.ID]
	if !n.AcceptRequired || e.ChoiceShownAt != "" {
		return st, false
	}
	e.ChoiceShownAt, e.ChoiceSHA256 = stamp(now), hash
	return st.with(n.ID, e), true
}

// ChoiceLastDay is the day the page names. The cloud's day wins: it counts from
// its own receive time and is never earlier than what this till showed.
func ChoiceLastDay(n Notice, e Entry, now time.Time) string {
	switch {
	case n.ChoiceDay != "":
		return n.ChoiceDay
	case e.ChoiceDay != "":
		return e.ChoiceDay
	case e.ChoiceShownAt != "":
		return LastDay(parse(e.ChoiceShownAt))
	}
	return LastDay(now)
}

// Decline records the answer "Use the till without the cloud". The first
// answer stays; an acceptance can follow it. hash is the text it was given to:
// the record names that one, not the text of the first showing.
func Decline(st State, n Notice, now time.Time, by, role, hash string) (State, bool) {
	e := st[n.ID]
	if !n.AcceptRequired || e.ChoiceShownAt == "" || Settled(n, e) {
		return st, false
	}
	e.DeclinedAt, e.DeclinedBy, e.DeclinedRole, e.DeclinedSent = stamp(now), by, role, false
	e.ChoiceSHA256 = hash
	return st.with(n.ID, e), true
}

// MayNotDecide records that a manager who saw the page may not decide for the
// business. It answers nothing and moves no day; the first press stays. hash as
// in Decline.
func MayNotDecide(st State, n Notice, now time.Time, role, hash string) (State, bool) {
	e := st[n.ID]
	if !n.AcceptRequired || e.ChoiceShownAt == "" || e.UndecidedAt != "" || Settled(n, e) {
		return st, false
	}
	e.UndecidedAt, e.UndecidedRole, e.ChoiceSHA256 = stamp(now), role, hash
	return st.with(n.ID, e), true
}

// WithChoiceDay stores the day the cloud answered to the report.
func WithChoiceDay(st State, id, day string) State {
	e, ok := st[id]
	if _, err := time.Parse("2006-01-02", day); err != nil || !ok {
		return st
	}
	e.ChoiceDay = day
	return st.with(id, e)
}
