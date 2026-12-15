package data

import (
	"encoding/json"
	"testing"

	"github.com/universaltill/universal-till/internal/money"
)

func TestDisplayNet_Table_7774(t *testing.T) {
	cases := []struct {
		name     string
		net, tax int64
		want     int64
	}{
		{"AC1 inclusive no refunds", 19500, 3254, 16246},
		{"AC5 refund tax deducted", 10800, 1800, 9000},
		{"AC6 exclusive 10000 + 20pc", 12000, 2000, 10000},
		{"AC7 discount not double counted", 5000, 833, 4167},
		{"AC12 negative", -100, -17, -83},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := (EODReport{Net: c.net, TaxNet: c.tax}).DisplayNet(); got != money.FromMinor(c.want) {
				t.Fatalf("EODReport.DisplayNet = %v, want %d", got, c.want)
			}
			if got := (XReport{Net: money.FromMinor(c.net), Tax: money.FromMinor(c.tax)}).DisplayNet(); got != money.FromMinor(c.want) {
				t.Fatalf("XReport.DisplayNet = %v, want %d", got, c.want)
			}
		})
	}
}

func TestDisplayNet_ArchivedPre7774JSON(t *testing.T) {
	var rep EODReport
	js := `{"day":"2026-01-01","gross":19500,"refund_total":0,"net":19500,"tax_net":3254}`
	if err := json.Unmarshal([]byte(js), &rep); err != nil {
		t.Fatal(err)
	}
	if got := rep.DisplayNet(); got != money.FromMinor(16246) {
		t.Fatalf("DisplayNet = %v, want 16246", got)
	}
}
