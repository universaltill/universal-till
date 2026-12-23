package pages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/powerctl"
)

// ut-docs#8701 / ADR-0281: End of day and "Update and close" on the Power
// panel, and a downloaded update installed when the till is closed.

type powerUpdateHarness struct {
	*powerHarness
	offer    powerOffer
	starts   atomic.Int32
	startErr error
	dir      string
}

func newPowerUpdateHarness(t *testing.T) *powerUpdateHarness {
	t.Helper()
	h := &powerUpdateHarness{powerHarness: newPowerHarness(t), dir: t.TempDir()}
	oldOffer, oldStart, oldDir, oldRun, oldDelay := powerUpdateOfferFn, powerUpdateStartFn, powerNoteDir, powerRunningVersion, powerAfterStartDelay
	powerUpdateOfferFn = func(context.Context, *common.Deps) powerOffer { return h.offer }
	powerUpdateStartFn = func(context.Context, *common.Deps, powerOffer) error { h.starts.Add(1); return h.startErr }
	powerNoteDir = func() string { return h.dir }
	powerRunningVersion = func() string { return "1.0.0" }
	powerAfterStartDelay = 0
	powerUpdateReset()
	t.Cleanup(func() {
		powerUpdateOfferFn, powerUpdateStartFn, powerNoteDir, powerRunningVersion, powerAfterStartDelay = oldOffer, oldStart, oldDir, oldRun, oldDelay
		powerUpdateReset()
	})
	return h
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
	return powerctl.PeekAfterUpdate(h.dir)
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

func TestPowerPanel_UpdateEntryOnlyWhenAnUpdateIsReady(t *testing.T) {
	h := newPowerUpdateHarness(t)
	if body := h.panel(t); strings.Contains(body, `data-testid="power-update"`) {
		t.Fatal("no update ready: the entry must not be drawn")
	}
	h.offer = powerOffer{Version: "1.1.0"}
	body := h.panel(t)
	if !strings.Contains(body, `data-testid="power-update"`) || !strings.Contains(body, "1.1.0") {
		t.Fatalf("update ready: want the entry with its version:\n%s", body)
	}
	if !strings.Contains(body, `data-power-then="off"`) {
		t.Fatalf("a device that can turn itself off: the entry is 'Update and turn off':\n%s", body)
	}
	h.offOK = false
	if body = h.panel(t); !strings.Contains(body, `data-power-then="close"`) {
		t.Fatalf("no power-off here: the entry is 'Update and close':\n%s", body)
	}
	h.closeKind = powerctl.CloseNone
	if body = h.panel(t); !strings.Contains(body, `data-power-then="restart"`) {
		t.Fatalf("neither: the entry is 'Update and restart':\n%s", body)
	}
}

func TestPowerPanel_SaysWhenCloseInstallsTheUpdateFirst(t *testing.T) {
	h := newPowerUpdateHarness(t)
	h.offer = powerOffer{Version: "1.1.0", Staged: true, Auto: true}
	body := h.panel(t)
	if !strings.Contains(body, `data-testid="power-auto-update-note"`) {
		t.Fatalf("downloaded update + automatic updates on: Close/Turn off must say they install it first:\n%s", body)
	}
	if strings.Contains(body, `data-testid="power-update"`) {
		t.Fatal("Close and Turn off already install it: no second, identical entry")
	}
	h.offer.Auto = false
	body = h.panel(t)
	if strings.Contains(body, `data-testid="power-auto-update-note"`) || !strings.Contains(body, `data-testid="power-update"`) {
		t.Fatalf("automatic updates off: no note, and the explicit entry is back:\n%s", body)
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
	if !tillRestarting() {
		t.Fatal("no basket edit may slip in while the update installs")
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
