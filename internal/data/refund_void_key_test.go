package data

import "testing"

func TestRefundLegAttemptID_Void(t *testing.T) {
	k := RefundLegKey("S1", "card", "att-1:0123456789abcdef"+RefundVoidSuffix)
	if id, ok := RefundLegAttemptID(k, "S1", "card"); !ok || id != "att-1" {
		t.Fatalf("%q %v", id, ok)
	}
	if _, ok := RefundLegAttemptID(k+RefundVoidSuffix, "S1", "card"); ok {
		t.Fatal("two suffixes are no key of ours")
	}
}
