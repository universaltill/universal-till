package termsnotice

import (
	"testing"
	"time"
)

func TestTheChoiceIsRecordedReportedAndAnswered(t *testing.T) {
	n := Notice{ID: AcceptVersion, Version: AcceptVersion, Kind: KindAcceptance, AcceptRequired: true, DPAVersion: "dpa-v9.9"}
	now := time.Date(2025, 3, 2, 9, 0, 0, 0, time.UTC)
	if _, ok := Decline(State{}, n, now, "m1", "manager"); ok {
		t.Fatal("an answer without the page")
	}
	if _, ok := ChoiceShown(State{}, Notice{ID: "x"}, now, "h"); ok {
		t.Error("a change notice has no choice")
	}
	st, _ := Shown(State{}, n, ShownInput{Now: now})
	st, first := ChoiceShown(st, n, now, "h")
	if _, again := ChoiceShown(st, n, now.Add(time.Hour), "h"); !first || again {
		t.Error("the first showing stays")
	}
	if got := ChoiceLastDay(n, st[n.ID], now.AddDate(0, 0, 9)); got != "2025-04-01" {
		t.Errorf("day = %q", got)
	}
	r := PendingReports(st)
	if len(r) != 1 || !r[0].Choice || r[0].ChoiceSHA256 != "h" || r[0].DeclinedAt != "" {
		t.Fatalf("report = %+v", r)
	}
	st, ok := Decline(st, n, now, "m1", "manager")
	if !ok || !Settled(n, st[n.ID]) {
		t.Fatal("not settled by the answer")
	}
	st = WithChoiceDay(MarkReported(st, r[0]), n.ID, "2025-04-03") // the answer to the showing
	if got := ChoiceLastDay(n, st[n.ID], now); got != "2025-04-03" {
		t.Errorf("the cloud's day = %q", got)
	}
	r = PendingReports(st)
	if len(r) != 1 || r[0].DeclinedAt != "2025-03-02T09:00:00Z" {
		t.Fatalf("the answer waits for the cloud: %+v", r)
	}
	if again, changed := AskedAgain(st, []Notice{n}); changed || again[n.ID].DeclinedAt == "" {
		t.Error("an unsent answer was dropped")
	}
	st = MarkReported(st, r[0])
	if len(PendingReports(st)) != 0 {
		t.Error("sent twice")
	}
	// The answer can be changed: accepted later, it is an acceptance.
	acc, ok := Accept(st, n, AcceptInput{Now: now, By: "m1", InSettings: true})
	if !ok || len(PendingAcceptances(acc)) != 1 {
		t.Error("cannot accept after the other answer")
	}
	// The cloud asks although it had the answer: ask again.
	if st, changed := AskedAgain(st, []Notice{n}); !changed || Settled(n, st[n.ID]) {
		t.Error("not asked again")
	}
}

func TestAPersonWhoMayNotDecideIsReportedAndSettlesNothing(t *testing.T) {
	n := Notice{ID: AcceptVersion, Version: AcceptVersion, Kind: KindAcceptance, AcceptRequired: true}
	now := time.Date(2025, 3, 2, 9, 0, 0, 0, time.UTC)
	if _, ok := MayNotDecide(State{}, n, now, "manager"); ok {
		t.Fatal("recorded without the page")
	}
	st, _ := Shown(State{}, n, ShownInput{Now: now})
	st, _ = ChoiceShown(st, n, now, "h")
	st = MarkReported(st, PendingReports(st)[0])
	st, ok := MayNotDecide(st, n, now, "manager")
	if !ok || Settled(n, st[n.ID]) || ChoiceLastDay(n, st[n.ID], now) != "2025-04-01" {
		t.Fatalf("record = %+v", st[n.ID])
	}
	if _, again := MayNotDecide(st, n, now.Add(time.Hour), "manager"); again {
		t.Error("the first press stays")
	}
	r := PendingReports(st)
	if len(r) != 1 || r[0].UndecidedAt != "2025-03-02T09:00:00Z" || r[0].DeclinedAt != "" {
		t.Fatalf("report = %+v", r)
	}
	if st = MarkReported(st, r[0]); len(PendingReports(st)) != 0 {
		t.Error("sent twice")
	}
	if st, _ = Decline(st, n, now, "m1", "manager"); len(PendingReports(st)) != 1 || PendingReports(st)[0].Key() == r[0].Key() {
		t.Error("the answer after it is not its own report")
	}
}

func TestOnlyAnAskCanBeLocked(t *testing.T) {
	n := ask(t)
	n.Locked, n.StopOn = true, true
	if got, err := Clean(n); err != nil || !got.Locked || !got.StopOn {
		t.Errorf("the ask lost the lock: %+v, %v", got.Locked, err)
	}
	n.AcceptRequired = false
	if got, err := Clean(n); err != nil || got.Locked || got.StopOn {
		t.Errorf("a change notice is locked: %v, %v", got.Locked, err)
	}
}
