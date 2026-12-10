package data

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// ut-docs#8080 slice 2 (ADR-0204): sales / report_archive carry a test_mode
// stamp written at creation from the till's cached entitlement.test_shop.

func TestInsertSale_StampsTestMode(t *testing.T) {
	for _, c := range []struct {
		name  string
		set   bool
		value string
		want  int
	}{
		{"absent", false, "", 0},
		{"false", true, "false", 0},
		{"upper TRUE", true, "TRUE", 0},
		{"one", true, "1", 0},
		{"empty", true, "", 0},
		{"true", true, "true", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := openBatch8DB(t, "stamp_"+strings.ReplaceAll(c.name, " ", "_")+".db")
			repo := NewPOSRepo(d.DB)
			if c.set {
				mustExec(t, d, `INSERT INTO settings (key, value) VALUES ('entitlement.test_shop', ?)`, c.value)
			}
			seedBatch8Sale(t, d, repo, "s1", "R1", "2020-01-01T10:00:00Z")
			var got int
			if err := d.DB.QueryRow(`SELECT test_mode FROM sales WHERE id='s1'`).Scan(&got); err != nil {
				t.Fatalf("test_mode must be written non-NULL: %v", err)
			}
			if got != c.want {
				t.Fatalf("test_mode = %d, want %d", got, c.want)
			}
		})
	}
}

func TestArchiveReport_StampsTestMode(t *testing.T) {
	for _, closed := range []bool{false, true} {
		for _, flag := range []string{"", "true"} {
			name := "legacy"
			if closed {
				name = "closedAt"
			}
			t.Run(name+"/"+flag, func(t *testing.T) {
				d := openBatch8DB(t, "arch_"+name+flag+".db")
				repo := NewPOSRepo(d.DB)
				if flag != "" {
					mustExec(t, d, `INSERT INTO settings (key, value) VALUES ('entitlement.test_shop', ?)`, flag)
				}
				var at time.Time
				if closed {
					at = time.Now().UTC().Add(-48 * time.Hour)
				}
				for i, period := range []string{"p1", "p2"} {
					if closed {
						at = at.Add(24 * time.Hour)
					}
					if _, err := repo.ArchiveReport(context.Background(), "eod", period, []byte(`{}`), "R1", "R9", at); err != nil {
						t.Fatal(err)
					}
					var tm, z int
					var first, last string
					if err := d.DB.QueryRow(`SELECT test_mode, z_number, first_receipt, last_receipt FROM report_archive WHERE period=?`, period).Scan(&tm, &z, &first, &last); err != nil {
						t.Fatalf("%s: %v", period, err)
					}
					want := 0
					if flag == "true" {
						want = 1
					}
					if tm != want || z != i+1 || first != "R1" || last != "R9" {
						t.Fatalf("%s: test_mode=%d z=%d first=%q last=%q; want %d,%d,R1,R9", period, tm, z, first, last, want, i+1)
					}
				}
			})
		}
	}
}

func TestGetSaleDetail_TestModeTriState(t *testing.T) {
	d := openBatch8DB(t, "detail_tri.db")
	repo := NewPOSRepo(d.DB)
	for i, v := range []string{"NULL", "0", "1"} {
		id := string(rune('a' + i))
		seedBatch8Sale(t, d, repo, "s-"+id, "R-"+id, "2020-01-01T10:00:00Z")
		mustExec(t, d, `UPDATE sales SET test_mode = `+v+` WHERE id = ?`, "s-"+id)
	}
	ctx := context.Background()
	for receipt, want := range map[string]string{"R-a": "nil", "R-b": "false", "R-c": "true"} {
		det, ok, err := repo.GetSaleDetail(ctx, receipt)
		if err != nil || !ok {
			t.Fatalf("%s: %v %v", receipt, ok, err)
		}
		got := "nil"
		if det.TestMode != nil {
			got = map[bool]string{true: "true", false: "false"}[*det.TestMode]
		}
		if got != want {
			t.Errorf("%s: TestMode = %s, want %s", receipt, got, want)
		}
		byID, ok, err := repo.GetSaleDetailByID(ctx, "s-"+strings.ToLower(receipt[2:]))
		if err != nil || !ok {
			t.Fatalf("by id %s: %v %v", receipt, ok, err)
		}
		if (byID.TestMode == nil) != (det.TestMode == nil) {
			t.Errorf("%s: GetSaleDetailByID disagrees", receipt)
		}
		b, _ := json.Marshal(det)
		if strings.Contains(string(b), "test_mode") {
			t.Errorf("%s: test_mode leaked to the LAN journal wire: %s", receipt, b)
		}
	}
}

func TestArchivedReportRow_TestModeTriState(t *testing.T) {
	d := openBatch8DB(t, "report_tri.db")
	repo := NewPOSRepo(d.DB)
	mustExec(t, d, `INSERT INTO report_archive (id, kind, period, content_json, test_mode) VALUES ('rn','eod','pn','{}',NULL),('rf','eod','pf','{}',0),('rt','eod','pt','{}',1)`)
	ctx := context.Background()
	want := map[string]string{"pn": "nil", "pf": "false", "pt": "true"}
	str := func(b *bool) string {
		if b == nil {
			return "nil"
		}
		return map[bool]string{true: "true", false: "false"}[*b]
	}
	for p, w := range want {
		a, ok, err := repo.GetArchivedReport(ctx, "eod", p)
		if err != nil || !ok {
			t.Fatal(p, ok, err)
		}
		if str(a.TestMode) != w {
			t.Errorf("GetArchivedReport %s = %s, want %s", p, str(a.TestMode), w)
		}
	}
	list, err := repo.ListArchivedReports(ctx, 10)
	if err != nil || len(list) != 3 {
		t.Fatal(len(list), err)
	}
	for _, a := range list {
		if str(a.TestMode) != want[a.Period] {
			t.Errorf("ListArchivedReports %s = %s", a.Period, str(a.TestMode))
		}
	}
	rng, err := repo.ArchivedReportsInRange(ctx, "2000-01-01", "2100-01-01")
	if err != nil || len(rng) != 3 {
		t.Fatal(len(rng), err)
	}
	for _, a := range rng {
		if str(a.TestMode) != want[a.Period] {
			t.Errorf("ArchivedReportsInRange %s = %s", a.Period, str(a.TestMode))
		}
	}
}
