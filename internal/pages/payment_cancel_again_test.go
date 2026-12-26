package pages

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

func legRequestIDsOf(t *testing.T, dp *common.Deps) []string {
	t.Helper()
	rows, err := dp.Db.Query(`SELECT request_id FROM payment_leg_journal GROUP BY request_id ORDER BY MIN(seq)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func cancelledIDs(h *seamHooks) []any {
	var out []any
	for _, c := range h.of("cancel") {
		out = append(out, c["authorize_request_id"])
	}
	return out
}

// The sale is left while the card payment may still be waiting on the machine:
// the till asks the plugin to cancel it. Not every plugin can stop the machine,
// so the cashier is told to look at it, and the payment is listed for a manager.
func TestNewSale_CancelsAPaymentThatMayStillBeWaiting(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	wireAbandonedTenderReversal(dp)
	seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return "UNKNOWN" })
	h := addSeamHooks(t, dp, map[string]seamAnswer{"cancel": seamSays(`{"ok":true}`)})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	postTender(t, mux, oneCardTender)
	id := dp.Engine.PendingTender().Unknown[0].RequestID
	if n := len(h.of("cancel")); n != 0 {
		t.Fatalf("cancelled %d times while the sale is still open", n)
	}
	dp.Engine.AbandonTender(pos.AbandonCleared)
	for end := time.Now().Add(20 * time.Second); len(h.of("cancel")) == 0 && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	if got := cancelledIDs(h); !slices.Equal(got, []any{id}) {
		t.Fatalf("cancel calls = %v, want one for %s", got, id)
	}
	for _, r := range []pos.AbandonResult{{Unknown: 1}, {Unknown: 1, Reversed: 1}} {
		if text := httpx.T("en", abandonToastKeyFor(r)); !strings.Contains(text, "If the card machine still asks for the old amount, cancel it there") {
			t.Errorf("%+v: the cashier reads nothing about the machine: %q", r, text)
		}
	}
	rec := httptest.NewRecorder()
	writeLegCard(rec, httptest.NewRequest(http.MethodGet, "/", nil), dp, http.StatusOK, "", false, true)
	card := rec.Body.String()
	if !strings.Contains(card, "The sale was cleared before the till could confirm this payment.") || strings.Contains(card, "The till restarted") || strings.Count(card, "The sale was cleared") != 1 {
		t.Errorf("the row names the wrong cause: %s", card)
	}
}

// Pay again on a payment that is still open: only when the cashier had already
// cancelled it is the cancel sent again (its answer was lost).
func TestPayAgain_RepeatsALostCancelOnly(t *testing.T) {
	for _, cancelledBefore := range []bool{true, false} {
		mux, dp := newFiscalSignDeps(t)
		seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string {
			if cancelledBefore {
				requestCardCancel(t.Context(), dp) // the cashier taps Cancel while the machine waits
			}
			return "UNKNOWN"
		})
		over := false
		var h *seamHooks
		h = addSeamHooks(t, dp, map[string]seamAnswer{
			"cancel": func(map[string]any) (string, error) {
				if len(h.of("cancel")) == 1 && cancelledBefore {
					return "", errSeamDown // lost
				}
				over = true
				return `{"ok":true}`, nil
			},
			"status": func(map[string]any) (string, error) {
				if over {
					return `{"outcome":"cancelled"}`, nil
				}
				return `{"outcome":"pending","progress":"on_machine"}`, nil
			},
		})
		if _, err := dp.Engine.Scan("ABC"); err != nil {
			t.Fatal(err)
		}
		postTender(t, mux, oneCardTender)
		if dp.Engine.TenderLock() == "" {
			t.Fatal("setup: the sale must be locked")
		}
		before := len(h.of("cancel"))
		postTender(t, mux, oneCardTender)
		again := len(h.of("cancel")) - before
		if cancelledBefore && (again != 1 || dp.Engine.TenderLock() != "") {
			t.Errorf("after a Cancel: %d new cancel calls, locked %v; want 1 and free", again, dp.Engine.TenderLock() != "")
		}
		if !cancelledBefore && (again != 0 || dp.Engine.TenderLock() == "") {
			t.Errorf("without a Cancel: %d cancel calls, locked %v; want 0 and still waiting", again, dp.Engine.TenderLock() != "")
		}
	}
}

// Once the provider proved the payment is over, its id is spent: the next Pay is
// a new payment, not the old one asked again. A code the till does not know
// proves nothing without not_charged.
func TestPayAgain_AfterAFinalStatusIsANewTry(t *testing.T) {
	for _, outcome := range []string{"cancelled", "declined"} {
		mux, dp := newFiscalSignDeps(t)
		asked := 0
		seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { asked++; return "UNKNOWN" })
		verdict := `{"outcome":"pending"}`
		addSeamHooks(t, dp, map[string]seamAnswer{"status": func(map[string]any) (string, error) { return verdict, nil }})
		if _, err := dp.Engine.Scan("ABC"); err != nil {
			t.Fatal(err)
		}
		postTender(t, mux, oneCardTender)
		verdict = `{"outcome":"` + outcome + `","decline_code":"a_word_of_the_provider"}`
		postTender(t, mux, oneCardTender)
		if dp.Engine.TenderLock() == "" || asked != 1 {
			t.Fatalf("%s with an unknown code: locked %v, machine asked %d times; want locked after 1", outcome, dp.Engine.TenderLock() != "", asked)
		}
		verdict = `{"outcome":"` + outcome + `","decline_code":"a_word_of_the_provider","not_charged":true}`
		postTender(t, mux, oneCardTender)
		if dp.Engine.TenderLock() != "" || asked != 1 {
			t.Fatalf("%s: locked %v, machine asked %d times; want free after 1", outcome, dp.Engine.TenderLock() != "", asked)
		}
		verdict = `{"outcome":"pending"}`
		postTender(t, mux, oneCardTender)
		if ids := legRequestIDsOf(t, dp); asked != 2 || len(ids) != 2 {
			t.Errorf("%s: machine asked %d times, request ids %v; want a second try with its own id", outcome, asked, ids)
		}
	}
}
