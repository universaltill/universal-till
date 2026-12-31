package pages

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/androidupdate/installgate"
	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/powerctl"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/updates"
)

// The findings of the independent review of the one update popup (2026-12-31),
// and "Stop, update later" while an update is only being downloaded.

var testCoffee = pos.BasketLine{SKU: "sku-1", Name: "Coffee", Qty: 1, PriceCents: 250}

func progressIs(t *testing.T, step selfupdate.Phase) {
	t.Helper()
	orig := updateProgressFn
	t.Cleanup(func() { updateProgressFn = orig })
	updateProgressFn = func() selfupdate.Progress { return selfupdate.Progress{Step: step} }
}

// Finding 1: the Power route's status says why an install waits, else the popup
// has no Close for up to powerUpdateHold.
func TestPowerUpdateStatus_SaysWhyItWaits(t *testing.T) {
	h := newPowerUpdateHarness(t)
	if !powerUpdateBegin("1.1.0", powerctl.AfterRestart) {
		t.Fatal("not started")
	}
	h.d.Engine.AddLineWithModifiers(testCoffee, 1, nil)
	status := func() string {
		return h.doAs(http.MethodGet, "/api/power/update-status?lang=en", url.Values{}, cashUser).Body.String()
	}
	progressIs(t, selfupdate.PhaseInstalling)
	if got, _ := envData(t, status())["waiting"].(string); got != httpx.T("en", "update.box.waiting") {
		t.Errorf("waiting = %q", got)
	}
	progressIs(t, selfupdate.PhaseDownloading)
	if got, _ := envData(t, status())["waiting"].(string); got != "" {
		t.Errorf("a download waits for nothing: %q", got)
	}
}

// Finding 2: an additional till never gets ahead of its main till.
func TestUpdateBox_AdditionalTillLevelWithItsMainTill(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	mux := http.NewServeMux()
	registerUpdateAPI(mux, d)
	latest := updates.Status{Latest: "9.9.9", Available: true}
	stubBox(t, "linux", powerOffer{}, latest)
	origVer, origPrep, origNow := autoUpdateBuildVersion, updateApplyPrepare, updateApplyCheckNow
	t.Cleanup(func() {
		autoUpdateBuildVersion, updateApplyPrepare, updateApplyCheckNow = origVer, origPrep, origNow
	})
	autoUpdateBuildVersion = func() string { return "1.0.0" }
	updateApplySupported = func() bool { return true }
	updateApplyCheckNow = func(context.Context) updates.Status { return latest }
	prepared := 0
	updateApplyPrepare = func(context.Context, func() bool) (func() error, error) {
		prepared++
		return func() error { return nil }, nil
	}
	for k, v := range map[string]string{"sync.primary_url": "http://127.0.0.1:1", keyMainVersion: "1.0.0"} {
		if err := d.Settings.Set(t.Context(), k, v); err != nil {
			t.Fatal(err)
		}
	}
	want := httpx.T("en", "update.box.main_till")
	for _, goos := range []string{"linux", "android", "windows"} {
		autoUpdateGOOS = goos
		if o := getOffer(t, d, mgrUser); o.Kind != "none" || o.Text != want {
			t.Errorf("%s: offer = %+v", goos, o)
		}
	}
	rec := postForm(mux, "/api/update/apply?lang=en", url.Values{}, &mgrUser)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), want) || prepared != 0 {
		t.Errorf("apply = %d %s, prepared %d", rec.Code, rec.Body, prepared)
	}
}

// Finding 6: a restart that never happened is said at once, not after minutes
// of "Restarting…".
func TestUpdateBox_PendingRestartComesFirst(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	stubBox(t, "linux", powerOffer{}, updates.Status{Latest: "9.9.9", Available: true})
	orig := autoUpdatePendingRestart
	t.Cleanup(func() { autoUpdatePendingRestart = orig })
	autoUpdatePendingRestart = func() string { return "9.9.9" }
	progressIs(t, selfupdate.PhaseRestarting)
	if o := getOffer(t, d, mgrUser); o.Active || o.Kind != "none" || o.Text != httpx.T("en", "status.update_restart_pending") {
		t.Errorf("offer = %+v", o)
	}
	progressIs(t, selfupdate.PhaseDownloading) // a new try under way is still shown
	if o := getOffer(t, d, mgrUser); !o.Active {
		t.Errorf("offer = %+v", o)
	}
}

func waitForUpdate(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never: " + what)
		}
	}
}

// forgetStops leaves no stopped update behind: the mark belongs to the process,
// and the next test's status would read "stopped" instead of its own failure.
func forgetStops(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		updateStop.Lock()
		defer updateStop.Unlock()
		updateStop.stop, updateStop.done, updateStop.held, updateStop.stopped = nil, nil, false, false
	})
}

// stoppableApply is an apply that downloads until it is stopped or let through,
// then asks idle before it installs, as the real one does.
func stoppableApply(t *testing.T) (downloaded chan struct{}, installed chan bool) {
	t.Helper()
	forgetStops(t)
	downloaded, installed = make(chan struct{}), make(chan bool, 1)
	orig := updateApplyPrepare
	t.Cleanup(func() { updateApplyPrepare = orig })
	updateApplyPrepare = func(ctx context.Context, idle func() bool) (func() error, error) {
		return func() error {
			select {
			case <-ctx.Done():
				installed <- false
				return ctx.Err()
			case <-downloaded:
			}
			installed <- idle() && ctx.Err() == nil
			<-ctx.Done() // the restart ends this process; here the test does
			return nil
		}, nil
	}
	return downloaded, installed
}

func stopHarness(t *testing.T) *http.ServeMux {
	t.Helper()
	return stopHarnessFor(t, newAutoUpdateTestDeps(t))
}

// stopHarnessFor has a background context of its own: another test may have
// left the shared one cancelled.
func stopHarnessFor(t *testing.T, dp *common.Deps) *http.ServeMux {
	t.Helper()
	mux := updateHarness(t, dp)
	bg, stop := context.WithCancel(context.Background())
	orig := updateApplyBgCtx
	updateApplyBgCtx = bg
	t.Cleanup(func() { stop(); updateApplyBgCtx = orig })
	return mux
}

func statusOf(t *testing.T, mux *http.ServeMux) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, auth.WithUser(httptest.NewRequest(http.MethodGet, "/api/update/status?lang=en", nil), mgrUser))
	return envData(t, rec.Body.String())
}

func TestUpdateStop_EndsTheDownloadAndInstallsNothing(t *testing.T) {
	mux := stopHarness(t)
	_, installed := stoppableApply(t)
	progressIs(t, selfupdate.PhaseDownloading)
	if rec := postApply(mux); rec.Code != http.StatusAccepted {
		t.Fatalf("apply = %d %s", rec.Code, rec.Body)
	}
	if statusOf(t, mux)["can_stop"] != true {
		t.Fatal("a download can be stopped")
	}
	if rec := postForm(mux, "/api/update/stop", url.Values{}, &mgrUser); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body)
	}
	if <-installed {
		t.Fatal("installed after the stop")
	}
	progressIs(t, selfupdate.PhaseFailed) // how selfupdate records an ended try
	if st := statusOf(t, mux); st["step"] != "stopped" || st["error"] != "" || st["can_stop"] == true {
		t.Errorf("status = %v", st)
	}
	if rec := postApply(mux); rec.Code != http.StatusAccepted { // later is one press away
		t.Errorf("second apply = %d %s", rec.Code, rec.Body)
	}
	progressIs(t, selfupdate.PhaseDownloading)
	if statusOf(t, mux)["can_stop"] != true {
		t.Error("the new try can be stopped too")
	}
}

func TestUpdateStop_NeverDuringTheInstall(t *testing.T) {
	mux := stopHarness(t)
	downloaded, installed := stoppableApply(t)
	progressIs(t, selfupdate.PhaseDownloading)
	postApply(mux)
	close(downloaded)
	if !<-installed {
		t.Fatal("not installed")
	}
	if statusOf(t, mux)["can_stop"] == true {
		t.Error("no Stop once the install began, whatever the step says")
	}
	if rec := postForm(mux, "/api/update/stop", url.Values{}, &mgrUser); rec.Code != http.StatusConflict {
		t.Errorf("stop during the install = %d", rec.Code)
	}
}

func TestUpdateStop_NeedsAPerson(t *testing.T) {
	mux := stopHarness(t)
	if rec := postForm(mux, "/api/update/stop", url.Values{}, &auth.User{ID: "k", Role: "kiosk"}); rec.Code != http.StatusForbidden {
		t.Errorf("kiosk = %d", rec.Code)
	}
}

// "Update and close" that is stopped: nothing closes later and the Power panel
// tells no failure.
func TestUpdateStop_PowerRoute(t *testing.T) {
	h := newPowerUpdateHarness(t)
	_, installed := stoppableApply(t)
	progressIs(t, selfupdate.PhaseDownloading)
	powerUpdateBegin("1.1.0", powerctl.AfterClose)
	if err := powerctl.WriteAfterUpdate(h.dir, powerctl.AfterUpdateNote{Action: powerctl.AfterClose, Version: "1.1.0", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := powerUpdateStart(t.Context(), h.d, powerOffer{Version: "1.1.0"}); err != nil {
		t.Fatal(err)
	}
	status := func() map[string]any {
		return envData(t, h.doAs(http.MethodGet, "/api/power/update-status", url.Values{}, cashUser).Body.String())
	}
	if status()["can_stop"] != true {
		t.Fatal("can_stop missing")
	}
	mux := http.NewServeMux()
	registerUpdateAPI(mux, h.d)
	if rec := postForm(mux, "/api/update/stop", url.Values{}, &cashUser); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body)
	}
	if <-installed {
		t.Fatal("installed after the stop")
	}
	waitForUpdate(t, "stopped", func() bool { return status()["state"] == "stopped" })
	if _, ok := h.note(); ok {
		t.Error("the note is left: a later update would close the till")
	}
	if powerUpdateFailure("en") != "" {
		t.Error("a stop is not a failure")
	}
}

// An additional till: the scheduler's own install is what gets stopped, and it
// does not start again by itself in this run.
func TestUpdateStop_AdditionalTill(t *testing.T) {
	forgetStops(t)
	dp := newFollowReplicaDeps(t, "1.4.0")
	stubFollowSeams(t, "1.3.0", true, nil)
	tries := make(chan struct{}, 4)
	autoUpdateApplyVersion = func(ctx context.Context, _ string, _ func() bool) error {
		tries <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	ended := make(chan struct{})
	go func() { followTick(t.Context(), dp, tickNow); close(ended) }()
	<-tries
	mux := http.NewServeMux()
	registerUpdateAPI(mux, dp)
	if rec := postForm(mux, "/api/update/stop", url.Values{}, &mgrUser); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body)
	}
	<-ended
	if e := settingOf(t, dp, keyFollowError); e != "" {
		t.Errorf("a stop is reported as %q", e)
	}
	followTick(t.Context(), dp, tickNow.Add(30*time.Second))
	if len(tries) != 0 {
		t.Error("it started again by itself")
	}
}

// Android 12 and later may install without asking: a stopped update must be
// refused at the shell's last question, until somebody presses again.
func TestUpdateStop_AndroidInstallsOnlyAfterAnotherPress(t *testing.T) {
	api, _ := androidInstallMux(t)
	orig, goos := androidInstallCheckNow, autoUpdateGOOS
	t.Cleanup(func() { androidInstallCheckNow, autoUpdateGOOS = orig, goos })
	autoUpdateGOOS = "android"
	androidInstallCheckNow = func(context.Context) updates.Status { return updates.Status{Available: true, Latest: "9.9.9"} }
	gate := installgate.Current.Load()
	press := func() {
		if rec := postForm(api, "/api/update/android-install", url.Values{}, &mgrUser); rec.Code != http.StatusOK {
			t.Fatalf("install = %d %s", rec.Code, rec.Body)
		}
	}
	press()
	if rec := postForm(api, "/api/update/stop", url.Values{}, &mgrUser); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body)
	}
	if gate.Claim() {
		gate.Release()
		t.Fatal("the shell may install after the stop")
	}
	if tillRestarting() {
		t.Error("a refused claim leaves the basket shut")
	}
	press()
	if !gate.Claim() {
		t.Fatal("a new press must install")
	}
	defer gate.Release()
	if rec := postForm(api, "/api/update/stop", url.Values{}, &mgrUser); rec.Code != http.StatusConflict {
		t.Errorf("stop while Android installs = %d", rec.Code)
	}
}

// Delta review, A: two screens press "Update now". The refused second press
// must not take Stop away from the download that runs.
func TestUpdateStop_StaysAfterARefusedSecondStart(t *testing.T) {
	mux := stopHarness(t)
	_, installed := stoppableApply(t)
	progressIs(t, selfupdate.PhaseDownloading)
	if rec := postApply(mux); rec.Code != http.StatusAccepted {
		t.Fatalf("apply = %d %s", rec.Code, rec.Body)
	}
	updateApplyPrepare = func(context.Context, func() bool) (func() error, error) { return nil, selfupdate.ErrApplyInProgress }
	if rec := postApply(mux); rec.Code != http.StatusConflict {
		t.Fatalf("second apply = %d %s", rec.Code, rec.Body)
	}
	if statusOf(t, mux)["can_stop"] != true {
		t.Error("the refused press took Stop away")
	}
	if rec := postForm(mux, "/api/update/stop", url.Values{}, &mgrUser); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body)
	}
	if <-installed {
		t.Error("installed after the stop")
	}
}

// Delta review, C: a stop in the day must not hide why the night update failed.
func TestUpdateStop_DoesNotHideANightFailure(t *testing.T) {
	for _, staged := range []bool{false, true} {
		dp := newAutoUpdateTestDeps(t)
		mux := stopHarnessFor(t, dp)
		_, installed := stoppableApply(t)
		progressIs(t, selfupdate.PhaseDownloading)
		postApply(mux)
		if rec := postForm(mux, "/api/update/stop", url.Values{}, &mgrUser); rec.Code != http.StatusOK || <-installed {
			t.Fatalf("stop = %d", rec.Code)
		}
		progressIs(t, selfupdate.PhaseFailed)
		if st := statusOf(t, mux); st["step"] != "stopped" {
			t.Fatalf("status = %v", st)
		}
		avail := updates.Status{Available: true, Latest: "9.9.9"}
		stubStageSeams(t, nil) // forgets what earlier tests found out
		stubAutoUpdateSeams(t, avail, avail, true, errors.New("signature"))
		autoUpdateTryCheck = func(context.Context) (updates.Status, bool) { return avail, true }
		if staged {
			autoUpdateStagedVersion = func() string { return "9.9.9" }
			autoUpdateInstallStaged = func(context.Context, func() bool) error { return errors.New("signature") }
		}
		_ = dp.Settings.Set(t.Context(), keyAutoUpdateTime, tickHHMM)
		autoUpdateTick(t.Context(), dp, tickNow)
		updateProgressFn = func() selfupdate.Progress {
			return selfupdate.Progress{Step: selfupdate.PhaseFailed, Err: selfupdate.ErrSignature}
		}
		if st := statusOf(t, mux); st["step"] != "failed" || st["error"] == "" {
			t.Errorf("staged %v: the night failure reads %v", staged, st)
		}
	}
}

// Last review, P1: nothing that installs nothing may turn "stopped" into
// "failed" for a screen that asks later: not a background download, not a night
// tick that finds no newer version.
func TestUpdateStop_StaysStoppedUntilSomethingInstalls(t *testing.T) {
	for _, step := range []string{"background download", "night tick without a new version"} {
		t.Run(step, func(t *testing.T) {
			h := newPowerUpdateHarness(t)
			mux := stopHarnessFor(t, h.d)
			_, installed := stoppableApply(t)
			progressIs(t, selfupdate.PhaseDownloading)
			postApply(mux)
			if rec := postForm(mux, "/api/update/stop", url.Values{}, &mgrUser); rec.Code != http.StatusOK || <-installed {
				t.Fatalf("stop = %d", rec.Code)
			}
			updateProgressFn = func() selfupdate.Progress { // how selfupdate records the ended try
				return selfupdate.Progress{Step: selfupdate.PhaseFailed, Err: context.Canceled}
			}
			avail := updates.Status{Available: true, Latest: "9.9.9"}
			stubAutoUpdateSeams(t, avail, avail, true, nil)
			calls := stubStageSeams(t, errors.New("no internet"))
			if step == "background download" {
				if !autoUpdateStageTick(t.Context(), true, tickNow) || calls.stages(t) != 1 {
					t.Fatal("no background download")
				}
			} else {
				checked := false
				autoUpdateCheckNow = func(context.Context) updates.Status { checked = true; return updates.Status{} }
				autoUpdateStageSupported = func() bool { return false }
				_ = h.d.Settings.Set(t.Context(), keyAutoUpdateTime, tickHHMM)
				autoUpdateTick(t.Context(), h.d, tickNow)
				if !checked {
					t.Fatal("the night tick did not look")
				}
			}
			if st := statusOf(t, mux); st["step"] != "stopped" || st["error"] != "" {
				t.Errorf("a later screen reads %v %v", st["step"], st["error"])
			}
			if d := envData(t, h.do(http.MethodGet, "/api/power/update-status", "").Body.String()); d["state"] != "stopped" {
				t.Errorf("the Power panel reads %v", d["state"])
			}
		})
	}
}
