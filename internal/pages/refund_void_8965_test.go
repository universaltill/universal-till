package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// A full refund on the day of the sale goes out as a cancellation of the card
// payment ("void": true) to a plugin that declares it (ut-docs#8965). A refund to
// the card instead of it is a separate, deliberate step: never sent by itself.

func voidRig(t *testing.T) (*refCardRig, string) {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
	rig.exec(t, `UPDATE plugin_entries SET config_json = '{"same_day_void":true}' WHERE key = 'demopay'`)
	return rig, rig.sellOne(t)
}

func (r *refCardRig) postRefundWay(t *testing.T, receipt, attempt, way string) *httptest.ResponseRecorder {
	t.Helper()
	return r.postRefundValues(t, url.Values{"receipt": {receipt}, "qty_0": {"1"}, "method": {"demopay"}, "refund_attempt_id": {attempt}, "refund_way": {way}})
}

func isVoid(p map[string]any) bool { return p["void"] == true }

func TestRefundVoid_FullSameDay(t *testing.T) {
	rig, receipt := voidRig(t)
	if rec := rig.postRefund(t, receipt, "att-1"); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	got := rig.refunds()
	if len(got) != 1 || !isVoid(got[0]) || got[0]["amount"] != float64(120) {
		t.Fatalf("refund calls = %+v, want one void of 120", got)
	}
	if returnCount(t, rig) != 1 {
		t.Fatal("no return recorded")
	}
	assertAlreadyRefunded(t, rig.postRefund(t, receipt, "att-1"))
	assertAlreadyRefunded(t, rig.postRefundWay(t, receipt, "att-1", "card"))
	if len(rig.refunds()) != 1 {
		t.Fatal("asked again")
	}
}

func TestRefundVoid_OnlyWhenItFits(t *testing.T) {
	t.Run("plugin does not declare it", func(t *testing.T) {
		rig, receipt := voidRig(t)
		rig.exec(t, `UPDATE plugin_entries SET config_json = '{}' WHERE key = 'demopay'`)
		rig.postRefund(t, receipt, "att-1")
		if got := rig.refunds(); len(got) != 1 || got[0]["void"] != nil {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("part of the payment", func(t *testing.T) {
		rig, _ := voidRig(t)
		rig.sell(t, `[{"method":"demopay","amount":240}]`)
		receipt := rig.receiptNo(t, 2)
		rig.postRefund(t, receipt, "att-1")
		rig.postRefund(t, receipt, "att-2") // the rest: still not the whole payment
		got := rig.refunds()
		if len(got) != 2 || got[0]["void"] != nil || got[1]["void"] != nil {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("an earlier day", func(t *testing.T) {
		rig, receipt := voidRig(t)
		rig.exec(t, `UPDATE payments SET paid_at = '`+time.Now().AddDate(0, 0, -1).UTC().Format(time.RFC3339)+`'`)
		rig.postRefund(t, receipt, "att-1")
		if got := rig.refunds(); len(got) != 1 || got[0]["void"] != nil {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("the card also took a tip: goods and tip are the whole payment", func(t *testing.T) {
		rig, receipt := voidRig(t)
		rig.exec(t, `UPDATE payments SET amount = 132, tip_amount = 12`)
		rig.postRefund(t, receipt, "att-1")
		if got := rig.refunds(); len(got) != 1 || !isVoid(got[0]) {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("one whole payment of two", func(t *testing.T) {
		rig, _ := voidRig(t)
		rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
		receipt := rig.receiptNo(t, 2)
		ids := legPaymentIDs(t, rig, receipt)
		if rec := rig.postRefundForm(t, receipt, "att-1", 1, ids[1], "demopay"); rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
		if got := rig.refunds(); len(got) != 1 || !isVoid(got[0]) {
			t.Fatalf("%+v", got)
		}
	})
}

func TestRefundVoid_BusinessDay(t *testing.T) {
	at := func(s string) time.Time {
		x, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	for _, c := range []struct {
		paid, now, start string
		want             bool
	}{
		{"2020-05-10 23:30", "2020-05-11 00:30", "", false},
		{"2020-05-10 23:30", "2020-05-11 00:30", "04:00", true},
		{"2020-05-11 03:30", "2020-05-11 05:00", "04:00", false},
		{"2020-05-11 09:00", "2020-05-11 21:00", "", true},
	} {
		if got := paidThisBusinessDay(at(c.paid).UTC().Format(time.RFC3339), c.start, at(c.now)); got != c.want {
			t.Errorf("%+v = %v", c, got)
		}
	}
	if paidThisBusinessDay("", "", time.Now()) || paidThisBusinessDay("x", "", time.Now()) {
		t.Error("an unknown time is not today")
	}
}

// The terminal refuses (its day end was done): nothing moved, nothing else is
// sent, the till says it and offers the refund to the card.
func TestRefundVoid_RefusedOffersTheCardRefundAsItsOwnStep(t *testing.T) {
	rig, receipt := voidRig(t)
	rig.setRefundError(refundCode("void_not_possible"))
	rec := rig.postRefund(t, receipt, "att-1")
	if rec.Code != http.StatusPaymentRequired || !strings.Contains(bodyText(rec), enText(t, "refund.error.void_not_possible")) || rec.Header().Get("X-UT-Refund-Offer") != "card" {
		t.Fatalf("%d %q %s", rec.Code, rec.Header().Get("X-UT-Refund-Offer"), rec.Body.String())
	}
	if got := rig.refunds(); len(got) != 1 || !isVoid(got[0]) || returnCount(t, rig) != 0 || len(rig.refundLegs(t, data.LegDeclined)) != 1 {
		t.Fatalf("calls %+v", got)
	}
	// Refund tapped again without the deliberate step: the void again.
	rig.postRefund(t, receipt, "att-1")
	if got := rig.refunds(); len(got) != 2 || !isVoid(got[1]) {
		t.Fatalf("calls %+v", got)
	}
	refundErrOverrides.Delete(rig.dp.Db)
	if rec = rig.postRefundWay(t, receipt, "att-1", "card"); rec.Code != http.StatusOK {
		t.Fatalf("card refund: %d %s", rec.Code, rec.Body.String())
	}
	got := rig.refunds()
	if len(got) != 3 || got[2]["void"] != nil || got[2]["_event_id"] == got[0]["_event_id"] {
		t.Fatalf("the refund to the card must be its own request: %+v", got)
	}
	assertAlreadyRefunded(t, rig.postRefund(t, receipt, "att-1"))
	if returnCount(t, rig) != 1 {
		t.Fatal("returns")
	}
}

// No offer when the refusal is something else, or when an earlier refund of the
// sale may have gone through.
func TestRefundVoid_NoOfferOtherwise(t *testing.T) {
	for _, code := range []string{"terminal_busy", "refund_denied", "charge_already_refunded", "outcome_unknown", "refund_not_sent"} {
		rig, receipt := voidRig(t)
		rig.setRefundError(refundCode(code))
		if rec := rig.postRefund(t, receipt, "att-1"); rec.Header().Get("X-UT-Refund-Offer") != "" || rec.Code != http.StatusPaymentRequired {
			t.Errorf("%s: offer %q, %d", code, rec.Header().Get("X-UT-Refund-Offer"), rec.Code)
		}
	}
	rig, receipt := voidRig(t)
	rig.setUnknown()
	rig.postRefund(t, receipt, "att-1")
	closeNotRefunded(t, rig.dp.Db, rig.refundLegs(t, data.LegUnknown)[0])
	rig.setRefundError(refundCode("void_not_possible"))
	rec := rig.postRefund(t, receipt, "att-2")
	if rec.Header().Get("X-UT-Refund-Offer") != "" || !strings.Contains(bodyText(rec), enText(t, "refund.error.declined_earlier_unconfirmed")) {
		t.Fatalf("%q %s", rec.Header().Get("X-UT-Refund-Offer"), rec.Body.String())
	}
}

// The void has no clear answer: the sale is closed for every other refund, the
// refund to the card included, and a repeat is the same void whatever changed.
func TestRefundVoid_UnknownStaysUnknown(t *testing.T) {
	rig, receipt := voidRig(t)
	rig.setUnknown()
	rig.postRefund(t, receipt, "att-1")
	for _, c := range [][2]string{{"att-1", "card"}, {"att-2", "card"}, {"att-2", ""}} {
		if rec := rig.postRefundWay(t, receipt, c[0], c[1]); rec.Code != http.StatusConflict {
			t.Fatalf("%v: %d %s", c, rec.Code, rec.Body.String())
		}
	}
	if len(rig.refunds()) != 1 {
		t.Fatal("something else was sent")
	}
	// The next day, and the plugin no longer declares it: still that void.
	rig.exec(t, `UPDATE payments SET paid_at = '`+time.Now().AddDate(0, 0, -1).UTC().Format(time.RFC3339)+`'`)
	rig.exec(t, `UPDATE plugin_entries SET config_json = '{}' WHERE key = 'demopay'`)
	rig.setRefundError(refundCode("void_not_possible")) // a refusal of the repeat proves nothing
	if rec := rig.postRefund(t, receipt, "att-1"); rec.Header().Get("X-UT-Refund-Offer") != "" || len(rig.refundLegs(t, data.LegUnknown)) != 1 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	refundErrOverrides.Delete(rig.dp.Db)
	if rec := rig.postRefund(t, receipt, "att-1"); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	got := rig.refunds()
	if len(got) != 3 || !isVoid(got[1]) || !isVoid(got[2]) || got[2]["_event_id"] != got[0]["_event_id"] {
		t.Fatalf("%+v", got)
	}
}

// The other way round: a refund to the card without a clear answer is never
// followed by a void.
func TestRefundVoid_UnknownCardRefundIsNotFollowedByAVoid(t *testing.T) {
	rig, receipt := voidRig(t)
	rig.setUnknown()
	rig.postRefundWay(t, receipt, "att-1", "card")
	rig.postRefund(t, receipt, "att-1") // the screen lost the step: the same refund again
	got := rig.refunds()
	if len(got) != 2 || isVoid(got[0]) || isVoid(got[1]) || got[0]["_event_id"] != got[1]["_event_id"] {
		t.Fatalf("%+v", got)
	}
	if rec := rig.postRefund(t, receipt, "att-2"); rec.Code != http.StatusConflict || len(rig.refunds()) != 2 {
		t.Fatalf("%d", rec.Code)
	}
}

// Reopening the screen keeps the attempt, so the repeat is that void.
func TestRefundVoid_ScreenKeepsTheAttempt(t *testing.T) {
	rig, receipt := voidRig(t)
	rig.setUnknown()
	rig.postRefund(t, receipt, "att-1")
	req := httptest.NewRequest(http.MethodGet, "/refund/"+receipt, nil)
	rec := httptest.NewRecorder()
	rig.mux.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `name="refund_attempt_id" value="att-1"`) {
		t.Fatal("the reopened screen is another refund")
	}
}

// The manager's PIN counts for the movement of money it was asked for: one given
// for the cancellation is none for a refund to the card, and the other way round.
func TestRefundVoid_ManagerPINIsForOneWayOnly(t *testing.T) {
	setup := func(t *testing.T) (refundBindEnv, url.Values) {
		t.Helper()
		e := refundBindRig(t)
		e.exec(t, `UPDATE plugin_entries SET config_json = '{"same_day_void":true}' WHERE key = 'demopay'`)
		e.sell(t, `[{"method":"demopay","amount":120}]`)
		return e, e.form(e.receiptNo(t, 1), "demopay", "1")
	}
	card := func(f url.Values) url.Values {
		f = cloneValues(f)
		f.Set("refund_way", refundWayCard)
		return f
	}
	refused := func(t *testing.T, e refundBindEnv, f url.Values) {
		t.Helper()
		if rec := e.post(f, e.cashier); !isElevationPrompt(rec) {
			t.Fatalf("want a new prompt, got %d %s", rec.Code, rec.Body.String())
		}
		e.noSideEffects(t)
	}
	t.Run("cancellation approved, card refund sent", func(t *testing.T) {
		e, f := setup(t)
		refused(t, e, card(e.promptFor(t, f)))
	})
	t.Run("card refund approved, cancellation sent", func(t *testing.T) {
		e, f := setup(t)
		h := e.promptFor(t, card(f))
		h.Del("refund_way")
		refused(t, e, h)
	})
	t.Run("cancellation approved, meanwhile only a card refund is possible", func(t *testing.T) {
		e, f := setup(t)
		h := e.promptFor(t, f)
		e.exec(t, `UPDATE plugin_entries SET config_json = '{}' WHERE key = 'demopay'`)
		refused(t, e, h)
	})
	// The whole way of a cashier: PIN, the machine refuses, the step, a second PIN.
	t.Run("each step has its own PIN", func(t *testing.T) {
		e, f := setup(t)
		e.setRefundError(refundCode("void_not_possible"))
		first := e.promptFor(t, f)
		rec := e.post(first, e.cashier)
		if rec.Code != http.StatusPaymentRequired || rec.Header().Get("X-UT-Refund-Offer") != refundWayCard {
			t.Fatalf("approved cancellation: %d %q %s", rec.Code, rec.Header().Get("X-UT-Refund-Offer"), rec.Body.String())
		}
		refundErrOverrides.Delete(e.dp.Db)
		if rec = e.post(card(first), e.cashier); !isElevationPrompt(rec) || len(e.refunds()) != 1 {
			t.Fatalf("the spent PIN approved the refund to the card: %d", rec.Code)
		}
		second := e.promptFor(t, card(f))
		if second.Get("refund_way") != refundWayCard {
			t.Fatal("the prompt lost the step")
		}
		if rec = e.post(second, e.cashier); !okRefund(rec) {
			t.Fatalf("approved refund to the card: %d %s", rec.Code, rec.Body.String())
		}
		got := e.refunds()
		if len(got) != 2 || !isVoid(got[0]) || isVoid(got[1]) || returnCount(t, e.refCardRig) != 1 {
			t.Fatalf("%+v", got)
		}
	})
}
