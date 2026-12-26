package termsnotice

import (
	"errors"
	"go/parser"
	"go/token"
	"strings"
	"sync"
	"testing"
	"time"
)

func good() Notice {
	return Notice{
		ID: "dpa-v9.9", Document: DocDPA, Version: "dpa-v9.9", Kind: KindNotice, EffectiveDate: "2025-03-01",
		URL:   "https://universaltill.com/en-gb/legal/dpa/",
		Texts: map[string]Text{FallbackLang: {Title: "New version", Body: "It applies from {applies_from}.\n\n- one\n- two\n\nUntil {last_day}: {url}"}},
	}
}

// The cloud is never trusted: everything it sends is checked again here.
func TestCleanRefusesWhatTheTillMustNotShow(t *testing.T) {
	if _, err := Clean(good()); err != nil {
		t.Fatalf("a good notice was refused: %v", err)
	}
	for name, change := range map[string]func(*Notice){
		"a link to another site": func(n *Notice) { n.URL = "https://universaltill.com.example.org/legal/dpa/" },
		"a plain http link":      func(n *Notice) { n.URL = "http://universaltill.com/en-gb/legal/dpa/" },
		"a link outside /legal/": func(n *Notice) { n.URL = "https://universaltill.com/en-gb/pricing/" },
		"no english text":        func(n *Notice) { n.Texts = map[string]Text{"de-de": {Title: "T", Body: "B"}} },
		"a body over the limit":  func(n *Notice) { n.Texts[FallbackLang] = Text{Title: "T", Body: strings.Repeat("x", MaxBody+1)} },
		"an unknown kind":        func(n *Notice) { n.Kind = "block" },
		"an unknown document":    func(n *Notice) { n.Document = "privacy" },
		"acceptance of the dpa":  func(n *Notice) { n.Kind = KindAcceptance },
		"a date that is no date": func(n *Notice) { n.EffectiveDate = "soon" },
		"an id with odd letters": func(n *Notice) { n.ID = "dpa v1<script>" },
		"an unknown token":       func(n *Notice) { n.Texts[FallbackLang] = Text{Title: "T", Body: "{shop_name}"} },
		"a control character":    func(n *Notice) { n.Texts[FallbackLang] = Text{Title: "T", Body: "a\x1bb"} },
	} {
		n := good()
		n.Texts = map[string]Text{FallbackLang: n.Texts[FallbackLang]}
		change(&n)
		if _, err := Clean(n); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A broken extra language is dropped, the notice stays.
	n := good()
	n.Texts["de-de"] = Text{Title: "", Body: ""}
	c, err := Clean(n)
	if err != nil || len(c.Texts) != 1 {
		t.Errorf("a broken extra language must only drop that language: %v, %v", c.Texts, err)
	}
}

func TestPickTextFallsBackToEnglish(t *testing.T) {
	n := good()
	n.Texts["de-de"] = Text{Title: "Neue Version", Body: "B"}
	for in, want := range map[string]string{"de": "Neue Version", "de-AT": "Neue Version", "tr": "New version", "": "New version"} {
		if _, got := PickText(n, in); got.Title != want {
			t.Errorf("PickText(%q) = %q, want %q", in, got.Title, want)
		}
	}
}

func TestFillPutsTheShopsOwnDatesIntoTheText(t *testing.T) {
	got := Fill("From {applies_from} until {last_day}: {url} {other}", "1 March 2025", "31 March 2025", "https://x")
	if got != "From 1 March 2025 until 31 March 2025: https://x {other}" {
		t.Errorf("Fill = %q", got)
	}
}

func TestBlocksSplitsParagraphsAndLists(t *testing.T) {
	b := Blocks("First line.\n\n- one\n- two\n\nLast.")
	if len(b) != 3 || b[0].Text != "First line." || len(b[1].Items) != 2 || b[1].Items[1] != "two" || b[2].Text != "Last." {
		t.Errorf("Blocks = %+v", b)
	}
}

// The 30 days run from the day this shop was told, as a UK date.
func TestLastDayIsThirtyDaysAfterTheShopWasTold(t *testing.T) {
	if got := LastDay(time.Date(2025, 1, 10, 12, 0, 0, 0, time.UTC)); got != "2025-02-09" {
		t.Errorf("LastDay = %q, want 2025-02-09", got)
	}
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestDueNeverPromptsACashierOrDuringASale(t *testing.T) {
	ns := []Notice{good()}
	now := at("2025-03-02T09:00:00Z")
	if d := Due(ns, State{}, now, Flags{Manager: false}); d.Prompt || !d.Line || d.Chip {
		t.Errorf("a cashier sees only the small line: %+v", d)
	}
	if d := Due(ns, State{}, now, Flags{Manager: true, Busy: true}); d.Prompt || !d.Chip {
		t.Errorf("an open basket or tender: no page, the quiet item only: %+v", d)
	}
	if d := Due(ns, State{}, now, Flags{Manager: true, Demo: true}); d.Prompt || d.Chip || d.Line {
		t.Errorf("the demo shows nothing: %+v", d)
	}
	if d := Due(ns, State{}, now, Flags{Manager: true}); !d.Prompt || d.NoticeID != "dpa-v9.9" {
		t.Errorf("a manager who is not selling is shown the page: %+v", d)
	}
	if d := Due(nil, State{}, now, Flags{Manager: true}); d.Prompt || d.Chip || d.Line {
		t.Errorf("no notice, nothing shown: %+v", d)
	}
}

func TestDuePromptsOncePerDayAndStopsAfterThreeLaters(t *testing.T) {
	ns := []Notice{good()}
	now := at("2025-03-02T09:00:00Z")
	st := shownAt(State{}, ns[0], now, true)
	if e := st["dpa-v9.9"]; e.ShownAt != "2025-03-02T09:00:00Z" || e.Version != "dpa-v9.9" {
		t.Fatalf("Shown did not record the first showing: %+v", e)
	}
	if d := Due(ns, st, now.Add(2*time.Hour), Flags{Manager: true}); d.Prompt || !d.Chip {
		t.Errorf("the same day: no second page: %+v", d)
	}
	next := now.Add(24 * time.Hour)
	if d := Due(ns, st, next, Flags{Manager: true}); !d.Prompt {
		t.Errorf("the next day the page comes again: %+v", d)
	}
	// Showing it again never moves the day the shop was told.
	st = shownAt(st, ns[0], next, true)
	if st["dpa-v9.9"].ShownAt != "2025-03-02T09:00:00Z" {
		t.Errorf("the first shown time must stay: %+v", st["dpa-v9.9"])
	}
	for i := 0; i < 3; i++ {
		st = laterAt(st, ns[0], next)
	}
	if d := Due(ns, st, next.Add(72*time.Hour), Flags{Manager: true}); d.Prompt || !d.Chip {
		t.Errorf("after three times Later only the quiet item stays: %+v", d)
	}
}

func TestMarkReadRecordsWhoWhenWhichVersionOnce(t *testing.T) {
	n := good()
	now := at("2025-03-02T09:00:00Z")
	st, first := MarkRead(shownAt(State{}, n, now, false), n, ReadInput{Now: now, By: "user-7", Role: "manager", Locale: "en", AppVersion: "0.46.0"})
	e := st[n.ID]
	if !first || e.ReadAt != "2025-03-02T09:00:00Z" || e.ReadBy != "user-7" || e.Version != "dpa-v9.9" || e.ShownAt == "" || e.Role != "manager" {
		t.Fatalf("MarkRead = %+v first=%v", e, first)
	}
	st2, again := MarkRead(st, n, ReadInput{Now: now.Add(time.Hour), By: "user-9"})
	if again || st2[n.ID].ReadBy != "user-7" || st2[n.ID].ReadAt != "2025-03-02T09:00:00Z" {
		t.Errorf("a second press keeps the first: %+v again=%v", st2[n.ID], again)
	}
	if d := Due([]Notice{n}, st, now, Flags{Manager: true}); d.Prompt || d.Chip || d.Line {
		t.Errorf("a read notice shows nothing more: %+v", d)
	}
	// The state survives a round trip through the settings store.
	back := ParseState(st.Encode(""), "")
	if back[n.ID] != e {
		t.Errorf("round trip = %+v, want %+v", back[n.ID], e)
	}
}

// Another till of the shop, or the owner on my., already read it: the cloud
// says so and this till stops showing it.
func TestANoticeTheShopAlreadyReadIsNotShownAgain(t *testing.T) {
	n := good()
	n.ToldAt, n.ReadAt = "2025-03-01T08:00:00Z", "2025-03-01T08:05:00Z"
	if d := Due([]Notice{n}, State{}, at("2025-03-02T09:00:00Z"), Flags{Manager: true}); d.Prompt || d.Chip {
		t.Errorf("read elsewhere: %+v", d)
	}
	// And the day told is the shop's, not this till's later showing.
	n.ReadAt = ""
	st := shownAt(State{}, n, at("2025-03-05T09:00:00Z"), true)
	if got := ToldAt(n, st[n.ID]); !got.Equal(at("2025-03-01T08:00:00Z")) {
		t.Errorf("ToldAt = %v, want the shop's first day", got)
	}
}

func TestMergeShowsANoticeOnceWhenBuildAndCloudBothCarryIt(t *testing.T) {
	b := good()
	p := good()
	p.ToldAt = "2025-03-01T08:00:00Z"
	older := good()
	older.ID, older.Version, older.EffectiveDate = "dpa-v9.8", "dpa-v9.8", "2024-06-01"
	got := Merge([]Notice{b}, []Notice{older, p})
	if len(got) != 2 || got[0].ID != "dpa-v9.8" || got[1].ToldAt == "" {
		t.Errorf("Merge = %+v; want oldest first, the cloud's copy for a shared id", got)
	}
}

func TestPendingReportsSendShownThenRead(t *testing.T) {
	n := good()
	now := at("2025-03-02T09:00:00Z")
	st := shownAt(State{}, n, now, true)
	reps := PendingReports(st)
	if len(reps) != 1 || reps[0].NoticeID != n.ID || reps[0].ReadAt != "" {
		t.Fatalf("after showing: %+v", reps)
	}
	st = MarkReported(st, reps[0])
	if len(PendingReports(st)) != 0 {
		t.Error("a reported showing is not sent again")
	}
	st, _ = MarkRead(st, n, ReadInput{Now: now, By: "u", Role: "manager", Locale: "en"})
	reps = PendingReports(st)
	if len(reps) != 1 || reps[0].ReadAt == "" || reps[0].Role != "manager" {
		t.Fatalf("after the press: %+v", reps)
	}
	if st = MarkReported(st, reps[0]); len(PendingReports(st)) != 0 {
		t.Error("a reported press is not sent again")
	}
}

// The first release carries no notice of its own: one joins the build only
// after the legal read of its text.
func TestTheBuildCarriesOnlyNoticesThatPassClean(t *testing.T) {
	for _, n := range Bundled() {
		if _, err := Clean(n); err != nil {
			t.Errorf("bundled notice %q: %v", n.ID, err)
		}
	}
}

// shownAt is a first showing with nothing but a time (the older tests).
func shownAt(st State, n Notice, now time.Time, prompt bool) State {
	out, _ := Shown(st, n, ShownInput{Now: now, Prompt: prompt})
	return out
}

// ---- legal second read, 2026-12-25 ----

// The till and the cloud hash a text the same way (ut-cloud
// terms.NoticeTextHash): title, a NUL byte, body. This vector is pinned in
// both repositories.
func TestTextHashIsTheCloudsHash(t *testing.T) {
	if got := TextHash(Text{Title: "T", Body: "B"}); got != "566d8aaca867189e7231c749040e50e503a3ed71f2d496ce6a35a6fc0cf2b18e" {
		t.Errorf("TextHash = %s", got)
	}
}

// Mechanism 3: what was shown is stored at the FIRST showing, not only at
// the press: who, which role, which language, which release, and a hash of
// the text in that language.
func TestTheFirstShowingRecordsWhatWasShownAndToWhom(t *testing.T) {
	n := good()
	in := ShownInput{Now: at("2025-03-02T09:00:00Z"), By: "u1", Role: "manager", Locale: "en-gb", AppVersion: "0.46.0"}
	st, first := Shown(State{}, n, in)
	e := st[n.ID]
	if !first || e.ShownAt != "2025-03-02T09:00:00Z" || e.ShownBy != "u1" || e.ShownRole != "manager" || e.ShownLocale != "en-gb" ||
		e.ShownAppVersion != "0.46.0" || e.TextSHA256 != TextHash(n.Texts["en-gb"]) || e.FromBuild {
		t.Errorf("first showing = %+v (first %v)", e, first)
	}
	// A second showing, by another person in another release, changes nothing.
	st, first = Shown(st, n, ShownInput{Now: at("2025-03-04T09:00:00Z"), By: "u2", Role: "manager", Locale: "de-de", AppVersion: "0.47.0"})
	if e2 := st[n.ID]; first || e2.ShownBy != "u1" || e2.ShownAt != e.ShownAt || e2.ShownAppVersion != "0.46.0" || e2.TextSHA256 != e.TextSHA256 {
		t.Errorf("second showing = %+v (first %v)", e2, first)
	}
	// A notice only this build carries is marked so: the cloud then accepts
	// the till's own time for it.
	b := good()
	b.Build = true
	st, _ = Shown(State{}, b, in)
	if !st[b.ID].FromBuild {
		t.Error("a build notice's first showing must be marked from_build")
	}
	reps := PendingReports(st)
	if len(reps) != 1 || !reps[0].FromBuild || reps[0].TextSHA256 == "" || reps[0].Role != "manager" || reps[0].Locale != "en-gb" || reps[0].AppVersion != "0.46.0" {
		t.Errorf("the shown report = %+v", reps)
	}
}

// Mechanism 6: a notice in the build is only for a till that accepted the
// Merchant Terms before that version was published (it accepted with an
// older agreement version). The cloud's copy of the same id replaces it.
func TestABuildNoticeIsOnlyForATillThatAcceptedBeforeItWasPublished(t *testing.T) {
	n := good() // published 2025-03-01
	for acceptedAt, want := range map[string]int{
		"":                     0, // never accepted the Merchant Terms: nothing to change
		"not a time":           0,
		"2025-02-27T10:00:00Z": 1,
		"2025-03-01T00:00:00Z": 1, // on the publication day: it may have accepted the old version
		"2025-03-02T00:00:00Z": 0, // after it: it accepted this version
		"2025-06-01T10:00:00Z": 0,
	} {
		got := ForBuild([]Notice{n}, "merchant-terms-v1.0", acceptedAt)
		if len(got) != want || (want == 1 && !got[0].Build) {
			t.Errorf("accepted at %q: %d notices, want %d, marked as the build's", acceptedAt, len(got), want)
		}
	}
	cloud := good()
	cloud.Texts = map[string]Text{FallbackLang: {Title: "The cloud's text", Body: "B"}}
	merged := Merge(ForBuild([]Notice{n}, "merchant-terms-v1.0", "2025-02-27T10:00:00Z"), []Notice{cloud})
	if len(merged) != 1 || merged[0].Build || merged[0].Texts[FallbackLang].Title != "The cloud's text" {
		t.Errorf("Merge = %+v; the cloud's entry of the same id must replace the build's", merged)
	}
}

// Mechanism 2 on the till: the cloud's day is the shop's day. This till's own
// showing is only a provisional day until the cloud has answered.
func TestTheCloudsDayToldWinsOverThisTillsOwnShowing(t *testing.T) {
	n := good()
	st := shownAt(State{}, n, at("2025-03-01T08:00:00Z"), true)
	if got := ToldAt(n, st[n.ID]); !got.Equal(at("2025-03-01T08:00:00Z")) {
		t.Errorf("before the cloud answered: %v", got)
	}
	n.ToldAt = "2025-03-03T10:00:00Z" // the cloud received the report two days later
	if got := ToldAt(n, st[n.ID]); !got.Equal(at("2025-03-03T10:00:00Z")) {
		t.Errorf("ToldAt = %v, want the cloud's day although this till showed it earlier", got)
	}
}

// Mechanism 4: after three times "Later" the page no longer opens by itself,
// with two exceptions: once in the last seven days before the last day, and
// once on the first day the version applies to the shop.
func TestAfterThreeLatersThePageOpensOnceBeforeTheLastDayAndOnceWhenItApplies(t *testing.T) {
	n := good()
	n.ToldAt = "2025-03-02T10:00:00Z" // last day 2025-04-01
	ns := []Notice{n}
	st := State{}
	for i := 0; i < 3; i++ {
		st = laterAt(st, n, at("2025-03-02T10:00:00Z").Add(time.Duration(i)*24*time.Hour))
	}
	mgr := Flags{Manager: true}
	if d := Due(ns, st, at("2025-03-20T09:00:00Z"), mgr); d.Prompt {
		t.Error("twelve days before the last day: no page")
	}
	if !Stopped(st[n.ID]) {
		t.Error("three times Later is the stopped state")
	}
	d := Due(ns, st, at("2025-03-26T09:00:00Z"), mgr)
	if !d.Prompt {
		t.Fatal("six days before the last day: one more page")
	}
	if d := Due(ns, st, at("2025-03-26T09:00:00Z"), Flags{Manager: true, Busy: true}); d.Prompt {
		t.Error("never over a sale, also for the extra page")
	}
	st, _ = Shown(st, n, ShownInput{Now: at("2025-03-26T09:00:00Z"), Prompt: true})
	if d := Due(ns, st, at("2025-03-28T09:00:00Z"), mgr); d.Prompt {
		t.Error("the page before the last day opens once")
	}
	if d := Due(ns, st, at("2025-04-01T12:00:00Z"), mgr); d.Prompt {
		t.Error("on the last day itself: no second page")
	}
	if d := Due(ns, st, at("2025-04-02T09:00:00Z"), mgr); !d.Prompt {
		t.Error("the first day the version applies to the shop: one more page")
	}
	st, _ = Shown(st, n, ShownInput{Now: at("2025-04-02T09:00:00Z"), Prompt: true})
	for _, day := range []string{"2025-04-03T09:00:00Z", "2025-05-01T09:00:00Z"} {
		if d := Due(ns, st, at(day), mgr); d.Prompt {
			t.Errorf("%s: the page must not open again by itself", day)
		}
	}
	// A manager who was away for both: one page, not two on following days.
	late := State{}
	for i := 0; i < 3; i++ {
		late = laterAt(late, n, at("2025-03-02T10:00:00Z"))
	}
	late, _ = Shown(late, n, ShownInput{Now: at("2025-04-10T09:00:00Z"), Prompt: true})
	if d := Due(ns, late, at("2025-04-11T09:00:00Z"), mgr); d.Prompt {
		t.Error("after the day it applies, one page settles both extra pages")
	}
}

// The stopped state is told to the cloud once (admin shows it), and a
// confirmation never moves a record backwards.
func TestStoppedIsReportedOnceAndAConfirmationNeverDowngrades(t *testing.T) {
	n := good()
	now := at("2025-03-02T09:00:00Z")
	st := shownAt(State{}, n, now, true)
	st = MarkReported(st, PendingReports(st)[0])
	for i := 0; i < 3; i++ {
		st = laterAt(st, n, now)
	}
	reps := PendingReports(st)
	if len(reps) != 1 || !reps[0].Stopped || reps[0].ReadAt != "" {
		t.Fatalf("after three Laters the stopped state waits to be sent: %+v", reps)
	}
	st = MarkReported(st, reps[0])
	if len(PendingReports(st)) != 0 {
		t.Errorf("confirmed: nothing waits, got %+v", PendingReports(st))
	}
	st, _ = MarkRead(st, n, ReadInput{Now: now.Add(time.Hour), By: "u1"})
	read := PendingReports(st)
	if len(read) != 1 || read[0].ReadAt == "" || read[0].Stopped {
		t.Fatalf("the press waits; a read notice is not stopped: %+v", read)
	}
	st = MarkReported(st, read[0])
	// A late confirmation of the older "shown" report must not undo "read".
	st = MarkReported(st, Report{NoticeID: n.ID})
	if len(PendingReports(st)) != 0 || st[n.ID].Reported != "read" {
		t.Errorf("a late shown confirmation downgraded the record: %+v", st[n.ID])
	}
	// A press made after a "shown" report was sent stays pending when that
	// older report is confirmed.
	st2 := shownAt(State{}, n, now, true)
	sent := PendingReports(st2)[0]
	st2, _ = MarkRead(st2, n, ReadInput{Now: now.Add(time.Minute), By: "u1"})
	st2 = MarkReported(st2, sent)
	if p := PendingReports(st2); len(p) != 1 || p[0].ReadAt == "" {
		t.Errorf("the press must still wait: %+v", p)
	}
}

// ---- code review, 2026-12-25 ----

// laterAt is one "Later" on a page that was shown (a showing is recorded
// first when there is none yet, as the page does).
func laterAt(st State, n Notice, now time.Time) State {
	if st[n.ID].ShownAt == "" {
		st = shownAt(st, n, now, false)
	}
	out, _ := Later(st, n, now)
	return out
}

// M3: a press or a "Later" posted without the page ever being rendered does
// not count as telling the shop: nothing is stored.
func TestLaterAndReadAreRefusedBeforeAShowing(t *testing.T) {
	n := good()
	now := at("2025-03-02T09:00:00Z")
	if st, ok := Later(State{}, n, now); ok || len(st) != 0 {
		t.Errorf("Later before a showing: ok=%v state=%+v; want refused and nothing stored", ok, st)
	}
	if st, first := MarkRead(State{}, n, ReadInput{Now: now, By: "u1"}); first || len(st) != 0 {
		t.Errorf("read before a showing: first=%v state=%+v; want refused and nothing stored", first, st)
	}
	st := shownAt(State{}, n, now, false)
	if st, ok := Later(st, n, now); !ok || st[n.ID].LaterCount != 1 {
		t.Errorf("Later after a showing: ok=%v %+v", ok, st[n.ID])
	}
}

// The hash is of the text FIRST shown: a later showing in another language
// must not replace it.
func TestALaterShowingInAnotherLanguageKeepsTheFirstHash(t *testing.T) {
	n := good()
	n.Texts["de-de"] = Text{Title: "Neue Version", Body: "Text"}
	st, _ := Shown(State{}, n, ShownInput{Now: at("2025-03-02T09:00:00Z"), Locale: "en-gb"})
	st, _ = Shown(st, n, ShownInput{Now: at("2025-03-03T09:00:00Z"), Locale: "de-de"})
	if e := st[n.ID]; e.TextSHA256 != TextHash(n.Texts["en-gb"]) || e.ShownLocale != "en-gb" {
		t.Errorf("after a German showing: hash %s locale %s; want those of the first, English one", e.TextSHA256, e.ShownLocale)
	}
}

// A till that accepted on the publication day may have accepted the OLD
// version that morning: it is told. One that recorded the notice's own
// Merchant Terms version is not.
func TestABuildNoticeIsShownToATillThatAcceptedOnThePublicationDay(t *testing.T) {
	dpa := good() // published 2025-03-01
	mt := good()
	mt.ID, mt.Version, mt.Document, mt.Kind = "merchant-terms-v9.9", "merchant-terms-v9.9", DocMerchantTerms, KindAcceptance
	for name, tc := range map[string]struct {
		n       Notice
		version string
		at      string
		want    int
	}{
		"on the day":                       {dpa, "merchant-terms-v1.0", "2025-03-01T09:00:00Z", 1},
		"last second of the day":           {dpa, "merchant-terms-v1.0", "2025-03-01T23:59:59Z", 1},
		"the next day":                     {dpa, "merchant-terms-v1.0", "2025-03-02T00:00:00Z", 0},
		"old Merchant Terms on the day":    {mt, "merchant-terms-v1.0", "2025-03-01T09:00:00Z", 1},
		"this very Merchant Terms version": {mt, "merchant-terms-v9.9", "2025-03-01T09:00:00Z", 0},
	} {
		if got := ForBuild([]Notice{tc.n}, tc.version, tc.at); len(got) != tc.want {
			t.Errorf("%s: %d notices, want %d", name, len(got), tc.want)
		}
	}
}

// The link is printed on the page and in the QR code: nothing in its path
// may reorder or hide a part of it.
func TestCleanRefusesControlAndDirectionCharactersInTheLink(t *testing.T) {
	for _, path := range []string{
		"/en-gb/legal/dpa\u202e/", "/en-gb/legal/dpa%E2%80%AE/", "/en-gb/legal/%0Adpa/", "/en-gb/legal/dpa\u2066/", "/en-gb/legal/dpa\u200f/",
	} {
		n := good()
		n.URL = "https://universaltill.com" + path
		if _, err := Clean(n); err == nil {
			t.Errorf("%q: accepted", n.URL)
		}
	}
}

// The cloud answers a receipt with the shop's stored day. The till uses it
// at once, so the page is not "provisional" until the next pull.
func TestTheReceiptsAnswerSetsTheDayAtOnce(t *testing.T) {
	n := good()
	st := shownAt(State{}, n, at("2025-03-05T09:00:00Z"), true)
	st = WithAnswer(st, n.ID, "2025-03-02T10:00:00Z", "")
	kv := map[string]string{KeyPulled: EncodePulled([]Notice{n}, ""), KeyState: st.Encode("")}
	get := func(k string) string { return kv[k] }
	ns, _ := Load(get, "")
	if len(ns) != 1 || ns[0].ToldAt != "2025-03-02T10:00:00Z" || ns[0].ReadAt != "" {
		t.Fatalf("after the answer: %+v", ns)
	}
	// Another till's manager read it: this till learns that here too.
	kv[KeyState] = WithAnswer(st, n.ID, "2025-03-02T10:00:00Z", "2025-03-03T10:00:00Z").Encode("")
	if ns, st := Load(get, ""); len(Open(ns, st)) != 0 {
		t.Error("the answer says the shop read it: nothing may stay open")
	}
	// A value that is no time, or an unknown notice, changes nothing.
	if got := WithAnswer(st, n.ID, "soon", "later"); got[n.ID] != st[n.ID] {
		t.Errorf("a broken answer was stored: %+v", got[n.ID])
	}
	if got := WithAnswer(State{}, "nope", "2025-03-02T10:00:00Z", ""); len(got) != 0 {
		t.Errorf("an unknown notice was stored: %+v", got)
	}
}

// ---- second review, 2026-12-25 ----

// "Once a day" is the till's own calendar day, not the UTC one.
func TestOncePerDayIsTheTillsOwnDay(t *testing.T) {
	syd := time.FixedZone("Sydney", 11*3600)
	n := good()
	st, _ := Shown(State{}, n, ShownInput{Now: time.Date(2025, 1, 10, 9, 0, 0, 0, syd), Prompt: true}) // 9 January UTC
	mgr := Flags{Manager: true}
	if d := Due([]Notice{n}, st, time.Date(2025, 1, 10, 12, 0, 0, 0, syd), mgr); d.Prompt {
		t.Error("a second page on the same day of the till (another UTC day)")
	}
	st, _ = Shown(State{}, n, ShownInput{Now: time.Date(2025, 1, 10, 12, 0, 0, 0, syd), Prompt: true}) // 10 January UTC
	if d := Due([]Notice{n}, st, time.Date(2025, 1, 11, 9, 0, 0, 0, syd), mgr); !d.Prompt {
		t.Error("no page on the till's next day (the same UTC day)")
	}
}

// In UK summer time a showing just before midnight UTC is already the next
// UK day.
func TestLastDayIsAUKDayInSummerTime(t *testing.T) {
	if got := LastDay(at("2025-07-01T23:30:00Z")); got != "2025-08-01" {
		t.Errorf("LastDay = %q, want 2025-08-01 (told on 2 July, UK time)", got)
	}
}

// A device may have no time zone data (Windows, a small Linux image): the
// build carries it, else UK days would be counted in UTC.
func TestTheBuildCarriesTimeZoneData(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "termsnotice.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range f.Imports {
		if i.Path.Value == `"time/tzdata"` {
			return
		}
	}
	t.Error("time/tzdata is not imported")
}

// A page and the cloud sync change the record at the same time: no change is
// lost, and a read that fails never empties the record.
func TestUpdateLosesNoChangeAndNeverWritesAfterAFailedRead(t *testing.T) {
	var kvMu sync.Mutex
	kv := map[string]string{}
	get := func(k string) (string, error) {
		kvMu.Lock()
		defer kvMu.Unlock()
		return kv[k], nil
	}
	save := func(raw string) error {
		time.Sleep(time.Millisecond) // the other change arrives between read and write
		kvMu.Lock()
		defer kvMu.Unlock()
		kv[KeyState] = raw
		return nil
	}
	shop := func() string { return "shop-a" }
	n := good()
	now := at("2025-03-02T09:00:00Z")
	add := func(st State) (State, bool) {
		st, _ = Shown(st, n, ShownInput{Now: now})
		return Later(st, n, now)
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := Update(get, save, shop, add); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := ParseState(kv[KeyState], "shop-a")[n.ID].LaterCount; got != 20 {
		t.Errorf("%d of 20 changes were kept", got)
	}
	before := kv[KeyState]
	broken := func(string) (string, error) { return "", errors.New("database is locked") }
	if _, err := Update(broken, save, shop, add); err == nil || kv[KeyState] != before {
		t.Errorf("after a failed read: err %v, record changed %v; want an error and no write", err, kv[KeyState] != before)
	}
}

// Both stored values name their shop.
func TestStoredValuesBelongToOneShop(t *testing.T) {
	n := good()
	st := shownAt(State{}, n, at("2025-03-02T09:00:00Z"), true)
	for _, tc := range []struct {
		made, asked string
		used        bool
	}{{"a", "a", true}, {"a", "b", false}, {"a", "", false}, {"", "a", true}, {"", "", true}} {
		if got := len(ParseState(st.Encode(tc.made), tc.asked)) == 1; got != tc.used {
			t.Errorf("record of %q for %q used = %v, want %v", tc.made, tc.asked, got, tc.used)
		}
		if got := len(ParsePulled(EncodePulled([]Notice{n}, tc.made), tc.asked)) == 1; got != tc.used {
			t.Errorf("answer for %q used for %q = %v, want %v", tc.made, tc.asked, got, tc.used)
		}
	}
}

// A press after a final refusal is another report.
func TestARefusedReportIsNotPendingButALaterPressIs(t *testing.T) {
	n := good()
	st := shownAt(State{}, n, at("2025-03-02T09:00:00Z"), true)
	st = MarkRefused(st, PendingReports(st)[0])
	if got := PendingReports(st); len(got) != 0 {
		t.Fatalf("the refused report is pending again: %+v", got)
	}
	if again, changed := ServedAgain(st, []Notice{n}, []Notice{n}); changed || len(PendingReports(again)) != 0 {
		t.Error("a notice that was served all the time: the refusal stays")
	}
	if again, changed := ServedAgain(st, nil, []Notice{n}); !changed || len(PendingReports(again)) != 1 {
		t.Error("a notice served anew: the showing is reported again")
	}
	st, _ = MarkRead(st, n, ReadInput{Now: at("2025-03-03T09:00:00Z")})
	if got := PendingReports(st); len(got) != 1 || got[0].ReadAt == "" {
		t.Errorf("the press: %+v, want one report", got)
	}
}
