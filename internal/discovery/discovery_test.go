package discovery

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// openTestSettings mirrors internal/data/settings_repo_test.go's minimal
// in-memory setup — this package only ever touches the settings table via
// *data.SettingsRepo's own Get/Set, never raw SQL, so a real schema for the
// rest of the DB is unnecessary here.
func openTestSettings(t *testing.T) *data.SettingsRepo {
	t.Helper()
	sqlDB, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if _, err := sqlDB.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`); err != nil {
		t.Fatalf("create settings: %v", err)
	}
	return data.NewSettingsRepo(sqlDB)
}

// openFileBackedTestSettings is openTestSettings's real-multi-connection
// counterpart: a ":memory:" DSN gives every pooled connection its OWN
// isolated database (see internal/data's TestAddBarcodeConcurrentRace
// comment, ut-docs#304), so it can't exercise real cross-connection locking
// at all. Needed specifically for the concurrency test below.
func openFileBackedTestSettings(t *testing.T) *data.SettingsRepo {
	t.Helper()
	dbh, err := db.Open(testsupport.MigratedDBFile(t, "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { dbh.Close() })
	return data.NewSettingsRepo(dbh.DB)
}

func TestTillID_CreatesAndPersistsOnFirstCall(t *testing.T) {
	settings := openTestSettings(t)
	ctx := context.Background()

	id, err := TillID(ctx, settings)
	if err != nil {
		t.Fatalf("TillID: %v", err)
	}
	if id == "" {
		t.Fatal("expected a non-empty generated till id")
	}

	stored, ok, err := settings.Get(ctx, TillIDSettingKey)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !ok || stored != id {
		t.Fatalf("expected the generated id %q persisted under %q, got %q (ok=%v)", id, TillIDSettingKey, stored, ok)
	}
}

func TestTillID_IsStableAcrossCalls(t *testing.T) {
	settings := openTestSettings(t)
	ctx := context.Background()

	first, err := TillID(ctx, settings)
	if err != nil {
		t.Fatalf("TillID (first): %v", err)
	}
	second, err := TillID(ctx, settings)
	if err != nil {
		t.Fatalf("TillID (second): %v", err)
	}
	if first != second {
		t.Fatalf("expected the same id on every call (get-or-create), got %q then %q", first, second)
	}
}

func TestTillID_ReturnsExistingValueWithoutOverwriting(t *testing.T) {
	settings := openTestSettings(t)
	ctx := context.Background()

	const preSeeded = "till-already-here"
	if err := settings.Set(ctx, TillIDSettingKey, preSeeded); err != nil {
		t.Fatalf("Set: %v", err)
	}

	got, err := TillID(ctx, settings)
	if err != nil {
		t.Fatalf("TillID: %v", err)
	}
	if got != preSeeded {
		t.Fatalf("expected the pre-existing id %q preserved, got %q", preSeeded, got)
	}
}

// ut-docs#3307: ReportedTillID's three tiers — sync.till_id (joined), then
// the kept cloud id (once joined, now promoted), then this till's own LAN id.
func TestReportedTillID_PrefersSyncTillID(t *testing.T) {
	settings := openTestSettings(t)
	ctx := context.Background()
	for k, v := range map[string]string{
		"sync.till_id":                      "  roster-id  ",
		data.TillIdentityCloudIDSettingsKey: "kept-id",
		TillIDSettingKey:                    "lan-id",
	} {
		if err := settings.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReportedTillID(ctx, settings)
	if err != nil || got != "roster-id" {
		t.Fatalf("ReportedTillID = %q, %v; want %q", got, err, "roster-id")
	}
}

func TestReportedTillID_FallsBackToCloudIDWhenNoSyncTillID(t *testing.T) {
	for _, syncTillID := range []*string{nil, ptr("   ")} {
		settings := openTestSettings(t)
		ctx := context.Background()
		if syncTillID != nil {
			if err := settings.Set(ctx, "sync.till_id", *syncTillID); err != nil {
				t.Fatal(err)
			}
		}
		if err := settings.Set(ctx, data.TillIdentityCloudIDSettingsKey, " kept-id "); err != nil {
			t.Fatal(err)
		}
		if err := settings.Set(ctx, TillIDSettingKey, "lan-id"); err != nil {
			t.Fatal(err)
		}
		got, err := ReportedTillID(ctx, settings)
		if err != nil || got != "kept-id" {
			t.Fatalf("ReportedTillID = %q, %v; want %q", got, err, "kept-id")
		}
	}
}

func TestReportedTillID_CloudIDDoesNotMintLANID(t *testing.T) {
	settings := openTestSettings(t)
	ctx := context.Background()
	if err := settings.Set(ctx, data.TillIdentityCloudIDSettingsKey, "kept-id"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReportedTillID(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := settings.Get(ctx, TillIDSettingKey); ok {
		t.Fatalf("tier 2 must not mint a LAN id, got %q", v)
	}
}

func TestReportedTillID_MintsLANIDWhenNeitherSet(t *testing.T) {
	settings := openTestSettings(t)
	ctx := context.Background()
	if err := settings.Set(ctx, data.TillIdentityCloudIDSettingsKey, "  "); err != nil {
		t.Fatal(err)
	}
	got, err := ReportedTillID(ctx, settings)
	if err != nil || got == "" {
		t.Fatalf("ReportedTillID = %q, %v; want a minted id", got, err)
	}
	lan, err := TillID(ctx, settings)
	if err != nil || lan != got {
		t.Fatalf("expected the LAN id %q (TillID), got %q (err %v)", lan, got, err)
	}
	again, _ := ReportedTillID(ctx, settings)
	if again != got {
		t.Fatalf("expected a stable id, got %q then %q", got, again)
	}
}

func ptr(s string) *string { return &s }

// ut-docs#271: on a genuinely fresh DB, two concurrent first callers (e.g.
// the advertiser's tick and an incoming pairing request racing at boot) must
// converge on the same till id, not each mint and persist their own with
// last-write-wins silently stranding one of them.
func TestTillID_ConcurrentCallersOnFreshDBConverge(t *testing.T) {
	ctx := context.Background()
	settings := openFileBackedTestSettings(t)

	// TillID always keys off the one constant TillIDSettingKey, so unlike a
	// parameterized get-or-create there's no fresh-key-per-round trick
	// available — clear that one row between rounds instead (reopening the
	// whole DB per round, migrations and all, drowned out the race window
	// entirely: 15 rounds of that never reproduced it once). A single round
	// can still miss the race window by chance, so repeat and assert every
	// time, same approach as TestAddBarcodeConcurrentRace /
	// TestSettingsRepo_GetOrCreate_ConcurrentCallersConverge.
	const rounds = 30
	const callersPerRound = 8
	for round := 0; round < rounds; round++ {
		if err := settings.Delete(ctx, TillIDSettingKey); err != nil {
			t.Fatalf("round %d: Delete: %v", round, err)
		}
		ids := make([]string, callersPerRound)
		errs := make([]error, callersPerRound)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(callersPerRound)
		for i := 0; i < callersPerRound; i++ {
			go func(i int) {
				defer wg.Done()
				<-start // released together to maximise the race window
				ids[i], errs[i] = TillID(ctx, settings)
			}(i)
		}
		close(start)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d: TillID[%d]: %v", round, i, err)
			}
		}
		want := ids[0]
		if want == "" {
			t.Fatalf("round %d: expected a non-empty generated till id", round)
		}
		for i, got := range ids {
			if got != want {
				t.Fatalf("round %d: caller %d got id %q, caller 0 got %q — concurrent boot callers disagree on this till's id", round, i, got, want)
			}
		}

		stored, ok, err := settings.Get(ctx, TillIDSettingKey)
		if err != nil {
			t.Fatalf("round %d: Get: %v", round, err)
		}
		if !ok || stored != want {
			t.Fatalf("round %d: persisted till id %q (ok=%v) doesn't match what every caller agreed on (%q)", round, stored, ok, want)
		}
	}
}

// TestAdvertisedName_FallsBackToPerTillDisambiguatedName covers ut-docs#1295:
// two freshly-unboxed, unconfigured shops scanning the same LAN segment used
// to both advertise the exact same plain "this shop" fallback, with nothing
// but the raw till-id UUID to tell them apart in the discovery list. This is
// the fix — the advertising-only fallback (internal/pages's OWN, separate
// shopNameOrEmpty serves receipts and reports: it returns "" when unnamed) folds in a short
// suffix from this till's own stable id, so two unconfigured tills on the
// same LAN broadcast distinguishable names by construction.
func TestAdvertisedName_FallsBackToPerTillDisambiguatedName(t *testing.T) {
	settings := openTestSettings(t)
	ctx := context.Background()

	got := advertisedName(ctx, settings, "a1b2c3d4-e5f6-7890-abcd-ef1234567890")
	if want := "this shop (7890)"; got != want {
		t.Fatalf("expected the unset fallback to carry a per-till suffix, got %q want %q", got, want)
	}

	// Two different tills, both unset, must not collide.
	other := advertisedName(ctx, settings, "11111111-2222-3333-4444-555555555555")
	if other == got {
		t.Fatalf("expected two different tills' fallback names to differ, both got %q", got)
	}
}

// TestAdvertisedName_UsesConfiguredNameUnchanged covers the non-fallback
// path: once an operator has actually named their shop, that exact name is
// broadcast verbatim — no suffix appended, so a shop that legitimately
// wants a plain name isn't saddled with an id fragment it never asked for.
func TestAdvertisedName_UsesConfiguredNameUnchanged(t *testing.T) {
	settings := openTestSettings(t)
	ctx := context.Background()

	if err := settings.Set(ctx, "store.name", "Task Runner"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got := advertisedName(ctx, settings, "a1b2c3d4-e5f6-7890-abcd-ef1234567890"); got != "Task Runner" {
		t.Fatalf("expected the configured store name verbatim, got %q", got)
	}
}

// TestAdvertisedName_ShortTillIDUsedInFull guards the suffix-slicing logic
// against a shorter-than-4-char id (never happens with a real uuid.NewString
// output, but a defensive slice bound is cheap and a panic here would take
// down the whole advertising tick).
func TestAdvertisedName_ShortTillIDUsedInFull(t *testing.T) {
	settings := openTestSettings(t)
	ctx := context.Background()

	if got, want := advertisedName(ctx, settings, "ab"), "this shop (ab)"; got != want {
		t.Fatalf("expected the short id used in full, got %q want %q", got, want)
	}
}

// TestRoleCheckFromSettings_* covers the ACTUAL role-check logic wired into
// production (internal/app.Run passes this to discovery.NewAdvertiser) —
// not just Advertiser's tick logic against a synthetic injected bool
// (that's advertiser_test.go's job). Before this, the "empty
// sync.primary_url means primary" rule was duplicated as an inline closure
// in app.go with zero test coverage of its own: nothing would fail if that
// closure's condition were accidentally inverted. This exercises the real
// settings-backed rule directly, against a real *data.SettingsRepo, the
// same way app.go wires it.
func TestRoleCheckFromSettings_TrueWhenPrimaryURLUnset(t *testing.T) {
	settings := openTestSettings(t)
	check := RoleCheckFromSettings(settings)

	if !check(context.Background()) {
		t.Fatal("expected primary role (true) when sync.primary_url is unset")
	}
}

func TestRoleCheckFromSettings_FalseWhenPrimaryURLSet(t *testing.T) {
	settings := openTestSettings(t)
	ctx := context.Background()
	if err := settings.Set(ctx, "sync.primary_url", "https://primary.example"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	check := RoleCheckFromSettings(settings)

	if check(ctx) {
		t.Fatal("expected replica role (false) when sync.primary_url is set")
	}
}

func TestRoleCheckFromSettings_TrueWhenPrimaryURLWhitespaceOnly(t *testing.T) {
	settings := openTestSettings(t)
	ctx := context.Background()
	if err := settings.Set(ctx, "sync.primary_url", "   "); err != nil {
		t.Fatalf("Set: %v", err)
	}
	check := RoleCheckFromSettings(settings)

	if !check(ctx) {
		t.Fatal("expected primary role (true) when sync.primary_url is whitespace-only")
	}
}

// fakeFirstBootChecker stands in for *auth.Service in these tests — the
// gate only ever calls NeedsFirstBoot, so that's all this needs to
// implement (same narrowed-seam pattern as RoleCheck and mdnsServer).
type fakeFirstBootChecker struct {
	needsFirstBoot bool
	err            error
}

func (f fakeFirstBootChecker) NeedsFirstBoot(context.Context) (bool, error) {
	return f.needsFirstBoot, f.err
}

// TestGateOnFirstBoot_AdvertisesOnlyWhenPrimaryAndSetupComplete pins the
// four-way truth table (ut-docs#1263): a fresh/unconfigured till reads as
// "primary" by RoleCheckFromSettings' own rule (empty sync.primary_url) —
// this gate is what stops it also advertising itself as a join target
// before a human has ever opened the setup wizard.
func TestGateOnFirstBoot_AdvertisesOnlyWhenPrimaryAndSetupComplete(t *testing.T) {
	cases := []struct {
		name           string
		inner          bool
		needsFirstBoot bool
		want           bool
	}{
		{"primary, setup complete: advertise", true, false, true},
		{"primary, setup NOT complete: withhold (the bug this closes)", true, true, false},
		{"replica, setup complete: withhold (already gated by inner)", false, false, false},
		{"replica, setup NOT complete: withhold", false, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inner := func(context.Context) bool { return tc.inner }
			gated := GateOnFirstBoot(inner, fakeFirstBootChecker{needsFirstBoot: tc.needsFirstBoot})

			if got := gated(context.Background()); got != tc.want {
				t.Fatalf("GateOnFirstBoot(inner=%v, needsFirstBoot=%v) = %v, want %v", tc.inner, tc.needsFirstBoot, got, tc.want)
			}
		})
	}
}

// TestGateOnFirstBoot_FailsClosedOnCheckerError: if the first-boot check
// itself errors, this must not fall back to advertising blind — a till
// that can't confirm its own setup state is not something anyone else
// should be discovering as a join target.
func TestGateOnFirstBoot_FailsClosedOnCheckerError(t *testing.T) {
	inner := func(context.Context) bool { return true }
	gated := GateOnFirstBoot(inner, fakeFirstBootChecker{err: errors.New("db unavailable")})

	if gated(context.Background()) {
		t.Fatal("expected withhold (false) when the first-boot checker errors, got advertise (true)")
	}
}

// TestGateOnFirstBoot_ShortCircuitsWithoutCallingCheckerWhenNotPrimary
// confirms the gate doesn't pay for (or depend on) a first-boot check at
// all on the already-common replica path — same short-circuit shape as
// Advertiser.tick's own primary/replica switch.
func TestGateOnFirstBoot_ShortCircuitsWithoutCallingCheckerWhenNotPrimary(t *testing.T) {
	inner := func(context.Context) bool { return false }
	called := false
	checker := firstBootCheckerFunc(func(context.Context) (bool, error) {
		called = true
		return false, nil
	})
	gated := GateOnFirstBoot(inner, checker)

	if gated(context.Background()) {
		t.Fatal("expected withhold (false) when inner reports not-primary")
	}
	if called {
		t.Fatal("expected the first-boot checker not to be called when inner already reports not-primary")
	}
}

// firstBootCheckerFunc adapts a plain func to FirstBootChecker, mirroring
// the standard http.HandlerFunc adapter shape, for the one test above that
// needs to observe whether it was called rather than just its return value.
type firstBootCheckerFunc func(context.Context) (bool, error)

func (f firstBootCheckerFunc) NeedsFirstBoot(ctx context.Context) (bool, error) { return f(ctx) }

// ut-docs#5058 (design T2): a till the owner replaced as main till stops
// advertising itself as a join target, whatever its local role says, so it
// never competes with the new main till on the shop network.
func TestGateOnReplaced_WithholdsAdvertisingOnceReplaced(t *testing.T) {
	inner := func(context.Context) bool { return true }
	if !GateOnReplaced(inner, func(context.Context) bool { return false })(context.Background()) {
		t.Fatal("a main till that was not replaced stopped advertising")
	}
	if GateOnReplaced(inner, func(context.Context) bool { return true })(context.Background()) {
		t.Fatal("a replaced till still advertises itself as the main till")
	}
	replica := func(context.Context) bool { return false }
	if GateOnReplaced(replica, func(context.Context) bool { return false })(context.Background()) {
		t.Fatal("the gate turned a replica into an advertiser")
	}
}

// ADR-0228 Decision 2: an Android till advertises only while the LAN server
// setting is ON; OFF publishes nothing.
func TestGateOnLANServer_WithholdsAdvertisingWhileOff(t *testing.T) {
	inner := func(context.Context) bool { return true }
	if GateOnLANServer(inner, func() bool { return false })(context.Background()) {
		t.Fatal("OFF must not advertise")
	}
	if !GateOnLANServer(inner, func() bool { return true })(context.Background()) {
		t.Fatal("ON must advertise")
	}
	notPrimary := func(context.Context) bool { return false }
	if GateOnLANServer(notPrimary, func() bool { return true })(context.Background()) {
		t.Fatal("ON never advertises a till that is not primary")
	}
	if GateOnLANServer(inner, nil)(context.Background()) {
		t.Fatal("no reader means closed")
	}
}
