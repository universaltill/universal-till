package data

import (
	"strconv"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// Every sale asks which order numbers are free. With the whole block in the
// list SQLite chose the index on status and read every completed sale the shop
// ever made: half a second per sale with 200,000 sales.
func TestDisplayNoHeldBlock_DoesNotReadEverySale(t *testing.T) {
	dbo, err := db.Open(testsupport.MigratedDBFile(t, "plan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbo.Close()
	var block []string
	for n := 1; n < 100; n++ {
		block = append(block, "'"+strconv.Itoa(n)+"'")
	}
	var plan string
	rows, err := dbo.Query("EXPLAIN QUERY PLAN "+heldBySaleSQL(strings.Join(block, ",")), "2026-12-26T21:20:43Z")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + "; "
	}
	if !strings.Contains(plan, "idx_sales_display_no (display_no=? AND created_at>?)") {
		t.Errorf("plan: %s", plan)
	}
}
