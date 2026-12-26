package pages

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

// Sixth review, N1: something changes after the PIN request passed its first
// check, while it waits for the sale's lock. The check under the lock has to
// catch it: nothing is booked or closed, and the manager is asked again.
func TestRefundTotal_ChangesWhileWaitingForTheSaleLock(t *testing.T) {
	const arrive = `UPDATE sales SET status = 'completed' WHERE sale_type = 'return'`
	for _, c := range []struct{ name, mode, typed, change, text string }{
		{"another till's return arrives, would book", "lost", "1.20", arrive, "pay.attention.total.changed"},
		{"another till's return arrives, would close", "dropped", "0", arrive, "pay.attention.total.changed"},
		{"the other till is out of contact, would book", "lost", "1.20", `UPDATE tills SET last_seen_at = '2020-01-01T00:00:00Z'`, "pay.attention.total.look_first"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMoneyRig(t, 5, "GBP")
			m.prov.dumb = true
			m.otherTill("till-2", "Bar", time.Now())
			m.accepted("demopay", 1)
			own := m.legs()[0]
			m.exec(t, `UPDATE sales SET till_id = 'till-2', status = 'voided' WHERE sale_type = 'return'`)
			m.exec(t, `DELETE FROM payment_leg_journal WHERE request_id = '`+own.RequestID+`'`)
			leg := m.lose(c.mode, 1)
			before := m.lastLeg(t, leg.RequestID)
			dialog := m.ask(leg, c.typed, nil)
			if dialog.Code != 200 {
				t.Fatalf("dialog %d %s", dialog.Code, bodyText(dialog))
			}

			var sale string
			if err := m.dp.Db.QueryRow(`SELECT id FROM sales WHERE sale_type <> 'return'`).Scan(&sale); err != nil {
				t.Fatal(err)
			}
			unlock, err := refundSaleLocks.lock(context.Background(), sale)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			waits := watchLockWaits(t, sale)
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() { answer <- m.confirm(dialog, leg, c.typed, nil) }()
			recvWithin(t, waits, "the PIN request at the sale's lock")
			m.exec(t, c.change)
			unlock()

			rec := recvWithin(t, answer, "the answer")
			if rec.Code != 409 {
				t.Errorf("answer = %d, want 409: %s", rec.Code, bodyText(rec))
			}
			m.text(bodyText(rec), c.text)
			if got := m.lastLeg(t, leg.RequestID); got.State != before.State || got.Reason != before.Reason {
				t.Errorf("the refund changed: %s/%s, was %s/%s", got.State, got.Reason, before.State, before.Reason)
			}
		})
	}
}
