package shopdetails

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func getter(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestApplyRequest_TillValueWinsPerFieldNoClock(t *testing.T) {
	known := CloudCopy{Rev: 4, Values: map[string]string{"phone": "+44 161 000 0000", "website": "https://old.example", "street": "High Street"}}
	till := getter(map[string]string{
		SettingKey("phone"):   "+44 161 000 0000",     // equals known: not changed on the till since -> apply
		SettingKey("website"): "https://mine.example", // changed on the till since -> keep
		SettingKey("street"):  "",                     // empty on the till -> apply
		KeyCity:               "Leeds",
	})
	kv, applied, kept, _, err := ApplyRequest(till, known, 4, map[string]string{
		"phone": "+44 161 111 1111", "website": "", "street": "New Street", "city": "Leeds", "country": "FR", "shop_type": "barber"})
	if err != nil {
		t.Fatal(err)
	}
	wantKV := map[string]string{SettingKey("phone"): "+44 161 111 1111", SettingKey("street"): "New Street"}
	if !reflect.DeepEqual(kv, wantKV) {
		t.Errorf("kv = %v, want %v", kv, wantKV)
	}
	if !reflect.DeepEqual(applied, []string{"phone", "street"}) {
		t.Errorf("applied = %v, want [phone street]", applied)
	}
	if !reflect.DeepEqual(kept, []string{"country", "shop_type", "website"}) {
		t.Errorf("kept = %v, want [country shop_type website]", kept)
	}
}

func TestApplyRequest_StaleBaseRevInvalidAndUnknownFieldsRefuse(t *testing.T) {
	known := CloudCopy{Rev: 5, Values: map[string]string{}}
	if _, _, _, _, err := ApplyRequest(getter(nil), known, 4, map[string]string{"phone": "+44 1"}); !errors.Is(err, ErrStale) {
		t.Errorf("base_rev 4 against stored rev 5: err = %v, want ErrStale", err)
	}
	if _, _, _, f, err := ApplyRequest(getter(nil), known, 5, map[string]string{"email": "not-an-email"}); err == nil || f != "email" {
		t.Errorf("bad email: field=%q err=%v, want a refusal naming email", f, err)
	}
	if _, _, _, _, err := ApplyRequest(getter(nil), known, 5, map[string]string{"password": "x"}); err == nil {
		t.Error("an unknown field must be refused")
	}
	// A till that never stored a copy (rev 0) accepts any base_rev.
	if _, _, _, _, err := ApplyRequest(getter(nil), CloudCopy{}, 0, map[string]string{"city": "Leeds"}); err != nil {
		t.Errorf("no stored copy: %v", err)
	}
}

func TestFillEmpty_OnlyEmptyFieldsAndOnlyValidValues(t *testing.T) {
	cloud := CloudCopy{Values: map[string]string{"street": "High Street", "number": "12", "email": "bad", "city": "Manchester", "phone": "+44 161 000 0000"}}
	kv := FillEmpty(getter(map[string]string{SettingKey("street"): "Mine"}), cloud)
	want := map[string]string{SettingKey("number"): "12", KeyCity: "Manchester", SettingKey("phone"): "+44 161 000 0000"}
	if !reflect.DeepEqual(kv, want) {
		t.Fatalf("kv = %v, want %v (street kept, invalid email skipped)", kv, want)
	}
}

func TestParseAnswerProfile_RevZeroOrAbsentIsNothingHeld(t *testing.T) {
	if _, ok := ParseAnswerProfile(json.RawMessage(`{"held":"none"}`)); ok {
		t.Error("absent cloud_profile must not parse")
	}
	if _, ok := ParseAnswerProfile(json.RawMessage(`{"cloud_profile":{"rev":0,"values":{"street":"x"}}}`)); ok {
		t.Error("rev 0 means nothing held")
	}
	c, ok := ParseAnswerProfile(json.RawMessage(`{"cloud_profile":{"rev":4,"updated_at":"2026-12-12T09:05:11Z","values":{"street":"High Street"}}}`))
	if !ok || c.Rev != 4 || c.Values["street"] != "High Street" {
		t.Fatalf("parsed %+v ok=%v", c, ok)
	}
	if rt := ParseCloudCopy(c.Encode()); rt.Rev != 4 || rt.Values["street"] != "High Street" || !rt.UpdatedAt.Equal(c.UpdatedAt) {
		t.Errorf("round trip = %+v", rt)
	}
}

func TestReport_ShopTypeOnlyWhenSetAndPaidDefaultSharing(t *testing.T) {
	m := map[string]string{SettingKey("street"): "High Street"}
	if b, _ := Report(getter(m)); b != nil {
		t.Fatal("undecided sharing on a free shop reports nothing")
	}
	b, _ := Report(PaidDefaultSharing(getter(m), true))
	if b == nil || b["sharing"] != SharingOn {
		t.Fatalf("a paid shop with no choice reports sharing on, got %v", b)
	}
	if _, has := b["values"].(map[string]string)["shop_type"]; has {
		t.Error("shop_type must be absent when no type is set")
	}
	m[KeyShopType] = "barber"
	if b, _ = Report(PaidDefaultSharing(getter(m), true)); b["values"].(map[string]string)["shop_type"] != "barber" {
		t.Errorf("shop_type = %v, want barber", b["values"])
	}
	m[KeySharing] = SharingOff
	if b, _ = Report(PaidDefaultSharing(getter(m), true)); b != nil {
		t.Errorf("an explicit off is honoured even when paid, got %v", b)
	}
}
