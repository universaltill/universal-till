package data

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// ut-docs#7320: ManagedPayees issues a constant number of statements.

func countedManagedPayees(t *testing.T, name string, n int) int64 {
	t.Helper()
	ctx := context.Background()
	path := testsupport.MigratedDBFile(t, name)
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	ar := NewAuthRepo(d.DB)
	for i := 0; i < n; i++ {
		id, _, err := ar.EnsurePayee(ctx, fmt.Sprintf("Worker %03d", i))
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, d, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES(?,'tip','',?,100,?,'')`,
			fmt.Sprintf("wa%d", i), id, time.Now().UTC().Format(time.RFC3339))
	}
	// A retired row with a kept mark, so the old per-row path took its 3rd query.
	mustExec(t, d, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('ret1','payee:old~ret1','Old','payee',0)`)
	mustExec(t, d, `INSERT INTO payee_kept_local(user_id) VALUES('ret1')`)

	var stmts int64
	counted := openCountingConnMatching(t, path, &stmts, "SELECT")
	got, err := NewAuthRepo(counted).ManagedPayees(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != n+1 {
		t.Fatalf("got %d payees, want %d", len(got), n+1)
	}
	return stmts
}

func TestManagedPayees_ConstantQueries(t *testing.T) {
	one := countedManagedPayees(t, "one.db", 1)
	many := countedManagedPayees(t, "many.db", 50)
	if one != many {
		t.Fatalf("statements grew with payees: N=1 -> %d, N=50 -> %d", one, many)
	}
	if many > 3 {
		t.Fatalf("ManagedPayees used %d statements, want <= 3", many)
	}
}

func TestManagedPayees_FlagsMatchPerRow(t *testing.T) {
	ctx := context.Background()
	d := openMigratedDB(t, "flags.db")
	ar := NewAuthRepo(d.DB)
	now := time.Now().UTC().Format(time.RFC3339)
	alloc := func(table, id, cashier string) {
		extra := ""
		if table == "worker_allocations_archive" {
			extra = ", reset_batch_id"
		}
		vals := "?,'tip','',?,100,?,''"
		if extra != "" {
			vals += ",'b1'"
		}
		mustExec(t, d, `INSERT INTO `+table+`(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note`+extra+`) VALUES(`+vals+`)`, id, cashier, now)
	}
	mustExec(t, d, `INSERT INTO reset_batches(id,created_at) VALUES('b1',?)`, now)
	none, _, _ := ar.EnsurePayee(ctx, "None")
	live, _, _ := ar.EnsurePayee(ctx, "Live")
	arch, _, _ := ar.EnsurePayee(ctx, "Arch")
	both, _, _ := ar.EnsurePayee(ctx, "Both")
	alloc("worker_allocations", "a1", live)
	alloc("worker_allocations_archive", "a2", arch)
	alloc("worker_allocations", "a3", both)
	alloc("worker_allocations_archive", "a4", both)
	mustExec(t, d, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('retm','payee:k~retm','RetM','payee',0),('retu','payee:k2~retu','RetU','payee',0)`)
	mustExec(t, d, `INSERT INTO payee_kept_local(user_id) VALUES('retm')`)
	mustExec(t, d, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('gone','payee:~gone','~gone','payee',0)`)

	got, err := ar.ManagedPayees(ctx)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]ManagedPayee{}
	for _, p := range got {
		by[p.ID] = p
	}
	if _, ok := by["gone"]; ok {
		t.Fatal("a removed payee must not be listed")
	}
	if len(by) != 6 {
		t.Fatalf("got %d rows, want 6", len(by))
	}
	for _, id := range []string{none, live, arch, both, "retm", "retu"} {
		p, ok := by[id]
		if !ok {
			t.Fatalf("%s missing", id)
		}
		wantNamed, err := payeeNamedByLedgerDB(ctx, d.DB, id)
		if err != nil {
			t.Fatal(err)
		}
		wantKept, err := ar.PayeeKeptLocal(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if p.HasPayouts != wantNamed || p.KeptLocal != (IsRetiredPayee(p.UserRow) && wantKept) || p.Retired != IsRetiredPayee(p.UserRow) {
			t.Errorf("%s: got %+v, per-row named=%v kept=%v", id, p, wantNamed, wantKept)
		}
	}
	if !by["retm"].KeptLocal || by["retu"].KeptLocal || !by[both].HasPayouts || by[none].HasPayouts || !by[arch].HasPayouts {
		t.Errorf("unexpected flags: %+v", by)
	}
}
