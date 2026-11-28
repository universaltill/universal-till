package tills

import (
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
)

var testNow = time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC) // fixed-date:ok pure function of its argument, no real-clock read

const stale = 24 * time.Hour

func rowByID(t *testing.T, rows []Row, id string) Row {
	t.Helper()
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no row with id %q in %+v", id, rows)
	return Row{}
}

func TestMerge_StateTable(t *testing.T) {
	self := SelfInfo{ID: "self", Name: "Counter", Role: RoleMain}
	recent := testNow.Add(-time.Minute).Format(time.RFC3339)
	cases := []struct {
		name      string
		src       Source
		id        string
		wantState State
	}{
		{"in both is ok",
			Source{CloudOK: true, Self: self,
				Cloud: []enroll.Device{{DeviceID: "dev-t2", TillID: "t2", Name: "Bar"}},
				Local: []data.TillRow{{ID: "t2", Name: "Bar", Role: data.TillRoleAdditional, LastSeenAt: recent}}},
			"t2", StateOK},
		{"local only while cloud ok is stale",
			Source{CloudOK: true, Self: self,
				Local: []data.TillRow{{ID: "t3", Name: "Old tablet", Role: data.TillRoleAdditional}}},
			"t3", StateLocalOnly},
		{"local only while cloud unavailable is never stale",
			Source{CloudOK: false, Self: self,
				Local: []data.TillRow{{ID: "t3", Name: "Old tablet", Role: data.TillRoleAdditional}}},
			"t3", StateOK},
		{"cloud only",
			Source{CloudOK: true, Self: self,
				Cloud: []enroll.Device{{DeviceID: "dev-t4", TillID: "t4", Name: "Garden"}}},
			"t4", StateCloudOnly},
		{"role mismatch when cloud role known",
			Source{CloudOK: true, Self: self,
				Cloud: []enroll.Device{{DeviceID: "dev-t5", TillID: "t5", Name: "Bar", Role: "main"}},
				Local: []data.TillRow{{ID: "t5", Name: "Bar", Role: data.TillRoleAdditional}}},
			"t5", StateRoleMismatch},
		{"unknown cloud role never mismatches",
			Source{CloudOK: true, Self: self,
				Cloud: []enroll.Device{{DeviceID: "dev-t5", TillID: "t5", Name: "Bar"}},
				Local: []data.TillRow{{ID: "t5", Name: "Bar", Role: data.TillRoleAdditional}}},
			"t5", StateOK},
		{"replaced old main",
			Source{CloudOK: true, Self: self, Replaced: &enroll.Replaced{By: "New main", At: "x"}},
			"self", StateReplaced},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := rowByID(t, Merge(c.src, testNow, stale), c.id)
			if got.State != c.wantState {
				t.Fatalf("state of %q = %q, want %q", c.id, got.State, c.wantState)
			}
		})
	}
}

func TestMerge_SelfIsNeverStaleAndIsFlagged(t *testing.T) {
	rows := Merge(Source{CloudOK: true, Self: SelfInfo{ID: "self", Name: "Counter", Role: RoleMain}}, testNow, stale)
	got := rowByID(t, rows, "self")
	if !got.IsSelf || got.State != StateOK {
		t.Fatalf("self row = %+v, want IsSelf and state ok even though the account list is empty", got)
	}
}

func TestMerge_SameNameDifferentIDIsNeverMerged(t *testing.T) {
	rows := Merge(Source{CloudOK: true, Self: SelfInfo{ID: "self", Name: "Counter", Role: RoleMain},
		Cloud: []enroll.Device{{DeviceID: "dev-cloud-1", TillID: "cloud-1", Name: "Bar"}},
		Local: []data.TillRow{{ID: "local-1", Name: "bar", Role: data.TillRoleAdditional}}}, testNow, stale)
	if len(rows) != 3 {
		t.Fatalf("got %d rows (%+v), want 3 (self + one local-only + one cloud-only): same name must not merge", len(rows), rows)
	}
	if !rowByID(t, rows, "local-1").SameNameOtherID || !rowByID(t, rows, "cloud-1").SameNameOtherID {
		t.Fatal("both rows with the same name and different ids must carry SameNameOtherID")
	}
}

func TestMerge_OrderIsSelfMainThenName(t *testing.T) {
	rows := Merge(Source{CloudOK: false, Self: SelfInfo{ID: "self", Name: "Zed", Role: RoleAdditional},
		Local: []data.TillRow{
			{ID: "b", Name: "beta", Role: data.TillRoleAdditional},
			{ID: "m", Name: "Zulu main", Role: RoleMain},
			{ID: "a", Name: "Alpha", Role: data.TillRoleSatellite},
		}}, testNow, stale)
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	want := []string{"self", "m", "a", "b"}
	if len(ids) != len(want) {
		t.Fatalf("order = %v, want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("order = %v, want %v", ids, want)
		}
	}
}

func TestMerge_StaleRowOffersRemoveAndKnowsAge(t *testing.T) {
	old := testNow.Add(-3 * 24 * time.Hour).Format(time.RFC3339)
	rows := Merge(Source{CloudOK: true, Self: SelfInfo{ID: "self", Name: "C", Role: RoleMain},
		Local: []data.TillRow{{ID: "t3", Name: "Old", Role: data.TillRoleAdditional, LastSeenAt: old}}}, testNow, stale)
	got := rowByID(t, rows, "t3")
	if !got.LongUnseen {
		t.Fatalf("a till last seen 3 days ago with stale-after 24h must be LongUnseen: %+v", got)
	}
	if len(got.Actions) != 1 || got.Actions[0] != ActionRemove {
		t.Fatalf("actions = %v, want [remove]", got.Actions)
	}
}

// A tablet enrolled minutes ago that has not connected yet is not "long
// unseen"; one enrolled days ago and never seen is (SQLite datetime layout).
func TestMerge_NeverSeenCountsFromEnrolment(t *testing.T) {
	fresh := testNow.Add(-5 * time.Minute).Format("2006-01-02 15:04:05")
	oldE := testNow.Add(-3 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	rows := Merge(Source{CloudOK: true, Self: SelfInfo{ID: "self", Name: "C", Role: RoleMain},
		Local: []data.TillRow{
			{ID: "new", Name: "New", Role: data.TillRoleAdditional, EnrolledAt: fresh},
			{ID: "ghost", Name: "Ghost", Role: data.TillRoleAdditional, EnrolledAt: oldE},
		}}, testNow, stale)
	if rowByID(t, rows, "new").LongUnseen {
		t.Fatal("a till enrolled 5 minutes ago must not be LongUnseen")
	}
	if !rowByID(t, rows, "ghost").LongUnseen {
		t.Fatal("a till enrolled 3 days ago and never seen must be LongUnseen")
	}
}

func TestMerge_ReplacedStateOnSelfOnly(t *testing.T) {
	rows := Merge(Source{CloudOK: true, Self: SelfInfo{ID: "self", Name: "C", Role: RoleMain},
		Replaced: &enroll.Replaced{By: "New", At: "t"},
		Local:    []data.TillRow{{ID: "t2", Name: "Bar", Role: data.TillRoleAdditional}},
		Cloud:    []enroll.Device{{DeviceID: "dev-t2", TillID: "t2", Name: "Bar"}}}, testNow, stale)
	if got := rowByID(t, rows, "self"); got.State != StateReplaced || got.ReplacedBy != "New" {
		t.Fatalf("self = %+v, want replaced by New", got)
	}
	if got := rowByID(t, rows, "t2"); got.State != StateOK {
		t.Fatalf("t2 = %+v, want ok", got)
	}
}

func TestMerge_BoundedAndEmpty(t *testing.T) {
	if rows := Merge(Source{}, testNow, stale); len(rows) != 0 {
		t.Fatalf("empty source (no self id) gave %d rows, want 0", len(rows))
	}
	var cloud []enroll.Device
	for i := 0; i < MaxRows+50; i++ {
		cloud = append(cloud, enroll.Device{TillID: string(rune('a'+i%26)) + string(rune('A'+i/26%26)) + string(rune('0'+i/676)), Name: "n"})
	}
	if rows := Merge(Source{CloudOK: true, Cloud: cloud}, testNow, stale); len(rows) > MaxRows {
		t.Fatalf("got %d rows, want at most %d", len(rows), MaxRows)
	}
}

// The account's device id is the till's marketplace identity ("till-<uuid>"),
// never the local till id; the join is on till_id. Roles use the account's
// words (primary/replica). Regression for the review of ut-docs#7057: joining
// on the device id marked every till stale and the bulk remove deleted them.
func TestMerge_JoinsOnTillIDNotDeviceID_AccountRoleWords(t *testing.T) {
	rows := Merge(Source{CloudOK: true,
		Self:  SelfInfo{ID: "main-1", Name: "Main", Role: RoleMain},
		Local: []data.TillRow{{ID: "t2", Name: "Bar", Role: data.TillRoleAdditional}},
		Cloud: []enroll.Device{
			{DeviceID: "till-aaa", TillID: "main-1", Name: "Main", Role: "primary"},
			{DeviceID: "till-bbb", TillID: "t2", Name: "Bar", Role: "replica"},
		}}, testNow, stale)
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2 (no cloud-only strangers): %+v", len(rows), rows)
	}
	for _, r := range rows {
		if r.State != StateOK || !r.InCloud || !r.InLocal {
			t.Errorf("row %s: state %s inCloud=%v inLocal=%v, want ok in both", r.ID, r.State, r.InCloud, r.InLocal)
		}
	}
}

// A cloud row that never reported a till_id cannot be joined, so nothing is
// proven absent: no local till is marked stale while one exists.
func TestMerge_CloudRowWithoutTillIDNeverMakesAStaleMark(t *testing.T) {
	rows := Merge(Source{CloudOK: true,
		Self:  SelfInfo{ID: "main-1", Name: "Main", Role: RoleMain},
		Local: []data.TillRow{{ID: "t2", Name: "Bar", Role: data.TillRoleAdditional}},
		Cloud: []enroll.Device{{DeviceID: "till-old", Name: "Bar"}}}, testNow, stale)
	for _, r := range rows {
		if r.State == StateLocalOnly || r.State == StateCloudOnly {
			t.Errorf("row %s marked %s from an ambiguous list", r.ID, r.State)
		}
	}
}

// T7 / AC15 (ut-docs#7097): a local row the account has removed, or one that is
// not in the account and unseen for 30 days, is an "Old entry" with Remove.
// A row unseen for less is still just local_only.
func TestMerge_OldEntry(t *testing.T) {
	self := SelfInfo{ID: "self", Name: "C", Role: RoleMain}
	day := func(n int) string { return testNow.Add(-time.Duration(n) * 24 * time.Hour).Format(time.RFC3339) }
	rows := Merge(Source{CloudOK: true, Self: self,
		RemovedTillIDs: map[string]bool{"gone": true},
		Local: []data.TillRow{
			{ID: "gone", Name: "Gone", Role: data.TillRoleAdditional, LastSeenAt: day(2)},
			{ID: "month", Name: "Month", Role: data.TillRoleAdditional, LastSeenAt: day(31)},
			{ID: "week", Name: "Week", Role: data.TillRoleAdditional, LastSeenAt: day(7)},
		}}, testNow, stale)
	for id, want := range map[string]State{"gone": StateOldEntry, "month": StateOldEntry, "week": StateLocalOnly} {
		got := rowByID(t, rows, id)
		if got.State != want {
			t.Errorf("%s: state %q, want %q", id, got.State, want)
		}
		if len(got.Actions) != 1 || got.Actions[0] != ActionRemove {
			t.Errorf("%s: actions %v, want [remove]", id, got.Actions)
		}
	}
	// An unavailable account list never marks anything old (ADR-0003).
	rows = Merge(Source{CloudOK: false, Self: self, RemovedTillIDs: map[string]bool{"gone": true},
		Local: []data.TillRow{{ID: "gone", Name: "Gone", Role: data.TillRoleAdditional, LastSeenAt: day(40)}}}, testNow, stale)
	if got := rowByID(t, rows, "gone"); got.State != StateOK || len(got.Actions) != 0 {
		t.Fatalf("account unavailable: %+v, want ok and no action", got)
	}
}

// ut-docs#7098: a local till seen a day ago that the cloud lists as removed is an
// old entry at once; without the removed list it is only "not in the list".
func TestMergeRemovedTillIDsFlipOldEntry(t *testing.T) {
	self := SelfInfo{ID: "self", Name: "C", Role: RoleMain}
	local := []data.TillRow{{ID: "t1", Name: "phone till", Role: data.TillRoleAdditional, LastSeenAt: testNow.Add(-26 * time.Hour).Format(time.RFC3339)}}
	got := rowByID(t, Merge(Source{CloudOK: true, Self: self, Local: local, RemovedTillIDs: map[string]bool{"t1": true}}, testNow, stale), "t1")
	if got.State != StateOldEntry || !got.LongUnseen || len(got.Actions) != 1 || got.Actions[0] != ActionRemove {
		t.Fatalf("with removed list: %+v, want old_entry, long unseen, [remove]", got)
	}
	got = rowByID(t, Merge(Source{CloudOK: true, Self: self, Local: local}, testNow, stale), "t1")
	if got.State != StateLocalOnly {
		t.Fatalf("control without the list: state %q, want local_only", got.State)
	}
}

// ut-docs#7305 (ADR-0222 section 1, "a decision to remove a till always wins";
// section 10, ADR-0216 decision 6): a till the account removed that is still seen
// on the shop network is in use, so it stays in the list as linked with a
// warning and no Remove; it becomes an Old entry only once unseen for the
// stale-after window. Never disappears silently.
func TestMergeRemovedOnlineStaysLinkedWhileSeen(t *testing.T) {
	self := SelfInfo{ID: "self", Name: "C", Role: RoleMain}
	ago := func(d time.Duration) string { return testNow.Add(-d).Format(time.RFC3339) }
	removed := map[string]bool{"a": true, "b": true, "c": true, "d": true}
	// The owner's four rows: two removed online but still selling, two long gone.
	local := []data.TillRow{
		{ID: "a", Name: "Front", Role: data.TillRoleAdditional, LastSeenAt: ago(time.Minute)},
		{ID: "b", Name: "Bar", Role: data.TillRoleAdditional, LastSeenAt: ago(5 * time.Hour)},
		{ID: "c", Name: "Old one", Role: data.TillRoleAdditional, LastSeenAt: ago(3 * 24 * time.Hour)},
		{ID: "d", Name: "Older", Role: data.TillRoleAdditional, LastSeenAt: ago(40 * 24 * time.Hour)},
	}
	rows := Merge(Source{CloudOK: true, Self: self, Local: local, RemovedTillIDs: removed}, testNow, stale)
	for id, want := range map[string]State{"a": StateRemovedOnline, "b": StateRemovedOnline, "c": StateOldEntry, "d": StateOldEntry} {
		got := rowByID(t, rows, id)
		if got.State != want {
			t.Errorf("%s: state %q, want %q", id, got.State, want)
		}
		wantOld := want == StateOldEntry
		if got.LongUnseen != wantOld || (len(got.Actions) == 1) != wantOld {
			t.Errorf("%s: LongUnseen=%v actions=%v, want old=%v", id, got.LongUnseen, got.Actions, wantOld)
		}
		if !got.InLocal || got.InCloud {
			t.Errorf("%s: must stay a local row (InLocal=%v InCloud=%v)", id, got.InLocal, got.InCloud)
		}
	}
}

func TestMergeRemovedOnlineBoundary(t *testing.T) {
	self := SelfInfo{ID: "self", Name: "C", Role: RoleMain}
	removed := map[string]bool{"t": true}
	state := func(seen string) State {
		l := []data.TillRow{{ID: "t", Name: "T", Role: data.TillRoleAdditional, LastSeenAt: seen, EnrolledAt: ""}}
		return rowByID(t, Merge(Source{CloudOK: true, Self: self, Local: l, RemovedTillIDs: removed}, testNow, stale), "t").State
	}
	at := func(d time.Duration) string { return testNow.Add(-d).Format(time.RFC3339) }
	if got := state(at(stale - time.Second)); got != StateRemovedOnline {
		t.Errorf("23h59m59s: %q, want removed_online", got)
	}
	if got := state(at(stale)); got != StateOldEntry {
		t.Errorf("exactly 24h: %q, want old_entry", got)
	}
	if got := state(at(stale + time.Second)); got != StateOldEntry {
		t.Errorf("24h+1s: %q, want old_entry", got)
	}
	if got := state(""); got != StateOldEntry { // never seen, no enrol time: unknown age is old
		t.Errorf("never seen: %q, want old_entry", got)
	}
	// A till that never connected counts from enrolment, as for other local-only rows.
	l := []data.TillRow{{ID: "t", Name: "T", Role: data.TillRoleAdditional, EnrolledAt: at(time.Hour)}}
	if got := rowByID(t, Merge(Source{CloudOK: true, Self: self, Local: l, RemovedTillIDs: removed}, testNow, stale), "t").State; got != StateRemovedOnline {
		t.Errorf("enrolled 1h ago, never seen: %q, want removed_online", got)
	}
	// Ambiguous or unavailable account list: never marked (ADR-0003).
	l = []data.TillRow{{ID: "t", Name: "T", Role: data.TillRoleAdditional, LastSeenAt: at(time.Minute)}}
	if got := rowByID(t, Merge(Source{CloudOK: false, Self: self, Local: l, RemovedTillIDs: removed}, testNow, stale), "t").State; got != StateOK {
		t.Errorf("account unavailable: %q, want ok", got)
	}
	// An account row without a till id makes the list ambiguous: nothing is marked.
	amb := []enroll.Device{{Name: "no id"}}
	if got := rowByID(t, Merge(Source{CloudOK: true, Cloud: amb, Self: self, Local: l, RemovedTillIDs: removed}, testNow, stale), "t").State; got != StateOK {
		t.Errorf("ambiguous account list: %q, want ok", got)
	}
	// Still in the account list (re-added): the account wins, no warning.
	cloud := []enroll.Device{{TillID: "t", Name: "T", Role: "replica"}}
	if got := rowByID(t, Merge(Source{CloudOK: true, Cloud: cloud, Self: self, Local: l, RemovedTillIDs: removed}, testNow, stale), "t").State; got == StateRemovedOnline || got == StateOldEntry {
		t.Errorf("listed in account: %q, want it not flagged removed", got)
	}
}
