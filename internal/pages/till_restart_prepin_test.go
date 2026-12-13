package pages

import (
	"net/http"
	"testing"
)

// ut-docs#8118 (Tester): a busy till refuses BEFORE the PIN is checked, so
// wrong guesses on a busy till never reach AuthorizeManager and never burn
// the device-wide lockout budget. With the right PIN the second (post-PIN)
// check also answers 409, so only wrong PINs tell the two orders apart.
func TestTillRestart_BusyRefusalBeforePIN_WrongPINsSpendNoAttempt(t *testing.T) {
	h := newTillRestartHarness(t)
	scan(t, h.d)
	for i := 0; i < 6; i++ {
		rec := h.post("000000")
		if rec.Code != http.StatusConflict {
			t.Fatalf("attempt %d: busy till with a wrong PIN = %d, want 409 before the PIN check: %s", i, rec.Code, rec.Body.String())
		}
		if code, _ := envErr(t, rec); code != "sale_open" {
			t.Fatalf("attempt %d: code = %q, want sale_open", i, code)
		}
	}
	h.authorizeStillWorks(t)
}
