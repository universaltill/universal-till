package pages

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/problemclass"
)

// The phone app restarts the till inside one process (a restore, a restart
// from the power panel). A start must read its own database: what an earlier
// database decided in this process says nothing about it (ut-docs#8878).
func TestCheckCurrencyDecimalsAtStart_ForgetsTheEarlierDatabase(t *testing.T) {
	defer httpx.SnapshotStateForTests()()
	t.Cleanup(forgetCurrencyDecimalsForTests)
	forgetCurrencyDecimalsForTests()
	ctx := t.Context()

	_, _, before := newFullAuthDeps(t)
	mustSettle(t, ctx, before, "RWF") // no sales: whole francs

	_, _, restored := newFullAuthDeps(t)
	if err := restored.Settings.Set(ctx, common.KeyCurrency, "RWF"); err != nil {
		t.Fatal(err)
	}
	seedCurrencySale(t, restored, "s1", "RWF", time.Date(2026, 3, 20, 17, 45, 0, 0, time.UTC))
	if err := CheckCurrencyDecimalsAtStart(ctx, restored.Db, restored.Cfg); err != nil {
		t.Fatal(err)
	}
	httpx.InitCurrency("RWF")
	if got := httpx.FormatMoney(150000, "en-GB"); got != "RWF 1,500.00" {
		t.Errorf("the restored till shows %q, want %q", got, "RWF 1,500.00")
	}
	if v, _, _ := restored.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "RWF:2" {
		t.Errorf("stored decision = %q, want %q", v, "RWF:2")
	}
}

// A start that cannot read its database is refused, also when an earlier
// database decided something in this process.
func TestCheckCurrencyDecimalsAtStart_FaultIsRefusedAfterAnEarlierDatabase(t *testing.T) {
	defer httpx.SnapshotStateForTests()()
	t.Cleanup(forgetCurrencyDecimalsForTests)
	forgetCurrencyDecimalsForTests()
	_, _, before := newFullAuthDeps(t)
	mustSettle(t, t.Context(), before, "RWF")

	_, _, restored := newFullAuthDeps(t)
	if err := restored.Settings.Set(t.Context(), common.KeyCurrency, "RWF"); err != nil {
		t.Fatal(err)
	}
	if _, err := restored.Db.Exec(`DROP TABLE sales`); err != nil {
		t.Fatal(err)
	}
	if err := CheckCurrencyDecimalsAtStart(t.Context(), restored.Db, restored.Cfg); err == nil {
		t.Fatal("a start that cannot count the restored sales must be refused, not use the earlier database's decision")
	}
}

// v0.45.1 to v0.46.2 could store "RWF:0" over sales written in hundredths.
// Such a till may since hold sales in whole francs too, so the start changes
// neither the decision nor an amount: it reports an open problem.
func TestCheckCurrencyDecimalsAtStart_ReportsAStoredDecisionThatContradictsOldSales(t *testing.T) {
	const key = "currency.decimals_contradict_sales"
	old := currencyDecimalsFirstBuild.Add(-time.Hour)
	later := currencyDecimalsFirstBuild.Add(time.Hour)
	for _, tc := range []struct {
		name, decision, saleCurrency string
		saleAt                       time.Time
		want                         bool
	}{
		{"old sale, whole francs stored", "RWF:0", "RWF", old, true},
		{"old sale, currency typed in lower case", "RWF:0", " rwf ", old, true},
		{"old sale, three decimals stored", "KWD:3", "KWD", old, true},
		{"old sale, earlier decimals stored", "RWF:2", "RWF", old, false},
		{"only later sales", "RWF:0", "RWF", later, false},
		{"old sale in another currency", "RWF:0", "GBP", old, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer httpx.SnapshotStateForTests()()
			t.Cleanup(forgetCurrencyDecimalsForTests)
			t.Cleanup(func() { logging.ResolveProblems(key) })
			forgetCurrencyDecimalsForTests()
			ctx := context.Background()
			code, _, _ := strings.Cut(tc.decision, ":")
			_, _, d := newFullAuthDeps(t)
			for k, v := range map[string]string{common.KeyCurrency: code, common.KeyCurrencyDecimalsInForce: tc.decision} {
				if err := d.Settings.Set(ctx, k, v); err != nil {
					t.Fatal(err)
				}
			}
			seedCurrencySale(t, d, "s1", tc.saleCurrency, tc.saleAt)
			// A problem left by the database before a restore must not stay.
			logging.L().WarnProblemf(key, "left by the earlier database")

			if err := CheckCurrencyDecimalsAtStart(ctx, d.Db, d.Cfg); err != nil {
				t.Fatalf("the till must still start: %v", err)
			}
			var open []string
			for _, p := range logging.OpenProblems(time.Now(), 0) {
				if p.Key != key {
					continue
				}
				open = append(open, p.Msg)
				// The back office shows an owner this reason and next step,
				// not the raw line: it must say what to do.
				if tc.want {
					if c := problemclass.Classify(p); c.Known != "currency_decimals" || c.NextKey != "backoffice.problems.currency_decimals.next" {
						t.Errorf("the back office shows known=%q next=%q, want the currency_decimals texts", c.Known, c.NextKey)
					}
				}
			}
			switch {
			case tc.want && (len(open) != 1 || !strings.Contains(open[0], "older sales in "+code)):
				t.Errorf("open problems = %q, want one that names the older %s sales", open, code)
			case !tc.want && len(open) != 0:
				t.Errorf("open problems = %q, want none", open)
			}
			if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != tc.decision {
				t.Errorf("stored decision changed to %q, want %q", v, tc.decision)
			}
			var total int64
			if err := d.Db.QueryRow(`SELECT total FROM sales WHERE id = 's1'`).Scan(&total); err != nil || total != 150000 {
				t.Errorf("stored amount = %d (err=%v), want 150000", total, err)
			}
		})
	}
}

func seedCurrencySale(t *testing.T, d *common.Deps, id, currency string, at time.Time) {
	t.Helper()
	if _, err := d.Db.Exec(`INSERT INTO sales (id, receipt_no, status, currency, subtotal, total, created_at) VALUES (?, ?, 'completed', ?, 150000, 150000, ?)`,
		id, "R-"+id, currency, at.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}
