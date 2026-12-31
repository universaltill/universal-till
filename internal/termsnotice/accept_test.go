package termsnotice

// ADR-0289 amendment 2026-12-31: a shop with no acceptance on record is asked
// to accept, through the same pull, page and cadence as a change notice.

import (
	"strings"
	"testing"
	"time"
)

func ask(t *testing.T) Notice {
	t.Helper()
	n := good()
	n.ID, n.Version, n.Document, n.Kind = AcceptVersion, AcceptVersion, DocMerchantTerms, KindAcceptance
	n.URL = "https://universaltill.com/en-gb/legal/merchant-terms/"
	n.AcceptRequired, n.DPAVersion, n.DPAURL = true, "dpa-v9.9", "https://universaltill.com/en-gb/legal/dpa/"
	c, err := Clean(n)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCleanKeepsTheAskOnlyWhenThisBuildCanTakeIt(t *testing.T) {
	if n := ask(t); !n.AcceptRequired || n.DPAVersion != "dpa-v9.9" || n.DPAURL == "" {
		t.Fatalf("a good ask = %+v", n)
	}
	for name, change := range map[string]func(*Notice){
		"terms this build does not know": func(n *Notice) { n.ID, n.Version = "merchant-terms-v9.9", "merchant-terms-v9.9" },
		"no agreement link":              func(n *Notice) { n.DPAURL = "" },
		"a foreign agreement link":       func(n *Notice) { n.DPAURL = "https://evil.example/legal/dpa/" },
		"no agreement version":           func(n *Notice) { n.DPAVersion = "" },
		"a plain notice":                 func(n *Notice) { n.Kind = KindNotice },
	} {
		n := ask(t)
		change(&n)
		got, err := Clean(n)
		if err != nil {
			t.Errorf("%s: dropped (%v); want its text shown instead", name, err)
		}
		if got.AcceptRequired {
			t.Errorf("%s: still asks", name)
		}
	}
}

// "I have read this", pressed before the till was updated, is no acceptance.
func TestReadingDoesNotSettleAnAsk(t *testing.T) {
	n, now := ask(t), at("2025-03-02T09:00:00Z")
	st := shownAt(State{}, n, now, false)
	st, _ = MarkRead(st, n, ReadInput{Now: now, By: "m1"})
	n.ReadAt = "2025-03-02T09:00:00Z"
	if len(Open([]Notice{n}, st)) != 1 {
		t.Fatal("a read ask is no longer open; only an acceptance settles it")
	}
	if !Due([]Notice{n}, st, now, Flags{Manager: true}).Prompt {
		t.Error("the ask must open for a manager")
	}
	for name, f := range map[string]Flags{"cashier": {}, "busy": {Manager: true, Busy: true}, "demo": {Manager: true, Demo: true}} {
		if Due([]Notice{n}, st, now, f).Prompt {
			t.Errorf("%s: the ask opened", name)
		}
	}
}

func TestAcceptRecordsOnceAndWaitsForTheCloud(t *testing.T) {
	n, now := ask(t), at("2025-03-02T09:00:00Z")
	in := AcceptInput{Now: now, By: "m1", Role: "manager", Locale: "de", AppVersion: "9.9.9"}
	if _, ok := Accept(State{}, n, in); ok {
		t.Fatal("accepted on a page that was never shown")
	}
	st, ok := Accept(shownAt(State{}, n, now, false), n, in)
	e := st[n.ID]
	if !ok || e.AcceptedAt != "2025-03-02T09:00:00Z" || e.AcceptedBy != "m1" || e.AcceptedRole != "manager" || e.AcceptedLocale != "de" || e.AcceptedDPA != "dpa-v9.9" {
		t.Fatalf("record = %+v (%v)", e, ok)
	}
	if len(Open([]Notice{n}, st)) != 0 {
		t.Error("an accepted ask is still open")
	}
	in.By = "m2"
	if again, ok := Accept(st, n, in); ok || again[n.ID].AcceptedBy != "m1" {
		t.Error("a second press replaced the first acceptance")
	}
	p := PendingAcceptances(st)
	if len(p) != 1 || p[0].Version != AcceptVersion || p[0].DPAVersion != "dpa-v9.9" || p[0].Locale != "de" || p[0].AppVersion != "9.9.9" {
		t.Fatalf("pending = %+v", p)
	}
	if done := MarkAccepted(st, p[0]); len(PendingAcceptances(done)) != 0 || len(Open([]Notice{n}, done)) != 0 {
		t.Error("a confirmed acceptance is pending or open")
	}
	// The cloud has a newer agreement: this acceptance is void, ask again.
	void := VoidAcceptance(st, p[0])
	if len(PendingAcceptances(void)) != 0 || len(Open([]Notice{n}, void)) != 1 || void[n.ID].ShownAt == "" {
		t.Errorf("after a refusal: %+v; want the question back and the showing kept", void[n.ID])
	}
}

func TestAPlainNoticeCannotBeAccepted(t *testing.T) {
	n, now := good(), at("2025-03-02T09:00:00Z")
	if _, ok := Accept(shownAt(State{}, n, now, false), n, AcceptInput{Now: now}); ok {
		t.Error("a change notice was accepted")
	}
}

// The till shows its own page, not the cloud's text: it must not claim that
// text was shown.
func TestShowingAnAskStoresNoHashOfATextThatWasNotShown(t *testing.T) {
	n := ask(t)
	st, first := Shown(State{}, n, ShownInput{Now: time.Now(), Locale: "de"})
	if !first || st[n.ID].TextSHA256 != "" || !strings.HasPrefix(st[n.ID].ShownLocale, "de") {
		t.Errorf("record = %+v", st[n.ID])
	}
}

// The cloud confirmed the acceptance and later asks again: it has no valid
// record, so the shop is asked again. An acceptance still on its way is not.
func TestAskedAgainVoidsOnlyAConfirmedAcceptance(t *testing.T) {
	n, now := ask(t), at("2025-03-02T09:00:00Z")
	st, _ := Accept(shownAt(State{}, n, now, false), n, AcceptInput{Now: now, By: "m1"})
	if _, changed := AskedAgain(st, []Notice{n}); changed {
		t.Error("an unsent acceptance was dropped")
	}
	st = MarkAccepted(st, PendingAcceptances(st)[0])
	if again, changed := AskedAgain(st, []Notice{n}); !changed || len(Open([]Notice{n}, again)) != 1 {
		t.Error("the question did not come back")
	}
}
