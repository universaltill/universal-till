package pages

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/notify"
)

// Alerts in my. (ut-docs#3389): what the main till holds back and its own
// notices, as codes. Never the sale, a name from it, or an error text.
func TestShopAlertsReport3389(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	repo := data.NewPOSRepo(d.Db)
	for _, e := range []data.JournalQuarantineEntry{
		{ID: "q1", TillID: "till-gone", SaleID: "s1", ReceiptNo: "R-1", Reason: "unknown voucher on top-up replay", PayloadJSON: `{"customer":"Private Person"}`, QuarantinedAt: "2026-12-26T10:00:00Z"},
		{ID: "q2", TillID: "till-gone", SaleID: "s2", ReceiptNo: "R-2", Reason: "a new reason: Private Person", PayloadJSON: `{}`, QuarantinedAt: "2026-12-27T10:00:00Z"},
	} {
		if err := repo.InsertJournalQuarantine(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	report := func() string {
		t.Helper()
		b, err := json.Marshal(remoteShopAlertsReport(t.Context(), d))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	was := notify.CenterOn()
	t.Cleanup(func() { notify.SetCenterOn(was) })
	notify.SetCenterOn(false)
	want := `{"held_back_total":2,"held_back":[{"till_name":"","receipt_no":"R-2","reason":"other","at":"2026-12-27T10:00:00Z"},{"till_name":"","receipt_no":"R-1","reason":"unknown_voucher_redemption","at":"2026-12-26T10:00:00Z"}],"notices":[]}`
	if got := report(); got != want {
		t.Fatalf("%s\nwant %s", got, want)
	}

	notify.SetCenterOn(true)
	d.Notify = notify.NewService(data.NewNotificationRepo(d.Db), nil)
	if _, err := d.Notify.Raise(t.Context(), notify.Item{Kind: notify.KindTermsNotice, Key: "terms-1"}); err != nil {
		t.Fatal(err)
	}
	got := report()
	if !strings.Contains(got, `"notices":[{"kind":"terms.notice","severity":"important","state":"unread","at":"`) {
		t.Fatalf("%s", got)
	}
	if strings.Contains(got, "Private") || strings.Contains(got, "till-gone") {
		t.Fatalf("more than codes in %s", got)
	}
}

func TestShopAlertsAreSentOnlyWhenTheCloudAsks3389(t *testing.T) {
	if shopSetupReports["shop_alerts"] == nil || !askedSetupReports["shop_alerts"] {
		t.Fatal("shop_alerts must be a report the cloud asks for")
	}
}
