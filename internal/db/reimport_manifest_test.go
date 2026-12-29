package db

import (
	"database/sql"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
)

// ut-docs#8154 (ADR-0257 decision 2): the reimport manifest names every table
// of this build's schema, with a class, its money columns and a parents-first
// order. These tests are the completeness gate: a migration that adds, drops or
// renames a table fails here until reimport_manifest.go follows.

const manifestFix = "add it to reimportManifest in internal/db/reimport_manifest.go with a class (rules in its doc comment), after its foreign-key parents"

type manifestCol struct{ name, typ string }

func schemaTables(t *testing.T, d *sql.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func schemaCols(t *testing.T, d *sql.DB, table string) []manifestCol {
	t.Helper()
	rows, err := d.Query(`SELECT name, type FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []manifestCol
	for rows.Next() {
		var c manifestCol
		if err := rows.Scan(&c.name, &c.typ); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func freshSchema(t *testing.T) *sql.DB {
	t.Helper()
	return openTest(t, testDBPath(t)).DB
}

func manifestIndex() map[string]int {
	idx := map[string]int{}
	for i, e := range reimportManifest {
		idx[e.name] = i
	}
	return idx
}

func TestReimportManifest_CoversEverySchemaTable(t *testing.T) {
	idx := manifestIndex()
	var missing []string
	for _, n := range schemaTables(t, freshSchema(t)) {
		if _, ok := idx[n]; !ok {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("tables missing from the reimport manifest: %s\nTo fix: %s", strings.Join(missing, ", "), manifestFix)
	}
}

func TestReimportManifest_NoStaleEntries(t *testing.T) {
	have := map[string]bool{}
	for _, n := range schemaTables(t, freshSchema(t)) {
		have[n] = true
	}
	for _, e := range reimportManifest {
		if !have[e.name] {
			t.Errorf("manifest entry %q is not a table of this build's schema: remove or rename it in internal/db/reimport_manifest.go", e.name)
		}
	}
}

func TestReimportManifest_NoDuplicatesAndValidClass(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range reimportManifest {
		if seen[e.name] {
			t.Errorf("duplicate manifest entry %q", e.name)
		}
		seen[e.name] = true
		switch e.class {
		case classImmutable, classMutable, classDerived, classSecret:
		default:
			t.Errorf("%s: class %q is not one of immutable, mutable, derived, secret", e.name, e.class)
		}
		if e.keptFromBuild && e.class != classDerived {
			t.Errorf("%s: keptFromBuild is only for derived tables", e.name)
		}
	}
}

func TestReimportManifest_OrderParentsFirst(t *testing.T) {
	d := freshSchema(t)
	idx := manifestIndex()
	// Self-references cannot be ordered; a new one must be reviewed here.
	wantSelf := []string{"categories", "invoices", "sale_lines"}
	var gotSelf []string
	for _, e := range reimportManifest {
		rows, err := d.Query(`SELECT "table" FROM pragma_foreign_key_list(?)`, e.name)
		if err != nil {
			t.Fatal(err)
		}
		self := false
		for rows.Next() {
			var parent string
			if err := rows.Scan(&parent); err != nil {
				t.Fatal(err)
			}
			if parent == e.name {
				self = true
				continue
			}
			pi, ok := idx[parent]
			if !ok {
				t.Errorf("%s: foreign-key parent %q is not in the manifest", e.name, parent)
				continue
			}
			if pi >= idx[e.name] {
				t.Errorf("%s (position %d) comes before its parent %s (position %d): parents first", e.name, idx[e.name], parent, pi)
			}
		}
		rows.Close()
		if self {
			gotSelf = append(gotSelf, e.name)
		}
	}
	sort.Strings(gotSelf)
	if !reflect.DeepEqual(gotSelf, wantSelf) {
		t.Fatalf("tables with a self-referencing foreign key = %v, want %v: review the new one, then update this list", gotSelf, wantSelf)
	}
}

// The exact immutable set: the card's evidence list (ut-docs#8154) plus the 13
// tables immutable before the manifest. A table enters or leaves it only by a
// reviewed change to this literal.
var wantImmutable = []string{
	// the 13 immutable before the manifest
	"sales", "sale_lines", "payments", "sale_charges", "sale_discounts", "sale_line_modifiers",
	"sale_links", "tax_codes", "payment_leg_journal", "fiscal_tse_signatures",
	"fiscal_device_receipts", "refund_leg_refunds", "voucher_transactions",
	// refunds, tax, receipts, Z reports, fiscal journals, number series, audit
	"refund_attempts", "refund_leg_choices", "invoices", "fiscal_receipt_evidence", "report_archive",
	"fiscal_tse_reconciled_signatures", "fiscal_sign_starts", "fiscal_sign_journal", "fiscal_order_starts",
	"fiscal_signing_outages", "fiscal_other_receipts", "fiscal_cashier_numbers", "number_series", "order_no_issued", "audit_log",
	// reset archive
	"reset_batches", "age_verifications_archive", "cleared_baskets_archive", "held_sales_archive",
	"invoices_archive", "no_sale_events_archive", "payments_archive", "sale_charges_archive",
	"sale_discounts_archive", "sale_line_modifiers_archive", "sale_lines_archive",
	"sale_links_archive", "sales_archive", "shifts_archive", "shrinkage_events_archive",
	"stock_movements_archive", "worker_allocations_archive", "yuzde_usulu_pool_collections_archive",
}

func TestReimportManifest_ImmutableExactSet(t *testing.T) {
	if len(wantImmutable) != 46 {
		t.Fatalf("literal list has %d tables, want 46", len(wantImmutable))
	}
	got := manifestNames(classImmutable)
	want := append([]string(nil), wantImmutable...)
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("immutable tables = %v, want exactly %v: moving a table into or out of immutable is a reviewed change", got, want)
	}
}

func TestReimportManifest_SecretTables(t *testing.T) {
	want := []string{"card_reader_credentials", "customer_erasure_hashes", "customer_import_salt",
		"pending_pairings", "plugin_settings", "plugin_storage", "sessions", "settings", "tables", "tills", "users"}
	got := manifestNames(classSecret)
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("secret tables = %v, want %v", got, want)
	}
}

// Columns that look like money by name but are not an amount in minor units.
var notMoney = map[string]string{
	"sales.tax_inclusive":                       "flag",
	"sales_archive.tax_inclusive":               "flag",
	"sales.service_charge_tax_basis_bp":         "basis-point rate",
	"sales_archive.service_charge_tax_basis_bp": "basis-point rate",
	"sale_lines.tax_rate_bp":                    "basis-point rate",
	"sale_lines_archive.tax_rate_bp":            "basis-point rate",
	"sale_charges.tax_basis_bp":                 "basis-point rate",
	"sale_charges_archive.tax_basis_bp":         "basis-point rate",
	"sale_discounts.value":                      "kind-dependent: percent in basis points or an amount, by type",
	"sale_discounts_archive.value":              "kind-dependent: percent in basis points or an amount, by type",
	"promotions.value":                          "kind-dependent: percent in basis points or an amount, by type",
	"mirror_sale_discounts.value":               "kind-dependent: percent in basis points or an amount, by type",
	"mirror_sale_lines.tax_rate_bp":             "basis-point rate",
	"mirror_sale_charges.tax_basis_bp":          "basis-point rate",
	"mirror_sales.service_charge_tax_basis_bp":  "basis-point rate",
	"channel_order_lines.tax_bp":                "basis-point rate",
	"channel_order_lines.tax_included":          "flag",
	"channel_orders.shipping_tax_bp":            "basis-point rate",
	"channel_orders.shipping_tax_included":      "flag",
	"channel_orders.total_mismatch":             "flag",
	"country_settings.tax_rate_bp":              "basis-point rate",
	"country_settings.tax_inclusive":            "flag",
	"items.net_quantity_value":                  "quantity of the net content, not an amount",
}

var moneyNameRe = regexp.MustCompile(`(minor|amount|total|price|tax|subtotal|balance|fee|tip|change|cash|float|rounding|discount|cost)`)

func TestReimportManifest_MoneyColumns(t *testing.T) {
	d := freshSchema(t)
	for _, e := range reimportManifest {
		cols := map[string]string{}
		for _, c := range schemaCols(t, d, e.name) {
			cols[c.name] = strings.ToUpper(c.typ)
		}
		listed := map[string]bool{}
		for _, m := range e.money {
			listed[m] = true
			typ, ok := cols[m]
			if !ok {
				t.Errorf("%s.%s is listed as money but is not a column", e.name, m)
			} else if typ != "INTEGER" {
				t.Errorf("%s.%s is listed as money but is declared %q, want INTEGER (minor units)", e.name, m, typ)
			}
			if why, bad := notMoney[e.name+"."+m]; bad {
				t.Errorf("%s.%s is both money and in notMoney (%s)", e.name, m, why)
			}
		}
		for c, typ := range cols {
			if typ == "INTEGER" && moneyNameRe.MatchString(c) && !listed[c] {
				if _, ok := notMoney[e.name+"."+c]; !ok {
					t.Errorf("%s.%s looks like money: list it in the manifest, or add it to notMoney with a reason", e.name, c)
				}
			}
		}
	}
	for k := range notMoney {
		parts := strings.SplitN(k, ".", 2)
		if _, ok := manifestLookup(parts[0]); !ok {
			t.Errorf("notMoney names %s, not in the manifest", k)
		}
	}
	for _, p := range perDay {
		e, ok := manifestLookup(p.table)
		if !ok {
			t.Errorf("perDay table %s is not in the manifest", p.table)
			continue
		}
		for _, s := range p.sums {
			found := false
			for _, m := range e.money {
				found = found || m == s
			}
			if !found {
				t.Errorf("perDay sums %s.%s, which the manifest does not list as money", p.table, s)
			}
		}
	}
}

var (
	manifestOnce   sync.Once
	manifestByName map[string]manifestEntry
)

// manifestLookup returns the entry of a table (test-only until T5b #8155 reads it).
func manifestLookup(name string) (manifestEntry, bool) {
	manifestOnce.Do(func() {
		manifestByName = make(map[string]manifestEntry, len(reimportManifest))
		for _, e := range reimportManifest {
			manifestByName[e.name] = e
		}
	})
	e, ok := manifestByName[name]
	return e, ok
}

func TestReimportManifest_DerivedVarsAndLookup(t *testing.T) {
	if !reflect.DeepEqual(immutableTables, manifestNames(classImmutable)) {
		t.Fatal("immutableTables is not the manifest's immutable set")
	}
	if len(keptFromBuild) != 2 || !keptFromBuild["schema_migrations"] || !keptFromBuild["schema_lineage"] {
		t.Fatalf("keptFromBuild = %v, want schema_migrations and schema_lineage", keptFromBuild)
	}
	if _, ok := manifestLookup("no_such_table"); ok {
		t.Fatal("an unknown table must return ok=false")
	}
	if e, ok := manifestLookup("sales"); !ok || e.class != classImmutable {
		t.Fatalf("sales = %+v, %v", e, ok)
	}
	// the returned list is a copy
	a := manifestNames(classImmutable)
	a[0] = "x"
	if manifestNames(classImmutable)[0] == "x" {
		t.Fatal("manifestNames hands out its own storage")
	}
}

// overrides for columns with CHECK constraints: table.column -> value.
var roundTripOverride = map[string]any{
	"worker_allocations_archive.source_type":   "tip",
	"invoices.kind":                            "invoice",
	"fiscal_other_receipts.kind":               "start",
	"stock_movements_archive.variant_id":       nil,
	"sale_lines_archive.variant_id":            nil,
	"sale_lines.variant_id":                    nil,
	"invoices_archive.kind":                    "invoice",
	"payment_leg_journal.state":                "asked",
	"fiscal_sign_journal.state":                "signed_no_sale",
	"age_verifications_archive.outcome":        "accepted",
	"shrinkage_events_archive.reason_category": "void",
	"voucher_transactions.type":                "issue",
	"sales.tax_inclusive":                      1,
	"sales_archive.tax_inclusive":              1,
	"sales.test_mode":                          1,
	"report_archive.test_mode":                 1,
}

// seedImmutableRows puts one row in every immutable table; salt keeps the
// keys of two seedings apart (a row seeded with another salt never collides).
func seedImmutableRows(t *testing.T, d *sql.DB, tag string, salt int) {
	t.Helper()
	for _, n := range manifestNames(classImmutable) {
		var cols, marks []string
		var args []any
		for i, c := range schemaCols(t, d, n) {
			var v any
			switch up := strings.ToUpper(c.typ); {
			case up == "INTEGER":
				v = salt + i
			case up == "REAL":
				v = 1.5
			case up == "BLOB":
				v = []byte{1, 2, 3}
			default:
				v = fmt.Sprintf("%s-%s-%d", tag, c.name, i)
			}
			if o, ok := roundTripOverride[n+"."+c.name]; ok {
				v = o
			}
			cols = append(cols, `"`+c.name+`"`)
			marks = append(marks, "?")
			args = append(args, v)
		}
		if _, err := d.Exec(`INSERT INTO "`+n+`" (`+strings.Join(cols, ",")+`) VALUES (`+strings.Join(marks, ",")+`)`, args...); err != nil {
			t.Fatalf("seed immutable table %s: %v (add a roundTripOverride for its CHECK constraint)", n, err)
		}
	}
}

// ADR-0257 d9: a shop holding a row in every immutable table survives the
// repair byte for byte, and the candidate check accepts the result.
func TestReimportManifest_ImmutableRoundTrip(t *testing.T) {
	srcPath := testDBPath(t)
	src := openTest(t, srcPath)
	if _, err := src.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	seedImmutableRows(t, src.DB, "src", 100)
	if _, err := src.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}

	fresh, err := openRaw(testDBPath(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fresh.Close() })
	if err := fresh.migrate(); err != nil {
		t.Fatal(err)
	}
	// A row only the target holds, in every immutable table: the repair must
	// delete it (byte-for-byte copy), which INSERT OR REPLACE would not.
	if _, err := fresh.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	seedImmutableRows(t, fresh.DB, "tgt", 5000)
	if err := reimport(fresh.DB, srcPath); err != nil {
		t.Fatalf("reimport: %v", err)
	}
	if err := verifyAgainst(fresh.DB, srcPath); err != nil {
		t.Fatalf("verifyAgainst: %v", err)
	}
	if _, err := fresh.Exec(`ATTACH DATABASE ? AS old`, srcPath); err != nil {
		t.Fatal(err)
	}
	for _, n := range manifestNames(classImmutable) {
		for _, q := range []string{
			`SELECT COUNT(*) FROM (SELECT * FROM main."%s" EXCEPT SELECT * FROM old."%s")`,
			`SELECT COUNT(*) FROM (SELECT * FROM old."%s" EXCEPT SELECT * FROM main."%s")`,
		} {
			var c int
			if err := fresh.QueryRow(fmt.Sprintf(q, n, n)).Scan(&c); err != nil {
				t.Fatalf("%s: %v", n, err)
			}
			if c != 0 {
				t.Errorf("immutable table %s differs after the repair (%d rows)", n, c)
			}
		}
		var rows int
		if err := fresh.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM main."%s"`, n)).Scan(&rows); err != nil || rows == 0 {
			t.Errorf("immutable table %s has %d rows after the repair (err %v)", n, rows, err)
		}
	}
}
