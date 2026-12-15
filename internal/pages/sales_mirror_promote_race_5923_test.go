package pages

import (
	"database/sql"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#5923: the promote commits between the pull's fetch and its apply.
// The page is refused in its own transaction, the pull stops quietly, and
// neither the adopted copy nor the promoted till's own sales move.

func dump5923(t *testing.T, db *sql.DB) string {
	t.Helper()
	var out []string
	for _, tb := range []string{"sales", "sale_lines", "payments", "mirror_sales", "mirror_sale_lines", "mirror_payments",
		"mirror_closes", "mirror_sale_arrivals", "mirror_state"} {
		rows, err := db.Query(`SELECT * FROM ` + tb)
		if err != nil {
			t.Fatalf("dump %s: %v", tb, err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprintf("%s %v", tb, vals))
		}
		rows.Close()
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func TestSalesMirrorPromoteRace_5923(t *testing.T) {
	for _, kind := range []string{"feed", "state"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			shop := newMirrorShop(t, "B")
			shop.enable()
			b := shop.tills["B"]
			ctx := t.Context()
			y := shop.sell(shop.main, 300)
			shop.sell(shop.main, 100)
			shop.pull(b)
			shop.assertCopyEqualsMain(b)

			// New old-main activity B has not pulled: a sale X and a void of Y.
			x := shop.sell(shop.main, 200)
			if err := data.NewPOSRepo(shop.main.d.Db).UpdateSaleStatus(ctx, nil, y, "completed", "voided"); err != nil {
				t.Fatal(err)
			}
			if kind == "state" {
				st, err := data.NewSalesMirrorRepo(b.d.Db).State(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := data.NewSalesMirrorRepo(b.d.Db).StartResync(ctx, st.Epoch); err != nil {
					t.Fatal(err)
				}
			}

			var once sync.Once
			var snap string
			shop.onCopyRequest = func(*http.Request) {
				once.Do(func() {
					promote(t, b)
					snap = dump5923(t, b.d.Db)
				})
			}
			shop.copyRequests.Store(0)
			shop.pull(b)

			if snap == "" {
				t.Fatal("the promote hook never ran")
			}
			if got := dump5923(t, b.d.Db); got != snap {
				t.Fatalf("B changed after the promote:\nbefore:\n%s\nafter:\n%s", snap, got)
			}
			var status string
			if err := b.d.Db.QueryRow(`SELECT status FROM sales WHERE id = ?`, y).Scan(&status); err != nil || status != "completed" {
				t.Fatalf("sale Y status = %q (%v), want completed", status, err)
			}
			if n := harnessCount(t, b.d.Db, `SELECT COUNT(*) FROM sales WHERE id = ?`, x); n != 0 {
				t.Fatalf("sale X reached B's sales after the promote")
			}
			st := shop.puller(b).Status(ctx)
			if st.LastError != "" {
				t.Errorf("LastError = %q, want empty", st.LastError)
			}
			if st.State != "off" {
				t.Errorf("State = %q, want off", st.State)
			}
			if st.Lag != 0 || st.HeadSeq != 0 {
				t.Errorf("Lag = %d, HeadSeq = %d after the promote, want 0, 0 (ut-docs#8293)", st.Lag, st.HeadSeq)
			}
			if n := shop.copyRequests.Load(); n != 1 {
				t.Errorf("copyRequests = %d, want 1", n)
			}
			// A forced resume of the adoption changes nothing either.
			if err := b.d.Settings.Set(ctx, salesMirrorAdoptPendingKey, "1"); err != nil {
				t.Fatal(err)
			}
			resumeSalesMirrorAdoption(ctx, b.d)
			if err := b.d.Settings.Set(ctx, salesMirrorAdoptPendingKey, ""); err != nil {
				t.Fatal(err)
			}
			if got := dump5923(t, b.d.Db); got != snap {
				t.Fatalf("B changed after a forced adoption resume:\nbefore:\n%s\nafter:\n%s", snap, got)
			}
		})
	}
}
