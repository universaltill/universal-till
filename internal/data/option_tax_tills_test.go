package data

import (
	"context"
	"testing"
	"time"
)

// Which additional tills would charge the item's tax code although an option
// has its own.
func TestOptionTaxTills(t *testing.T) {
	ctx := context.Background()
	db := openMigratedDB(t, "option-tax-tills").DB
	tills := NewTillsRepo(db)
	now := time.Now()
	add := func(name string, seen time.Duration, caps ...string) string {
		t.Helper()
		id, err := tills.InsertTill(ctx, name, "hash-"+name)
		if err != nil {
			t.Fatal(err)
		}
		if seen >= 0 {
			if _, err := db.Exec(`UPDATE tills SET last_seen_at = ? WHERE id = ?`, now.Add(-seen).UTC().Format(time.RFC3339), id); err != nil {
				t.Fatal(err)
			}
			if err := tills.RecordTillCapabilities(ctx, id, caps, now); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	day := 24 * time.Hour
	add("Bar", time.Minute, OrderNoLocationCap, OptionTaxCodeCap)
	old := add("Terrace", time.Minute, OrderNoLocationCap)
	add("Joining", -1)
	gone := add("Cellar", 40*day)
	quiet := add("Festival", 40*day, OptionTaxCodeCap)
	names := func() (block, warn string) {
		t.Helper()
		list, err := tills.OptionTaxTills(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range list {
			block += x.Name + ";"
			if x.Silent {
				block += "silent;"
			}
			if x.Old {
				warn += x.Name + ";"
			}
		}
		return block, warn
	}
	if b, w := names(); b != "Cellar;silent;Festival;silent;Joining;Terrace;" || w != "Cellar;Joining;Terrace;" {
		t.Fatalf("block %q, warn %q", b, w)
	}

	// Only a till that has been silent for long can be confirmed as unused.
	if ok, err := tills.ConfirmTillUnused(ctx, old, now); err != nil || ok {
		t.Fatalf("a till in use was confirmed as unused: %v %v", ok, err)
	}
	for _, id := range []string{gone, quiet} {
		if ok, err := tills.ConfirmTillUnused(ctx, id, now); err != nil || !ok {
			t.Fatalf("confirm %s: %v %v", id, ok, err)
		}
	}
	if b, w := names(); b != "Joining;Terrace;" || w != "Joining;Terrace;" {
		t.Fatalf("after confirming: block %q, warn %q", b, w)
	}

	// It is used after all: the confirmation ends.
	if _, err := db.Exec(`UPDATE tills SET last_seen_at = ? WHERE id = ?`, now.Add(time.Hour).UTC().Format(time.RFC3339), gone); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if b, w := names(); b != "Cellar;Joining;Terrace;" || w != "Cellar;Joining;Terrace;" {
		t.Fatalf("back again: block %q, warn %q", b, w)
	}
}
