package termsnotice

import (
	"strings"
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
	st := Shown(State{}, ns[0], now, true)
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
	st = Shown(st, ns[0], next, true)
	if st["dpa-v9.9"].ShownAt != "2025-03-02T09:00:00Z" {
		t.Errorf("the first shown time must stay: %+v", st["dpa-v9.9"])
	}
	for i := 0; i < 3; i++ {
		st = Later(st, ns[0], next)
	}
	if d := Due(ns, st, next.Add(72*time.Hour), Flags{Manager: true}); d.Prompt || !d.Chip {
		t.Errorf("after three times Later only the quiet item stays: %+v", d)
	}
}

func TestMarkReadRecordsWhoWhenWhichVersionOnce(t *testing.T) {
	n := good()
	now := at("2025-03-02T09:00:00Z")
	st, first := MarkRead(State{}, n, ReadInput{Now: now, By: "user-7", Role: "manager", Locale: "en", AppVersion: "0.46.0"})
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
	back := ParseState(st.Encode())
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
	st := Shown(State{}, n, at("2025-03-05T09:00:00Z"), true)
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
	st := Shown(State{}, n, now, true)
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
