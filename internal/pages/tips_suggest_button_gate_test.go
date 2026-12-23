package pages

import (
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
)

// Owner decision 2026-12-23: core names no plugin on the tips tab. The
// "suggest tip amounts" button is drawn only when an installed plugin holds
// the granted payout:suggest permission and answers tips.suggest.ask; a shop
// without such a plugin sees the plain record-a-payout form.
func TestTipsTab_SuggestButtonOnlyWithPermittedPlugin(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mgr := &auth.User{ID: "mgr1", Role: "manager"}
	const marker = `hx-get="/api/reports/tips-suggestions`

	t.Run("no plugin: no button", func(t *testing.T) {
		mux, _ := newReportsPageTestDeps(t)
		rec := getWithUser(mux, "/ui/reports/tab/tips", mgr)
		if rec.Code != http.StatusOK {
			t.Fatalf("code %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, `id="tips-record-form"`) {
			t.Fatal("the record-a-payout form must still render")
		}
		if strings.Contains(body, marker) {
			t.Error("the suggest button must not render when no plugin may suggest tips")
		}
	})
	t.Run("plugin subscribed but permission not granted: no button", func(t *testing.T) {
		mux, dp := newReportsPageTestDeps(t)
		installTipsSuggester(t, dp.Db, "tips-nogrant", false, `{}`, nil)
		if body := getWithUser(mux, "/ui/reports/tab/tips", mgr).Body.String(); strings.Contains(body, marker) {
			t.Error("the suggest button must not render without the granted permission")
		}
	})
	t.Run("permitted plugin: button", func(t *testing.T) {
		mux, dp := newReportsPageTestDeps(t)
		installTipsSuggester(t, dp.Db, "tips-granted", true, `{}`, nil)
		body := getWithUser(mux, "/ui/reports/tab/tips", mgr).Body.String()
		if !strings.Contains(body, marker) {
			t.Error("the suggest button must render when a plugin holds payout:suggest")
		}
		if !strings.Contains(body, "Suggest tip amounts") {
			t.Error("the button label must be the plugin-neutral text")
		}
	})
}
