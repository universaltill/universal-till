package pages

import (
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

func TestRefundWholeLeg_AllowsTippedPaymentWhenFullAmountIsReturned(t *testing.T) {
	booked := int64(0)
	leg := refundLeg{PaymentID: "payment", TraceID: "trace", Amount: 320, TipAmount: 20, Remaining: 320, Booked: &booked}
	got, ok := refundWholeLeg([]refundLeg{leg}, nil, 320)
	if !ok || got.PaymentID != leg.PaymentID {
		t.Fatalf("refundWholeLeg(tipped full payment) = (%+v, %v), want the payment and true", got, ok)
	}
	if _, ok := refundWholeLeg([]refundLeg{leg}, nil, 300); ok {
		t.Fatal("refundWholeLeg accepted a refund that omitted the tip")
	}
	if _, ok := refundWholeLeg([]refundLeg{leg}, []data.RefundLegRefund{{OriginalPaymentID: leg.PaymentID}}, 320); !ok {
		t.Fatal("refundWholeLeg rejected the explicitly selected full tipped payment")
	}
}
