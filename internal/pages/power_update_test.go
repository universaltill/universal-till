package pages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/powerctl"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/updates"
)

// ut-docs#8701 / ADR-0290: End of day and "Update and close" on the Power
// panel, and a downloaded update installed when the till is closed.

type powerUpdateHarness struct {
	*powerHarness
	t        *testing.T
	offer    powerOffer
	starts   atomic.Int32
	startErr error
	dir      string
}

func newPowerUpdateHarness(t *testing.T) *powerUpdateHarness {
	t.Helper()
	h := &powerUpdateHarness{powerHarness: newPowerHarness(t), t: t, dir: t.TempDir()}
	oldCur, oldVer, oldSup, oldGOOS, oldPend, oldProg := autoUpdateCurrent, autoUpdateBuildVersion, updateApplySupported, autoUpdateGOOS, autoUpdatePendingRestart, updateProgressFn
	oldLast, oldNow, oldStaging, oldASup := powerLastCheck, powerCheckNow, powerStagingFn, autoUpdateSupported
	t.Cleanup(func() {
		autoUpdateCurrent, autoUpdateBuildVersion, updateApplySupported, autoUpdateGOOS, autoUpdatePendingRestart, updateProgressFn = oldCur, oldVer, oldSup, oldGOOS, oldPend, oldProg
		powerLastCheck, powerCheckNow, powerStagingFn, autoUpdateSupported = oldLast, oldNow, oldStaging, oldASup
	})
	autoUpdateBuildVersion = func() string { return "1.0.0" }
	updateApplySupported = func() bool { return true }
	autoUpdateSupported = func() bool { return updateApplySupported() }
	autoUpdateGOOS = "linux"
	autoUpdatePendingRestart = func() string { return "" }
	updateProgressFn = func() selfupdate.Progress { return selfupdate.Progress{Step: selfupdate.PhaseIdle} }
	powerCheckNow = func(context.Context) {}
	powerStagingFn = func() bool { return false }
	powerStatusNow(updates.Status{Latest: "1.0.0"}, time.Now(), true)
	oldOffer, oldStart, oldDir, oldRun, oldDelay := powerUpdateOfferFn, powerUpdateStartFn, powerNoteDir, powerRunningVersion, powerAfterStartDelay
	powerUpdateOfferFn = func(context.Context, *common.Deps) powerOffer { return h.offer }
	powerUpdateStartFn = func(context.Context, *common.Deps, powerOffer) error { h.starts.Add(1); return h.startErr }
	powerNoteDir = func() string { return h.dir }
	powerRunningVersion = func() string { return "1.0.0" }
	powerAfterStartDelay = 0
	// An earlier test's routes may have left their cancelled context here.
	oldBg, oldWG := updateApplyBgCtx, updateApplyWG
	updateApplyBgCtx, updateApplyWG = context.Background(), nil
	t.Cleanup(func() { updateApplyBgCtx, updateApplyWG = oldBg, oldWG })
	powerUpdateReset()
	t.Cleanup(func() {
		powerUpdateOfferFn, powerUpdateStartFn, powerNoteDir, powerRunningVersion, powerAfterStartDelay = oldOffer, oldStart, oldDir, oldRun, oldDelay
		powerUpdateReset()
	})
	return h
}

// powerStatusNow fakes what the last look for a new version answered.
func powerStatusNow(st updates.Status, at time.Time, ok bool) {
	autoUpdateCurrent = func() updates.Status { return st }
	powerLastCheck = func() (time.Time, bool) { return at, ok }
}

// replica makes this an additional till whose main till runs mainVersion.
func (h *powerUpdateHarness) replica(mainVersion string) {
	h.t.Helper()
	for k, v := range map[string]string{"sync.primary_url": "http://127.0.0.1:1", keyMainVersion: mainVersion} {
		if err := h.d.Settings.Set(h.t.Context(), k, v); err != nil {
			h.t.Fatal(err)
		}
	}
}

func (h *powerUpdateHarness) doAs(method, path string, form url.Values, u auth.User) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.RemoteAddr = "127.0.0.1:50000" // the till's own screen
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, auth.WithUser(req, u))
	return rec
}

func (h *powerUpdateHarness) actThen(action, then, pin string) *httptest.ResponseRecorder {
	return h.doAs(http.MethodPost, "/api/power/"+action, url.Values{"manager_pin": {pin}, "then": {then}}, mgrUser)
}

func (h *powerUpdateHarness) panel(t *testing.T) string {
	t.Helper()
	rec := h.do(http.MethodGet, "/ui/power-panel", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("panel = %d", rec.Code)
	}
	return rec.Body.String()
}

func (h *powerUpdateHarness) note() (powerctl.AfterUpdateNote, bool) {
	var n powerctl.AfterUpdateNote
	b, err := os.ReadFile(filepath.Join(h.dir, "power-after-update.json"))
	if err != nil {
		return n, false
	}
	return n, json.Unmarshal(b, &n) == nil
}

// waitCloses waits for the close that runs right after the response.
func (h *powerUpdateHarness) waitCloses(t *testing.T, want int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for h.closes.Load() < want && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
}

func envData(t *testing.T, body string) map[string]any {
	t.Helper()
	var env struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("not JSON: %v: %s", err, body)
	}
	return env.Data
}

func TestPowerPanel_EndOfDayEntry(t *testing.T) {
	h := newPowerUpdateHarness(t)
	body := h.panel(t)
	if !strings.Contains(body, `data-testid="power-eod"`) || !strings.Contains(body, `href="/reports?tab=eod"`) {
		t.Fatalf("no End of day entry that opens the Day-end tab:\n%s", body)
	}
	if strings.Contains(body, `data-testid="power-day-open"`) {
		t.Fatal("no sale since the last close: the 'not closed yet' note must not show")
	}
}

func TestPowerPanel_DayNotClosedNote(t *testing.T) {
	h := newPowerUpdateHarness(t)
	if _, err := h.d.Db.ExecContext(t.Context(),
		`INSERT INTO sales (id, receipt_no, status, sale_type, subtotal, total, created_at) VALUES ('s1','R1','completed','sale',100,100,?)`,
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if body := h.panel(t); !strings.Contains(body, `data-testid="power-day-open"`) {
		t.Fatalf("a sale since the last close: want the 'not closed yet' note:\n%s", body)
	}
}

// Restart, close and turn off are each offered wherever this device can do it
// (owner 2026-12-29: both "Update and restart" and "Update and close").
func TestPowerPanel_UpdateButtonsOnlyWhenAnUpdateIsReady(t *testing.T) {
	h := newPowerUpdateHarness(t)
	thens := func(body string) (out []string) {
		for _, a := range []string{"close", "off", "restart"} {
			if strings.Contains(body, `data-power-action="update" data-power-then="`+a+`"`) {
				out = append(out, a)
			}
		}
		return out
	}
	if got := thens(h.panel(t)); got != nil {
		t.Fatalf("no update ready: buttons %v", got)
	}
	h.offer = powerOffer{Version: "1.1.0"}
	if body := h.panel(t); !slices.Equal(thens(body), []string{"close", "off", "restart"}) || !strings.Contains(body, "1.1.0") {
		t.Fatalf("update ready: want Update and close and Update and turn off, with the version:\n%s", body)
	}
	h.offOK = false
	if got := thens(h.panel(t)); !slices.Equal(got, []string{"close", "restart"}) {
		t.Fatalf("no power-off here: %v", got)
	}
	h.closeKind = powerctl.CloseNone
	if got := thens(h.panel(t)); !slices.Equal(got, []string{"restart"}) {
		t.Fatalf("neither: %v", got)
	}
}

func TestPowerPanel_SaysWhenCloseInstallsTheUpdateFirst(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.offer = powerOffer{Version: "1.1.0", Staged: true, Auto: true}
	body := h.panel(t)
	if !strings.Contains(body, `data-testid="power-auto-update-note"`) {
		t.Fatalf("downloaded update + automatic updates on: Close/Turn off must say they install it first:\n%s", body)
	}
	if !strings.Contains(body, `data-power-then="close"`) {
		t.Fatal("the shop must still find 'Update and close' by its name")
	}
	h.offer.Auto = false
	body = h.panel(t)
	if strings.Contains(body, `data-testid="power-auto-update-note"`) || !strings.Contains(body, `data-power-then="close"`) {
		t.Fatalf("automatic updates off: no note, the button stays:\n%s", body)
	}
}

func TestPowerUpdate_TheButtonSaysWhatFollows(t *testing.T) {
	for then, want := range map[string]powerctl.AfterAction{"close": powerctl.AfterClose, "off": powerctl.AfterOff} {
		h := newPowerUpdateHarness(t)
		h.offer = powerOffer{Version: "1.1.0"}
		if rec := h.actThen("update", then, tillRestartTestPIN); rec.Code != http.StatusOK {
			t.Fatalf("%s = %d: %s", then, rec.Code, rec.Body.String())
		}
		if n, ok := h.note(); !ok || n.Action != want {
			t.Fatalf("%s: note = %+v ok=%v", then, n, ok)
		}
	}
	h := newPowerUpdateHarness(t)
	h.offer = powerOffer{Version: "1.1.0"}
	h.offOK = false
	for _, then := range []string{"off", "format"} { // this device cannot; not an action
		if rec := h.actThen("update", then, tillRestartTestPIN); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s = %d: %s", then, rec.Code, rec.Body.String())
		}
	}
	if h.starts.Load() != 0 {
		t.Fatal("started an update for an action this device cannot do")
	}
}

// A cashier may not open Reports, so the link would end on a refusal page.
func TestPowerPanel_EndOfDayForACashier(t *testing.T) {
	h := newPowerUpdateHarness(t)
	rec := h.doAs(http.MethodGet, "/ui/power-panel", nil, cashUser)
	if body := rec.Body.String(); strings.Contains(body, `data-testid="power-eod"`) || !strings.Contains(body, `data-testid="power-eod-manager"`) {
		t.Fatalf("cashier: want 'a manager closes the day', no link:\n%s", body)
	}
}

// The update line is never empty: every state says something and names it.
func TestPowerPanel_AlwaysSaysWhereTheUpdateStands(t *testing.T) {
	newer := updates.Status{Available: true, Latest: "1.1.0"}
	same := updates.Status{Latest: "1.0.0"}
	checked := time.Now()
	cases := []struct {
		name, want, says string
		set              func(h *powerUpdateHarness)
	}{
		{"up to date", "current", "1.0.0", func(h *powerUpdateHarness) { powerStatusNow(same, checked, true) }},
		{"ready", "ready", "1.1.0", func(h *powerUpdateHarness) {
			powerStatusNow(newer, checked, true)
			h.offer = powerOffer{Version: "1.1.0", Staged: true}
		}},
		{"downloading", "getting", "1.1.0", func(h *powerUpdateHarness) {
			powerStatusNow(newer, checked, true)
			h.offer = powerOffer{Version: "1.1.0"}
			powerStagingFn = func() bool { return true }
		}},
		{"installed, not restarted", "restart_pending", "1.1.0", func(h *powerUpdateHarness) {
			powerStatusNow(newer, checked, true)
			autoUpdatePendingRestart = func() string { return "1.1.0" }
		}},
		{"installing", "installing", "1.1.0", func(h *powerUpdateHarness) {
			powerStatusNow(newer, checked, true)
			updateProgressFn = func() selfupdate.Progress { return selfupdate.Progress{Step: selfupdate.PhaseInstalling} }
		}},
		{"no internet", "offline", "1.0.0", func(h *powerUpdateHarness) { powerStatusNow(updates.Status{}, checked, false) }},
		{"not looked yet", "not_checked", "1.0.0", func(h *powerUpdateHarness) { powerStatusNow(updates.Status{}, time.Time{}, false) }},
		{"looking switched off", "checks_off", "1.0.0", func(h *powerUpdateHarness) { h.t.Setenv("UT_UPDATE_CHECK", "0") }},
		{"a test build", "test_build", "dev", func(h *powerUpdateHarness) {
			autoUpdateBuildVersion = func() string { return "dev" }
			powerRunningVersion = func() string { return "dev" }
		}},
		{"a build ahead of the release", "test_build", "1.0.0", func(h *powerUpdateHarness) {
			powerStatusNow(updates.Status{Latest: "1.1.0", HeldBack: true}, checked, true)
		}},
		{"file for this till not there yet", "not_ready", "1.1.0", func(h *powerUpdateHarness) {
			powerStatusNow(updates.Status{Latest: "1.1.0", NotReady: true}, checked, true)
		}},
		{"no file for this system", "no_file", "1.1.0", func(h *powerUpdateHarness) {
			powerStatusNow(updates.Status{Latest: "1.1.0", NoFile: true}, checked, true)
		}},
		{"additional till, file not there yet", "not_ready", "1.1.0", func(h *powerUpdateHarness) {
			h.replica("1.1.0")
			powerStatusNow(updates.Status{Latest: "1.1.0", NotReady: true}, checked, true)
		}},
		{"store build", "store", "1.0.0", func(h *powerUpdateHarness) {
			h.t.Cleanup(buildinfo.OverrideChannelForTest(buildinfo.ChannelPlay))
		}},
		{"App Store build", "store", "1.0.0", func(h *powerUpdateHarness) {
			h.t.Cleanup(buildinfo.OverrideChannelForTest(buildinfo.ChannelAppStore))
		}},
		{"Android, newer version", "android", "1.1.0", func(h *powerUpdateHarness) {
			autoUpdateGOOS = "android"
			powerStatusNow(newer, checked, true)
		}},
		{"Android, up to date", "current", "1.0.0", func(h *powerUpdateHarness) {
			autoUpdateGOOS = "android"
			powerStatusNow(same, checked, true)
		}},
		{"cannot replace itself", "manual", "1.1.0", func(h *powerUpdateHarness) {
			powerStatusNow(newer, checked, true)
			updateApplySupported = func() bool { return false }
		}},
		{"additional till, same version", "main_current", "1.0.0", func(h *powerUpdateHarness) { h.replica("1.0.0") }},
		{"additional till, main till not reached", "main_unknown", "1.0.0", func(h *powerUpdateHarness) { h.replica("") }},
		{"additional till never offers latest", "main_current", "1.0.0", func(h *powerUpdateHarness) {
			h.replica("1.0.0")
			powerStatusNow(newer, checked, true)
		}},
		{"additional till behind, cannot install", "manual", "1.1.0", func(h *powerUpdateHarness) {
			h.replica("1.1.0")
			updateApplySupported = func() bool { return false }
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newPowerUpdateHarness(t)
			c.set(h)
			body := h.panel(t)
			if !strings.Contains(body, `data-update-state="`+c.want+`"`) {
				t.Fatalf("want state %q:\n%s", c.want, body)
			}
			line := body[strings.Index(body, `data-testid="power-update-line"`):]
			line = line[:strings.Index(line, "</p>")]
			if !strings.Contains(line, c.says) || strings.Contains(line, "power.update") || strings.Contains(line, "%!") {
				t.Fatalf("line does not read well: %s", line)
			}
			if c.want != "ready" && strings.Contains(body, `data-power-action="update"`) {
				t.Fatal("an update button without an update that is ready")
			}
		})
	}
}

func TestPowerPanel_AndroidUpdateButtonHasPINAndVersion(t *testing.T) {
	h := newPowerUpdateHarness(t)
	oldGOOS := autoUpdateGOOS
	autoUpdateGOOS = "android"
	t.Cleanup(func() { autoUpdateGOOS = oldGOOS })
	powerStatusNow(updates.Status{Latest: "1.1.0", Available: true}, time.Now(), true)
	body := h.panel(t)
	for _, want := range []string{`data-testid="power-update-android"`, `data-testid="power-pin"`, "1.1.0"} {
		if !strings.Contains(body, want) {
			t.Fatalf("Android panel missing %q:\n%s", want, body)
		}
	}

	// A non-Android panel must not expose the Android installer action.
	autoUpdateGOOS = "linux"
	body = h.panel(t)
	if strings.Contains(body, `data-testid="power-update-android"`) {
		t.Fatalf("non-Android panel has Android update button:\n%s", body)
	}
}

func TestPowerUpdateWithoutPINUsesStaffSessionAndAudits(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.offer = powerOffer{Version: "1.1.0", Staged: true}
	if err := h.d.Settings.Set(t.Context(), "security.power_pin", ""); err != nil {
		t.Fatal(err)
	}
	rec := h.act("update", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("update without PIN = %d: %s", rec.Code, rec.Body.String())
	}
	var actor, detail string
	if err := h.d.Db.QueryRowContext(t.Context(), `SELECT actor_id, data_json FROM audit_log WHERE action='till_update' ORDER BY created_at DESC LIMIT 1`).Scan(&actor, &detail); err != nil {
		t.Fatal(err)
	}
	if actor != mgrUser.ID || !strings.Contains(detail, `"pin":false`) {
		t.Fatalf("audit actor=%q detail=%s", actor, detail)
	}
}

// The last try failed: the panel says why, and the till can be used and closed.
func TestPowerPanel_SaysThatTheLastTryFailed(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.offer = powerOffer{Version: "1.1.0", Staged: true, Auto: true}
	powerUpdateFailed("1.1.0", errors.New("install: disk full"))
	body := h.panel(t)
	if !strings.Contains(body, `data-testid="power-update-failed"`) || strings.Contains(body, "disk full") {
		t.Fatalf("want the failure in plain words, never the raw error:\n%s", body)
	}
}

// The hourly look can be an hour old: opening the panel looks again, briefly,
// and not on every opening.
func TestPowerPanel_LooksForANewVersionWhenOpened(t *testing.T) {
	h := newPowerUpdateHarness(t)
	var asked atomic.Int32
	last := time.Now().Add(-time.Hour)
	powerCheckNow = func(context.Context) { asked.Add(1); last = time.Now() }
	powerLastCheck = func() (time.Time, bool) { return last, true }
	h.panel(t)
	h.panel(t)
	if asked.Load() != 1 {
		t.Fatalf("asked %d times, want once", asked.Load())
	}
	last = time.Now().Add(-time.Hour)
	h.replica("1.0.0")
	h.panel(t)
	if asked.Load() != 1 {
		t.Fatal("an additional till never asks for the latest version")
	}
}

// The real start: the install gets the shared idle rule, and gives up in time
// so the till sells again.
func TestPowerUpdateStart_InstallsOnlyWhenIdle(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.d.SwitchGate = newSwitchGate()
	oldPrep := updateApplyPrepare
	t.Cleanup(func() { updateApplyPrepare = oldPrep })
	var idle func() bool
	var bounded bool
	updateApplyPrepare = func(ctx context.Context, f func() bool) (func() error, error) {
		idle = f
		_, bounded = ctx.Deadline()
		return func() error { return nil }, nil
	}
	if err := powerUpdateStart(t.Context(), h.d, powerOffer{Version: "1.1.0"}); err != nil {
		t.Fatal(err)
	}
	if idle == nil || !bounded {
		t.Fatalf("idle given=%v, time limit=%v", idle != nil, bounded)
	}
	leave, _ := h.d.SwitchGate.Enter(t.Context(), time.Second)
	defer leave()
	if idle() {
		t.Fatal("a refund is running: the install must wait")
	}
}

func TestPowerUpdate_NoUpdate_Unsupported(t *testing.T) {
	h := newPowerUpdateHarness(t)
	rec := h.act("update", tillRestartTestPIN)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no update ready = %d: %s", rec.Code, rec.Body.String())
	}
	if h.starts.Load() != 0 {
		t.Fatal("started an update that was never offered")
	}
}

func TestPowerUpdate_PINAndBusyRefusals(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.offer = powerOffer{Version: "1.1.0"}
	if rec := h.act("update", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("blank PIN = %d", rec.Code)
	}
	if rec := h.act("update", "000000"); rec.Code != http.StatusForbidden {
		t.Fatalf("wrong PIN = %d", rec.Code)
	}
	scan(t, h.d)
	rec := h.act("update", tillRestartTestPIN)
	if rec.Code != http.StatusConflict {
		t.Fatalf("open sale = %d: %s", rec.Code, rec.Body.String())
	}
	if code, msg := envErr(t, rec); code != "sale_open" || msg == "" {
		t.Fatalf("code=%q msg=%q", code, msg)
	}
	if _, ok := h.note(); ok || h.starts.Load() != 0 || tillRestarting() {
		t.Fatal("a refused update left a note, started, or left the till going down")
	}
}

func TestPowerUpdate_WritesTheNoteThenStartsTheUpdate(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.offer = powerOffer{Version: "1.1.0"}
	rec := h.act("update", tillRestartTestPIN)
	if rec.Code != http.StatusOK {
		t.Fatalf("update = %d: %s", rec.Code, rec.Body.String())
	}
	d := envData(t, rec.Body.String())
	if d["updating"] != true || d["version"] != "1.1.0" || d["then"] != "off" {
		t.Fatalf("answer = %v", d)
	}
	n, ok := h.note()
	if !ok || n.Action != powerctl.AfterOff || n.Version != "1.1.0" || n.By != "mgr1" {
		t.Fatalf("note = %+v ok=%v", n, ok)
	}
	if h.starts.Load() != 1 {
		t.Fatalf("update started %d times", h.starts.Load())
	}
	if h.effects() != 0 {
		t.Fatal("the old version must not close or turn off: the new one does, after it started")
	}
	if tillRestarting() {
		t.Fatal("the till must keep selling until the update file is ready (TestPowerUpdate_SellsUntilTheFileIsReady)")
	}
	var n2 int
	if err := h.d.Db.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM audit_log WHERE action = 'till_update' AND actor_id = 'mgr1'`).Scan(&n2); err != nil || n2 != 1 {
		t.Fatalf("audit rows = %d err=%v", n2, err)
	}
}

func TestPowerUpdate_StartRefused_NothingLeftBehind(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.offer = powerOffer{Version: "1.1.0"}
	h.startErr = errors.New("boom")
	rec := h.act("update", tillRestartTestPIN)
	if rec.Code < 500 {
		t.Fatalf("failed start = %d: %s", rec.Code, rec.Body.String())
	}
	if code, msg := envErr(t, rec); code != "update_failed" || msg == "" || strings.Contains(msg, "boom") {
		t.Fatalf("code=%q msg=%q (raw error text must never reach the screen)", code, msg)
	}
	if _, ok := h.note(); ok || tillRestarting() {
		t.Fatal("a failed start left the note or the going-down flag")
	}
}

func TestPowerClose_InstallsADownloadedUpdateFirst(t *testing.T) {
	for _, a := range []string{"close", "off"} {
		t.Run(a, func(t *testing.T) {
			h := newPowerUpdateHarness(t)
			h.offer = powerOffer{Version: "1.1.0", Staged: true, Auto: true}
			rec := h.act(a, tillRestartTestPIN)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s = %d: %s", a, rec.Code, rec.Body.String())
			}
			if d := envData(t, rec.Body.String()); d["updating"] != true || d["then"] != a {
				t.Fatalf("answer = %v", d)
			}
			if n, ok := h.note(); !ok || string(n.Action) != a {
				t.Fatalf("note = %+v ok=%v", n, ok)
			}
			if h.starts.Load() != 1 || h.effects() != 0 {
				t.Fatalf("starts=%d effects=%d", h.starts.Load(), h.effects())
			}
		})
	}
}

func TestPowerClose_PlainWhenNothingToInstallByItself(t *testing.T) {
	cases := map[string]powerOffer{
		"no update":             {},
		"not downloaded yet":    {Version: "1.1.0", Auto: true},
		"automatic updates off": {Version: "1.1.0", Staged: true},
	}
	for name, offer := range cases {
		t.Run(name, func(t *testing.T) {
			h := newPowerUpdateHarness(t)
			h.offer = offer
			if rec := h.act("close", tillRestartTestPIN); rec.Code != http.StatusOK {
				t.Fatalf("close = %d: %s", rec.Code, rec.Body.String())
			}
			h.waitCloses(t, 1)
			if h.starts.Load() != 0 || h.closes.Load() != 1 {
				t.Fatalf("starts=%d closes=%d", h.starts.Load(), h.closes.Load())
			}
			if _, ok := h.note(); ok {
				t.Fatal("a plain close wrote a note")
			}
		})
	}
}

func TestPowerRestart_NeverInstallsByItself(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.offer = powerOffer{Version: "1.1.0", Staged: true, Auto: true}
	if rec := h.act("restart", tillRestartTestPIN); rec.Code != http.StatusOK {
		t.Fatalf("restart = %d", rec.Code)
	}
	if h.starts.Load() != 0 || h.restarts.Load() != 1 {
		t.Fatal("Restart app is used mid-day: it must stay a plain restart")
	}
}

// The update at closing must never stop a till from closing: when it cannot
// start, the same press closes, and that version is left alone afterwards.
func TestPowerClose_UpdateCannotStart_ClosesAnyway(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.offer = powerOffer{Version: "1.1.0", Staged: true, Auto: true}
	h.startErr = errors.New("boom")
	if rec := h.act("close", tillRestartTestPIN); rec.Code != http.StatusOK {
		t.Fatalf("close = %d: %s", rec.Code, rec.Body.String())
	}
	h.waitCloses(t, 1)
	if h.closes.Load() != 1 {
		t.Fatal("the till did not close")
	}
	if _, ok := h.note(); ok {
		t.Fatal("note left behind")
	}
	if body := h.panel(t); strings.Contains(body, `data-testid="power-auto-update-note"`) {
		t.Fatal("that version failed once: closing must not promise it again in this run")
	}
}

func TestPowerUpdate_FailedLater_ClearsEverything(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.offer = powerOffer{Version: "1.1.0", Staged: true, Auto: true}
	if rec := h.act("off", tillRestartTestPIN); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	powerUpdateFailed("1.1.0", errors.New("install: disk full"))
	if _, ok := h.note(); ok || tillRestarting() {
		t.Fatal("a failed update left the note or the going-down flag")
	}
	rec := h.do(http.MethodGet, "/api/power/update-status", "")
	d := envData(t, rec.Body.String())
	if d["state"] != "failed" || d["message"] == "" || strings.Contains(d["message"].(string), "disk full") {
		t.Fatalf("status = %v", d)
	}
	// The next Turn off is a plain one.
	if rec := h.act("off", tillRestartTestPIN); rec.Code != http.StatusOK || h.offs.Load() != 1 || h.starts.Load() != 1 {
		t.Fatalf("second press: code=%d offs=%d starts=%d", rec.Code, h.offs.Load(), h.starts.Load())
	}
}

func TestPowerAfterUpdate_NewVersionActsOnTheNote(t *testing.T) {
	h := newPowerUpdateHarness(t)
	repo := data.NewPOSRepo(h.d.Db)
	write := func(a powerctl.AfterAction, v string) {
		t.Helper()
		if err := powerctl.WriteAfterUpdate(h.dir, powerctl.AfterUpdateNote{Action: a, Version: v, By: "mgr1", At: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}

	write(powerctl.AfterClose, "1.0.0") // powerRunningVersion is 1.0.0: the update arrived
	powerAfterUpdateRun(h.d, repo)
	if h.closes.Load() != 1 || h.offs.Load() != 0 {
		t.Fatalf("closes=%d offs=%d", h.closes.Load(), h.offs.Load())
	}
	var n int
	if err := h.d.Db.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM audit_log WHERE action = 'till_close' AND actor_id = 'mgr1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit rows = %d err=%v", n, err)
	}
	if _, ok := h.note(); ok {
		t.Fatal("the note must be gone after one use")
	}
	endTillRestart()

	write(powerctl.AfterOff, "1.0.0")
	powerAfterUpdateRun(h.d, repo)
	if h.offs.Load() != 1 {
		t.Fatalf("offs=%d", h.offs.Load())
	}
	endTillRestart()

	// The update did not arrive (still the old version): stay open.
	write(powerctl.AfterOff, "1.1.0")
	powerAfterUpdateRun(h.d, repo)
	if h.offs.Load() != 1 || h.closes.Load() != 1 {
		t.Fatal("acted on a note for a version that is not running")
	}

	// Someone is already selling: never close under them.
	write(powerctl.AfterClose, "1.0.0")
	scan(t, h.d)
	powerAfterUpdateRun(h.d, repo)
	if h.closes.Load() != 1 {
		t.Fatal("closed the till under an open sale")
	}
}

func TestPowerUpdateStatus_Idle(t *testing.T) {
	h := newPowerUpdateHarness(t)
	rec := h.do(http.MethodGet, "/api/power/update-status", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if d := envData(t, rec.Body.String()); d["state"] != "idle" || d["running_version"] != "1.0.0" {
		t.Fatalf("status = %v", d)
	}
}

func TestPowerUpdate_DemoTillDeniesTheNewRoutes(t *testing.T) {
	for _, k := range []string{"POST /api/power/update", "GET /api/power/update-status"} {
		if !demoDeniedRoutes[k] {
			t.Errorf("%s is not denied on a demo till", k)
		}
	}
}

func powerUpdateReset() {
	u := &powerUpdateRun
	u.Lock()
	defer u.Unlock()
	u.running, u.version, u.then, u.failedFor, u.failedErr, u.afterStart, u.held, u.stop = false, "", "", "", nil, nil, false, nil
}

// A downloaded copy of an older release must not hide a newer one: the
// container run (ut-docs#8701) kept offering a broken 0.46.4 while 0.46.5 was out.
func TestPowerUpdateOffer_NewerReleaseThanTheDownloadedOne(t *testing.T) {
	h := newPowerUpdateHarness(t)
	old := autoUpdateStagedVersion
	t.Cleanup(func() { autoUpdateStagedVersion = old })
	autoUpdateStagedVersion = func() string { return "1.1.0" }
	powerStatusNow(updates.Status{Available: true, Latest: "1.2.0"}, time.Now(), true)
	if o := powerUpdateOffer(t.Context(), h.d); o.Version != "1.2.0" || o.Staged {
		t.Fatalf("newer release out: offer = %+v", o)
	}
	powerStatusNow(updates.Status{}, time.Now(), false) // no internet: what is on the till
	if o := powerUpdateOffer(t.Context(), h.d); o.Version != "1.1.0" || !o.Staged {
		t.Fatalf("offline: offer = %+v", o)
	}
}

// Review of PR 3179: the note must only ask for a close the till would accept.
func TestDayOpen_OnlyWhenTheDayCanBeClosed(t *testing.T) {
	h := newPowerUpdateHarness(t)
	repo := data.NewPOSRepo(h.d.Db)
	now := time.Now()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.d.Db.ExecContext(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO sales (id, receipt_no, status, sale_type, subtotal, total, created_at) VALUES ('d1', 'D1', 'completed', 'sale', 100, 100, ?)`, now.UTC().Format(time.RFC3339))
	if !dayOpen(t.Context(), h.d, repo) {
		t.Fatal("a sale and no close: want the note")
	}
	// A promoted till: the previous main till closed that sale's day.
	floor := now.Add(time.Minute).UTC().Format("2006-01-02 15:04:05")
	if err := h.d.Settings.Set(t.Context(), data.EODWindowFloorKey, floor); err != nil {
		t.Fatal(err)
	}
	if dayOpen(t.Context(), h.d, repo) {
		t.Fatal("the sale is in the previous main till's close: no note")
	}
	if err := h.d.Settings.Set(t.Context(), data.EODWindowFloorKey, ""); err != nil {
		t.Fatal(err)
	}
	// Closed today, then one more sale: today cannot be closed a second time.
	exec(`INSERT INTO report_archive (id, kind, period, content_json, created_at) VALUES ('dz', 'eod', 'p', '{}', ?)`, now.Add(-2*time.Second).UTC().Format("2006-01-02 15:04:05"))
	if dayOpen(t.Context(), h.d, repo) {
		t.Fatal("today is closed already: no note")
	}
}

// Review of PR 3179: a second press after a failed try must not read the old
// failure, and a try that ended must not restart the till later.
func TestPowerWatchFollow_SecondPress(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.replica("1.1.0")
	oldPoll, oldHold := powerUpdatePoll, powerUpdateHold
	t.Cleanup(func() { powerUpdatePoll, powerUpdateHold = oldPoll, oldHold; followForced.set("") })
	powerUpdatePoll = 5 * time.Millisecond
	set := func(k, v string) {
		t.Helper()
		if err := h.d.Settings.Set(t.Context(), k, v); err != nil {
			t.Fatal(err)
		}
	}
	failed := func() bool {
		powerUpdateRun.Lock()
		defer powerUpdateRun.Unlock()
		return powerUpdateRun.failedErr != nil
	}
	watch := func(d *common.Deps) {
		ctx, cancel := context.WithTimeout(context.Background(), powerUpdateHold)
		defer cancel()
		powerWatchFollow(ctx, d, "1.1.0")
	}
	set(keyFollowAttempted, "1.1.0")
	set(keyFollowError, "failed:network")

	powerUpdateHold = 30 * time.Second
	followForced.set("1.1.0")
	powerUpdateBegin("1.1.0", powerctl.AfterClose)
	done := make(chan struct{})
	go func() { watch(h.d); close(done) }()
	time.Sleep(150 * time.Millisecond)
	if failed() {
		t.Fatal("the press was not acted on yet, but the old failure was reported")
	}
	followForced.set("") // the scheduler takes the press; the settings say it failed again
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the new failure was not reported")
	}
	if !failed() {
		t.Fatal("want failed")
	}

	powerUpdateHold = 50 * time.Millisecond
	followForced.set("1.1.0")
	powerUpdateBegin("1.1.0", powerctl.AfterClose)
	watch(h.d)
	if !failed() || followForced.get() != "" {
		t.Fatalf("time is up: failed=%v, press still waiting=%q", failed(), followForced.get())
	}
}

// powerSlowUpdate starts "Update and close" with the real start and an install
// that first "downloads" until the returned func is called.
func powerSlowUpdate(t *testing.T, h *powerUpdateHarness) (downloaded func(), result chan error) {
	t.Helper()
	h.d.SwitchGate = newSwitchGate()
	h.offer = powerOffer{Version: "1.1.0"}
	powerUpdateStartFn = powerUpdateStart // the harness puts the old one back
	oldPrep := updateApplyPrepare
	ready := make(chan struct{})
	result = make(chan error, 1)
	updateApplyPrepare = func(ctx context.Context, idle func() bool) (func() error, error) {
		return func() (err error) {
			defer func() { result <- err }()
			select {
			case <-ready:
			case <-ctx.Done():
				return ctx.Err()
			}
			for !idle() {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(2 * time.Millisecond):
				}
			}
			return ctx.Err()
		}, nil
	}
	t.Cleanup(func() { updateApplyPrepare = oldPrep; endTillRestart() })
	if rec := h.actThen("update", "close", tillRestartTestPIN); rec.Code != http.StatusOK {
		t.Fatalf("update = %d: %s", rec.Code, rec.Body.String())
	}
	return func() { close(ready) }, result
}

func powerResult(t *testing.T, result chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the install did not end")
		return nil
	}
}

// Review of PR 3179, finding 6: no internet or a slow line must never stop
// the shop from selling. The till goes down only once the file is ready.
func TestPowerUpdate_SellsUntilTheFileIsReady(t *testing.T) {
	h := newPowerUpdateHarness(t)
	downloaded, result := powerSlowUpdate(t, h)
	if tillRestarting() {
		t.Fatal("the till refuses sales while the update downloads")
	}
	downloaded()
	if err := powerResult(t, result); err != nil {
		t.Fatal(err)
	}
	if !tillRestarting() {
		t.Fatal("no basket edit may slip in while the files are swapped")
	}
}

// A sale that starts while the update downloads wins: the update is stopped
// and the till neither restarts nor closes later.
func TestPowerUpdate_ANewSaleStopsIt(t *testing.T) {
	h := newPowerUpdateHarness(t)
	_, result := powerSlowUpdate(t, h)
	if !h.d.Engine.BeginBasketEdit() {
		t.Fatal("no basket edit")
	}
	refused := tillRestartRefusesEdit(h.d)
	h.d.Engine.EndBasketEdit()
	if refused {
		t.Fatal("the scan was refused")
	}
	if err := powerResult(t, result); err == nil {
		t.Fatal("the update went on")
	}
	var d map[string]any
	for i := 0; i < 400; i++ {
		if d = envData(t, h.do(http.MethodGet, "/api/power/update-status", "").Body.String()); d["state"] == "failed" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if d["state"] != "failed" || !strings.Contains(d["message"].(string), "A sale was started") {
		t.Fatalf("status = %v", d)
	}
	if _, ok := h.note(); ok || tillRestarting() {
		t.Fatal("the note or the going-down flag was left behind")
	}
}

// Close app during the download closes at once; the update is left for later.
func TestPowerClose_DuringTheDownload(t *testing.T) {
	h := newPowerUpdateHarness(t)
	_, result := powerSlowUpdate(t, h)
	if rec := h.act("close", tillRestartTestPIN); rec.Code != http.StatusOK {
		t.Fatalf("close = %d: %s", rec.Code, rec.Body.String())
	}
	h.waitCloses(t, 1)
	if h.closes.Load() != 1 {
		t.Fatal("the till did not close")
	}
	if err := powerResult(t, result); err == nil {
		t.Fatal("the update went on while the till closes")
	}
	for i := 0; i < 400 && powerUpdateFailure("en") == ""; i++ {
		time.Sleep(5 * time.Millisecond)
	}
}

// The panel's own sentence: the shared one sends people to the status bar.
func TestPowerFailureText_NoAnswer(t *testing.T) {
	err := &selfupdate.StepError{Step: selfupdate.StepRelease, Tries: 1, Transient: true, Err: errors.New("no route")}
	got := powerFailureText("en", err)
	if !strings.Contains(got, "press the update button here again") || strings.Contains(got, "status bar") {
		t.Fatalf("text = %q", got)
	}
}

// The three tests above failed after any test whose routes had been stopped.
func TestPowerUpdateHarness_IgnoresAStoppedContext(t *testing.T) {
	old := updateApplyBgCtx
	t.Cleanup(func() { updateApplyBgCtx = old })
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	updateApplyBgCtx = stopped
	t.Run("run", TestPowerUpdate_SellsUntilTheFileIsReady)
}

// powerWaitFailed waits until the panel would show a failed update.
func (h *powerUpdateHarness) powerWaitFailed(t *testing.T) {
	t.Helper()
	var d map[string]any
	for i := 0; i < 600; i++ {
		if d = envData(t, h.do(http.MethodGet, "/api/power/update-status", "").Body.String()); d["state"] == "failed" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if d["state"] != "failed" || d["message"] == "" {
		t.Fatalf("status = %v, want failed with a message", d)
	}
	if _, ok := h.note(); ok || tillRestarting() {
		t.Fatalf("after a caught panic: note left=%v, sales blocked=%v", ok, tillRestarting())
	}
	if !h.d.Engine.BeginBasketEdit() {
		t.Fatal("no basket edit")
	}
	defer h.d.Engine.EndBasketEdit()
	if tillRestartRefusesEdit(h.d) {
		t.Fatal("the till refuses a sale")
	}
}

// A caught panic in the install must end the update like any failure: the
// panel says so and the till sells, also when the till was already going down.
func TestPowerUpdate_PanicInTheInstall(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.d.SwitchGate = newSwitchGate()
	h.offer = powerOffer{Version: "1.1.0"}
	powerUpdateStartFn = powerUpdateStart
	oldPrep := updateApplyPrepare
	t.Cleanup(func() { updateApplyPrepare = oldPrep; endTillRestart() })
	updateApplyPrepare = func(_ context.Context, idle func() bool) (func() error, error) {
		return func() error {
			for !idle() {
				time.Sleep(2 * time.Millisecond)
			}
			panic("swap")
		}, nil
	}
	if rec := h.actThen("update", "close", tillRestartTestPIN); rec.Code != http.StatusOK {
		t.Fatalf("update = %d: %s", rec.Code, rec.Body.String())
	}
	h.powerWaitFailed(t)
}

// The same for the watcher on an additional till.
func TestPowerUpdate_PanicInTheFollowWatcher(t *testing.T) {
	h := newPowerUpdateHarness(t)
	oldPoll := powerUpdatePoll
	powerUpdatePoll = time.Millisecond
	t.Cleanup(func() { powerUpdatePoll = oldPoll; followForced.set("") })
	broken := &common.Deps{} // no Settings: reading the follow state panics
	powerUpdateBegin("1.1.0", powerctl.AfterClose)
	if err := powerUpdateStart(t.Context(), broken, powerOffer{Version: "1.1.0", Replica: true}); err != nil {
		t.Fatal(err)
	}
	followForced.set("") // the scheduler took the press
	h.powerWaitFailed(t)
}

// The new version's own closing: a caught panic leaves it open and selling,
// and the panel does not wait for a close that will not come.
func TestPowerAfterUpdate_PanicWhileClosing(t *testing.T) {
	h := newPowerUpdateHarness(t)
	oldClose := powerCloseFn
	t.Cleanup(func() { powerCloseFn = oldClose; endTillRestart() })
	powerCloseFn = func() error { panic("close") }
	if err := powerctl.WriteAfterUpdate(h.dir, powerctl.AfterUpdateNote{Action: powerctl.AfterClose, Version: "1.0.0", By: "mgr1", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	powerAfterUpdateRun(h.d, data.NewPOSRepo(h.d.Db))
	if d := envData(t, h.do(http.MethodGet, "/api/power/update-status", "").Body.String()); d["state"] != "idle" || tillRestarting() {
		t.Fatalf("status = %v, sales blocked = %v", d, tillRestarting())
	}
}
