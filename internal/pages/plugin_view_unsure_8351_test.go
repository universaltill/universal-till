package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/tetratelabs/wazero/sys"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8351: a page action stopped at its time limit may have saved its
// work already. The till must not say it failed, or the operator books twice.

// slowAnswers are the errors a call that ran out of time comes back with.
var slowAnswers = map[string]error{
	"limit of the page":    fmt.Errorf("ui.action.ask: %w", context.DeadlineExceeded),
	"limit of the runtime": fmt.Errorf("wasm handler: %w", sys.NewExitError(sys.ExitCodeDeadlineExceeded)),
	"stopped":              fmt.Errorf("wasm handler: %w", sys.NewExitError(sys.ExitCodeContextCanceled)),
}

func answerErr(err error) func() (json.RawMessage, error) {
	return func() (json.RawMessage, error) { return nil, err }
}

func assertUnsure(t *testing.T, rec *httptest.ResponseRecorder, link string) {
	t.Helper()
	body := rec.Body.String()
	assertNotice(t, rec, "plugin.view.action_unsure")
	if strings.Contains(body, template.HTMLEscapeString(httpx.T("en", "plugin.view.action_failed"))) {
		t.Errorf("says the action failed, but nobody knows:\n%s", body)
	}
	if want := link + template.HTMLEscapeString(httpx.T("en", "plugin.view.reload")) + "</a>"; !strings.Contains(body, want) {
		t.Errorf("no reload link %q in:\n%s", want, body)
	}
}

func postAction(path string, headers map[string]string, mux http.Handler) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(url.Values{"_action": {"refresh"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestPluginView_ActionOutOfTimeIsUnsure_8351(t *testing.T) {
	h := newViewHarness(t)
	for name, err := range slowAnswers {
		t.Run(name, func(t *testing.T) {
			h.answerByEvent(fixedAnswer(viewDocument), answerErr(err))
			rec := h.do(http.MethodPost, "/plugin/views", url.Values{"_action": {"save"}}, true)
			assertActionFailed(t, rec, http.StatusBadGateway, "plugin.view.action_unsure")
			assertUnsure(t, rec, `<a class="btn btn-touch" href="/plugin/views">`)
		})
	}
}

// A call that surely did nothing, and a plugin's own failure, keep the plain
// message.
func TestPluginView_RealFailureStaysAFailure_8351(t *testing.T) {
	h := newViewHarness(t)
	for name, err := range map[string]error{
		"plugin failed":     errors.New("exit 1"),
		"module not loaded": fmt.Errorf("%w: x", plugins.ErrModuleNotLoaded),
		"no free call slot": fmt.Errorf("wasm handler: %w: %w", plugins.ErrNoCallSlot, context.DeadlineExceeded),
	} {
		t.Run(name, func(t *testing.T) {
			h.answerByEvent(fixedAnswer(viewDocument), answerErr(err))
			rec := h.do(http.MethodPost, "/plugin/views", url.Values{"_action": {"save"}}, true)
			assertActionFailed(t, rec, http.StatusBadGateway, "plugin.view.action_failed")
			if strings.Contains(rec.Body.String(), template.HTMLEscapeString(httpx.T("en", "plugin.view.action_unsure"))) {
				t.Error("a failure that saved nothing must not say it may be saved")
			}
		})
	}
}

// The reload link keeps the day the operator was on, and never leaves the
// plugin's own page.
func TestPluginView_UnsureReloadLinkKeepsTheQuery_8351(t *testing.T) {
	h := newViewHarness(t)
	h.answerByEvent(fixedAnswer(viewDocument), answerErr(context.DeadlineExceeded))
	for current, want := range map[string]string{
		"http://till.local/plugin/views?day=2027-01-03&_job=x&_refresh=1&_seen=y#top": "/plugin/views?day=2027-01-03",
		"http://till.local/plugin/views":                                              "/plugin/views",
		"http://till.local/admin?day=1":                                               "/plugin/views",
		"javascript:alert(1)":                                                         "/plugin/views",
		"%zz":                                                                         "/plugin/views",
	} {
		rec := postAction("/plugin/views", map[string]string{"HX-Current-URL": current}, h.mux)
		assertUnsure(t, rec, `<a class="btn btn-touch" href="`+want+`">`)
	}
}

// In a panel and in the sell-screen overlay the link redraws that box alone:
// the screen around it (a sale) stays.
func TestPluginView_UnsureReloadInPanelAndOverlay_8351(t *testing.T) {
	h := newSlotHarness(t)
	h.answerByEvent(fixedAnswer(viewDocument), answerErr(context.DeadlineExceeded))
	const panel = "plugin-slot-reports-panels-0"
	rec := h.postSlotAction(panel)
	assertUnsure(t, rec, `<a class="btn btn-touch" href="/plugin/views/panel?_refresh=1" hx-get="/plugin/views/panel?_refresh=1" hx-target="#`+panel+`" hx-swap="innerHTML">`)

	// Following it draws the panel again and takes the notice away.
	req := httptest.NewRequest(http.MethodGet, "/plugin/views/panel?_refresh=1", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", panel)
	again := httptest.NewRecorder()
	h.mux.ServeHTTP(again, req)
	if body := again.Body.String(); again.Code != http.StatusOK || !strings.Contains(body, "<form") ||
		!strings.Contains(body, `<div id="`+panel+`-alert" class="plugin-view-alert" aria-live="polite" hx-swap-oob="innerHTML"></div>`) {
		t.Errorf("reload of the panel = %d:\n%s", again.Code, body)
	}

	v := newViewHarness(t)
	v.answerByEvent(fixedAnswer(viewDocument), answerErr(context.DeadlineExceeded))
	rec = postAction("/plugin/views", map[string]string{"HX-Target": pluginOverlayTargetID, "HX-Current-URL": "http://till.local/"}, v.mux)
	assertUnsure(t, rec, `<a class="btn btn-touch" href="/plugin/views?_refresh=1" hx-get="/plugin/views?_refresh=1" hx-target="#`+pluginOverlayTargetID+`" hx-swap="innerHTML">`)
}

// Without JavaScript the view is asked again and shown with the entries under
// the same words. When that fails too, the words must not get lost.
func TestPluginView_UnsureWithoutJS_8351(t *testing.T) {
	h := newViewHarness(t)
	form := url.Values{"_action": {"save"}, "_kind.on": {"toggle"}, "note": {"typed <b>"}, "mode": {"b"}, "api_key": {"s3cret"}}
	h.answerByEvent(fixedAnswer(refillDocument), answerErr(context.DeadlineExceeded))
	rec := h.do(http.MethodPost, "/plugin/views", form, false)
	assertRefilledPage(t, rec, http.StatusOK, "plugin.view.action_unsure")
	assertUnsure(t, rec, `<a class="btn btn-touch" href="/plugin/views">`)

	h.answerByEvent(answerErr(context.DeadlineExceeded), answerErr(context.DeadlineExceeded))
	rec = h.do(http.MethodPost, "/plugin/views", form, false)
	assertUnsure(t, rec, `<a class="btn btn-touch" href="/plugin/views">`)
}
