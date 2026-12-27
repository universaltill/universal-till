package pages

import (
	"encoding/json"
	"strings"
	"testing"
)

// The gift voucher overview in my. (ut-docs#8963, #3384).

func TestVoucherReport8963_NoFullNumberAndNoHolder(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	for _, q := range []string{
		`INSERT INTO vouchers (id, holder_label, original_amount, balance, currency, status) VALUES ('GV-SECRET-9876', 'A Holder', 5000, 1250, 'EUR', 'active')`,
		`INSERT INTO vouchers (id, original_amount, balance, currency, status) VALUES ('GV-SECRET-1111', 2000, 0, 'EUR', 'redeemed')`,
	} {
		if _, err := d.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	b, err := json.Marshal(remoteVouchersReport(t.Context(), d))
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); strings.Contains(s, "SECRET") || strings.Contains(s, "Holder") {
		t.Fatalf("a full number or a holder leaves the till: %s", s)
	}
	var out struct {
		Total int
		Items []struct {
			Last4        string `json:"last4"`
			BalanceMinor int64  `json:"balance_minor"`
			Status       string
		}
	}
	if err := json.Unmarshal(b, &out); err != nil || out.Total != 2 || len(out.Items) != 2 {
		t.Fatalf("%s %v", b, err)
	}
	for _, v := range out.Items {
		if v.Last4 == "9876" && (v.BalanceMinor != 1250 || v.Status != "active") {
			t.Errorf("%+v", v)
		}
	}
}
