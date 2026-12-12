package cloudsync

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7725: the cloud_profile in the check-in answer is stored; a paid
// shop's empty fields are filled from it, the till's own values are never
// overwritten; save_shop_details reaches the hook.

const profileAnswer = `{"held":"shared","shared_since":"2029-12-01T10:00:00Z","report":"stored","collecting":true,
 "cloud_profile":{"rev":4,"updated_at":"2029-12-01T09:05:11Z","values":{"street":"High Street","number":"12","postcode":"M1 1AA","city":"Manchester","country":"GB","phone":"+44 161 000 0000","website":"https://shop.example"}}}` // fixed-date:ok far future

func paidPre() map[string]string {
	return map[string]string{
		entitlement.KeyPlan: "local_plus", entitlement.KeySubscriptionStatus: entitlement.StatusActive,
		entitlement.KeyLastConfirmedAt: time.Now().UTC().Format(time.RFC3339),
	}
}

func TestPushSync_StoresCloudProfileVerbatimWithRev(t *testing.T) {
	srv := answerCloud(t, http.StatusOK, profileAnswer, "")
	s, _, err := postWith(t, srv.URL, sharedBlock, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, _ := s.Get(context.Background(), shopdetails.KeyCloudProfile)
	cp := shopdetails.ParseCloudCopy(raw)
	if cp.Rev != 4 || cp.Values["street"] != "High Street" || cp.Values["country"] != "GB" || cp.UpdatedAt.UTC().Format(time.RFC3339) != "2029-12-01T09:05:11Z" { // fixed-date:ok far future
		t.Fatalf("stored profile = %s (parsed %+v), want rev 4 and the cloud values", raw, cp)
	}
}

func TestPushSync_FreePlanDoesNotFillEmptyFieldsPaidDoes(t *testing.T) {
	srv := answerCloud(t, http.StatusOK, profileAnswer, "")
	s, _, _ := postWith(t, srv.URL, sharedBlock, nil)
	if v, _, _ := s.Get(context.Background(), shopdetails.SettingKey("number")); v != "" {
		t.Fatalf("a free till filled number=%q from the cloud, want it left empty", v)
	}
	pre := paidPre()
	pre[shopdetails.SettingKey("street")] = "Market Street" // the till's own value
	s, _, err := postWith(t, srv.URL, sharedBlock, pre)
	if err != nil {
		t.Fatal(err)
	}
	get := func(k string) string { v, _, _ := s.Get(context.Background(), k); return v }
	if get(shopdetails.SettingKey("number")) != "12" || get(shopdetails.SettingKey("postcode")) != "M1 1AA" || get(shopdetails.KeyCity) != "Manchester" || get(shopdetails.SettingKey("phone")) != "+44 161 000 0000" {
		t.Fatalf("paid till did not take the cloud values into its empty fields: number=%q postcode=%q city=%q phone=%q",
			get(shopdetails.SettingKey("number")), get(shopdetails.SettingKey("postcode")), get(shopdetails.KeyCity), get(shopdetails.SettingKey("phone")))
	}
	if got := get(shopdetails.SettingKey("street")); got != "Market Street" {
		t.Fatalf("street = %q, the till's own value must win over the cloud's High Street", got)
	}
}

func TestPushSync_AnswerWithoutProfileKeepsTheStoredCopyAndWithdrawalDeletesIt(t *testing.T) {
	keep := `{"rev":3,"values":{"street":"Old Street"}}`
	srv := answerCloud(t, http.StatusOK, answerStoredBlock, "")
	s, _, _ := postWith(t, srv.URL, sharedBlock, map[string]string{shopdetails.KeyCloudProfile: keep})
	if raw, _, _ := s.Get(context.Background(), shopdetails.KeyCloudProfile); raw != keep {
		t.Fatalf("an answer without cloud_profile changed the stored copy to %q", raw)
	}
	srv = answerCloud(t, http.StatusOK, `{"held":"withdrawn","report":"stored","collecting":false}`, "")
	s, _, _ = postWith(t, srv.URL, withdrawBlock, map[string]string{shopdetails.KeyCloudProfile: keep})
	if raw, _, _ := s.Get(context.Background(), shopdetails.KeyCloudProfile); raw != "" {
		t.Fatalf("a withdrawal must delete the stored copy, got %q", raw)
	}
}

func TestApply_SaveShopDetailsReachesTheHookWithBaseRevAndValues(t *testing.T) {
	var gotRev int64
	var gotVals map[string]string
	hooks := Hooks{SaveShopDetails: func(_ context.Context, rev int64, v map[string]string) (string, error) {
		gotRev, gotVals = rev, v
		return `{"applied":["phone"],"kept":[]}`, nil
	}}
	d := directive{ID: "d1", Type: "save_shop_details", Payload: map[string]any{"request_id": "d1", "base_rev": float64(4), "values": `{"phone":"+44 161 000 0000","website":""}`}}
	status, msg := apply(context.Background(), d, hooks)
	if status != "applied" || gotRev != 4 || gotVals["phone"] != "+44 161 000 0000" || gotVals["website"] != "" || !strings.Contains(msg, "applied") {
		t.Fatalf("status=%q msg=%q rev=%d values=%v", status, msg, gotRev, gotVals)
	}
	for _, bad := range []map[string]any{{"base_rev": float64(1), "values": "not json"}, {"base_rev": float64(1), "values": "{}"}, {"values": `{"phone":"x"}`}} {
		if status, _ := apply(context.Background(), directive{ID: "d2", Type: "save_shop_details", Payload: bad}, hooks); status != "failed" {
			t.Errorf("payload %v: status %q, want failed", bad, status)
		}
	}
	if status, _ := apply(context.Background(), d, Hooks{}); status != "failed" {
		t.Errorf("no hook: status %q, want failed", status)
	}
}

var _ = data.NewSettingsRepo
