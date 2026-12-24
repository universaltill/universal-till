package pages

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8548 review: after Cancel the waiting panel never says "The customer
// can pay now", and it says how long the result can take: the shop's card wait
// plus its closing margin, rounded up (3 minutes: 225 s, so "4 minutes").
func TestCardWaitingPanel_CancelLinesAndTheirWiring(t *testing.T) {
	mux, dp := pickerRig(t)
	rp := seedReaderPlugin(t, dp, "p.demo", "demopay", true)
	rp.state = stateAnswer(map[string]string{"tmr_A": "ready"})
	addReader(t, dp, rp, "A", "tmr_A")
	if err := dp.Settings.Set(t.Context(), data.CardWaitMinutesKey, "3"); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/pos/card-readers?method=demopay", nil))
	body := rec.Body.String()
	for _, attr := range []string{"data-cancel-on-machine", "data-cancel-not-on-machine"} {
		m := regexp.MustCompile(attr + `="([^"]*)"`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("the waiting panel has no %s:\n%s", attr, body)
		}
		if !strings.Contains(m[1], "4 minutes") || strings.Contains(m[1], "can pay now") || strings.Contains(strings.ToLower(m[1]), "nothing was charged") {
			t.Errorf("%s = %q: must name the wait (4 minutes), never invite payment or claim nothing was charged", attr, m[1])
		}
	}
	// The Cancel handler marks the cancel and looks at once; the line for a
	// progress word comes from progressAttr with that mark.
	js := readFileForTest(t, repoRootForTest(t)+"/web/public/card-reader-picker.js")
	if !regexp.MustCompile(`(?s)cancelAsked = true;\s*pollProgress\(\+\+progressRun\)`).MatchString(js) {
		t.Error("the Cancel handler must set cancelAsked and poll at once")
	}
	if !strings.Contains(js, "pa.progressAttr(word, cancelAsked)") {
		t.Error("showProgress must choose the line with progressAttr(word, cancelAsked)")
	}
}
