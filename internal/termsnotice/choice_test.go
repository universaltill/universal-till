package termsnotice

import (
	"testing"
	"time"
)

func TestTheChoiceIsRecordedReportedAndAnswered(t *testing.T) {
	n := Notice{ID: AcceptVersion, Version: AcceptVersion, Kind: KindAcceptance, AcceptRequired: true, DPAVersion: "dpa-v9.9"}
	now := time.Date(2025, 3, 2, 9, 0, 0, 0, time.UTC)
	if _, ok := Decline(State{}, n, now, "m1", "manager", "h2"); ok {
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
	st, ok := Decline(st, n, now, "m1", "manager", "h2")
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
	if _, ok := MayNotDecide(State{}, n, now, "manager", "h2"); ok {
		t.Fatal("recorded without the page")
	}
	st, _ := Shown(State{}, n, ShownInput{Now: now})
	st, _ = ChoiceShown(st, n, now, "h")
	st = MarkReported(st, PendingReports(st)[0])
	st, ok := MayNotDecide(st, n, now, "manager", "h2")
	if !ok || Settled(n, st[n.ID]) || ChoiceLastDay(n, st[n.ID], now) != "2025-04-01" {
		t.Fatalf("record = %+v", st[n.ID])
	}
	if _, again := MayNotDecide(st, n, now.Add(time.Hour), "manager", "h2"); again {
		t.Error("the first press stays")
	}
	r := PendingReports(st)
	if len(r) != 1 || r[0].UndecidedAt != "2025-03-02T09:00:00Z" || r[0].DeclinedAt != "" {
		t.Fatalf("report = %+v", r)
	}
	if st = MarkReported(st, r[0]); len(PendingReports(st)) != 0 {
		t.Error("sent twice")
	}
	if st, _ = Decline(st, n, now, "m1", "manager", "h2"); len(PendingReports(st)) != 1 || PendingReports(st)[0].Key() == r[0].Key() {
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

// Shops saw the page of 0.50.x first: the record names the text that was answered.
func TestTheRecordNamesTheTextThatWasAnswered(t *testing.T) {
	n := Notice{ID: AcceptVersion, Version: AcceptVersion, Kind: KindAcceptance, AcceptRequired: true}
	now := time.Date(2025, 3, 2, 9, 0, 0, 0, time.UTC)
	shown, _ := Shown(State{}, n, ShownInput{Now: now})
	shown, _ = ChoiceShown(shown, n, now, "old")
	shown = MarkReported(shown, PendingReports(shown)[0])
	later := now.Add(48 * time.Hour)
	for what, answer := range map[string]func(State) (State, bool){
		"undecided": func(st State) (State, bool) { return MayNotDecide(st, n, later, "manager", "new") },
		"without":   func(st State) (State, bool) { return Decline(st, n, later, "m1", "manager", "new") },
		"accept": func(st State) (State, bool) {
			return Accept(st, n, AcceptInput{Now: later, TextSHA256: "new"})
		},
	} {
		st, _ := answer(shown.with("other", Entry{}))
		if e := st[n.ID]; e.ChoiceSHA256 != "new" || e.ChoiceShownAt != "2025-03-02T09:00:00Z" {
			t.Errorf("%s: %+v", what, e)
		}
		if what == "accept" {
			if a := PendingAcceptances(st); len(a) != 1 || a[0].TextSHA256 != "new" {
				t.Errorf("the acceptance names %+v", a)
			}
		} else if r := PendingReports(st); len(r) != 1 || r[0].ChoiceSHA256 != "new" {
			t.Errorf("%s: the report names %+v", what, r)
		}
	}
	// A report about the first text that is on its way confirms nothing about the second.
	r := PendingReports(State{n.ID: {Version: n.Version, ShownAt: "x", ChoiceShownAt: "x", ChoiceSHA256: "old"}})[0]
	st := MarkReported(State{n.ID: {Version: n.Version, ShownAt: "x", ChoiceShownAt: "x", ChoiceSHA256: "new"}}, r)
	if st[n.ID].ChoiceSent {
		t.Error("the answered text counts as sent")
	}
}
