package data

import (
	"context"
	"errors"
	"testing"
)

// ut-docs#6577: a payment.<key>.status answer settles only a leg nobody has
// started to pay back. After a reversal "approved" does not say whether the
// money already went back, so settling it again could refund it twice.
func TestStatusAnswer_SettlesOnlyALegThatWasNeverReversed(t *testing.T) {
	type step struct{ state, reason string }
	for _, c := range []struct {
		name  string
		id    string
		chain []step
		can   bool
	}{
		{"open", "leg", []step{{LegAsked, ""}}, true},
		{"unknown", "leg", []step{{LegAsked, ""}, {LegUnknown, ""}}, true},
		{"warned by a restart", "leg", []step{{LegAsked, ""}, {LegWarned, LegReasonRestart}}, true},
		{"warned when the sale was cleared", "leg", []step{{LegAsked, ""}, {LegUnknown, ""}, {LegWarned, LegReasonSaleAbandoned}}, true},
		{"being paid back", "leg", []step{{LegAsked, ""}, {LegCaptured, ""}, {LegReversing, ""}}, false},
		{"paid back, unclear, then warned by a restart", "leg", []step{{LegAsked, ""}, {LegCaptured, ""}, {LegReversing, ""}, {LegWarned, LegReasonRestart}}, false},
		{"paying back failed", "leg", []step{{LegAsked, ""}, {LegCaptured, ""}, {LegReversing, ""}, {LegReverseFailed, LegReasonReversalFailed}}, false},
		{"paid", "leg", []step{{LegAsked, ""}, {LegCaptured, ""}}, false},
		{"a refund", LegRefundKeyPrefix + "leg", []step{{LegAsked, ""}, {LegWarned, LegReasonRestart}}, false},
		{"nobody knows it", "leg", nil, false},
	} {
		for _, answer := range []string{LegCaptured, LegDeclined} {
			db := newLegJournalDB(t)
			r := NewPaymentLegJournalRepo(db)
			ctx := context.Background()
			for _, s := range c.chain {
				e := legEntry(c.id, s.state)
				e.Reason = s.reason
				if err := r.Append(ctx, e); err != nil {
					t.Fatalf("%s: %s: %v", c.name, s.state, err)
				}
			}
			if can, err := r.StatusCheckable(ctx, c.id); err != nil || can != c.can {
				t.Errorf("%s: may be asked about = %v %v, want %v", c.name, can, err, c.can)
			}
			from, _, err := r.Latest(ctx, c.id)
			if err != nil {
				t.Fatal(err)
			}
			from.RequestID = c.id
			before := legRows(t, db, c.id)
			err = r.SettleByStatus(ctx, from, legEntry(c.id, answer))
			got, _, _ := r.Latest(ctx, c.id)
			switch {
			case c.can && (err != nil || got.State != answer || got.Reason != LegReasonStatusChecked):
				t.Errorf("%s: %s: %v, now %s (%s)", c.name, answer, err, got.State, got.Reason)
			case !c.can && (!errors.Is(err, ErrLegJournalTransition) || legRows(t, db, c.id) != before):
				t.Errorf("%s: %s: %v and %d rows, want a refusal and still %d", c.name, answer, err, legRows(t, db, c.id), before)
			}
		}
	}
}

// Another tap moved the leg after it was read: the old answer writes nothing.
func TestStatusAnswer_RefusedWhenTheLegChanged(t *testing.T) {
	db := newLegJournalDB(t)
	r := NewPaymentLegJournalRepo(db)
	ctx := context.Background()
	seedLegChain(t, r, "leg", LegAsked)
	from, _, _ := r.Latest(ctx, "leg")
	seedLegChain(t, r, "leg", LegUnknown)
	if err := r.SettleByStatus(ctx, from, legEntry("leg", LegCaptured)); !errors.Is(err, ErrLegJournalTransition) || legRows(t, db, "leg") != 2 {
		t.Fatalf("%v, %d rows; want a refusal and 2", err, legRows(t, db, "leg"))
	}
}
