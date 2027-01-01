package pages

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/updates"
)

// ut-docs#8981: a release that has no file for this till's system yet is not
// offered, and the till says so instead of "up to date" or a failed install.

var notReady = updates.Status{Latest: "9.9.9", NotReady: true}

func notReadyText() string {
	return html.EscapeString(fmt.Sprintf(httpx.T("en", "settings.update.not_ready"), "9.9.9"))
}

func postUpdate(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	mux := http.NewServeMux()
	registerUpdateAPI(mux, newAutoUpdateTestDeps(t))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
	return rec
}

func TestUpdateCheck_NotReadySaysSo(t *testing.T) {
	stubAutoUpdateSeams(t, updates.Status{}, updates.Status{}, true, nil)
	orig := updateCheckNow
	t.Cleanup(func() { updateCheckNow = orig })
	updateCheckNow = func(context.Context) updates.Status { return notReady }
	body := postUpdate(t, "/api/update/check").Body.String()
	if !strings.Contains(body, notReadyText()) || strings.Contains(notReadyText(), "settings.update") {
		t.Fatalf("not-ready line missing: %q", body)
	}
	if strings.Contains(body, httpx.T("en", "settings.update.up_to_date")) || strings.Contains(body, "/api/update/apply") {
		t.Fatalf("must neither say up to date nor offer Update now: %q", body)
	}
}

func TestUpdateApply_NotReadyIs409AndNothingStarts(t *testing.T) {
	origCheck, origSupported, origPrepare := updateApplyCheckNow, updateApplySupported, updateApplyPrepare
	t.Cleanup(func() {
		updateApplyCheckNow, updateApplySupported, updateApplyPrepare = origCheck, origSupported, origPrepare
	})
	updateApplySupported = func() bool { return true }
	updateApplyCheckNow = func(context.Context) updates.Status { return notReady }
	updateApplyPrepare = func(context.Context, func() bool) (func() error, error) {
		t.Error("an install was started")
		return func() error { return nil }, nil
	}
	rec := postUpdate(t, "/api/update/apply")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), httpx.T("en", "settings.update.error.not_ready")) {
		t.Fatalf("status %d body %q, want 409 with the not-ready text", rec.Code, rec.Body.String())
	}
}

func TestAndroidInstall_NotReadyIs409(t *testing.T) {
	orig := androidInstallCheckNow
	t.Cleanup(func() { androidInstallCheckNow = orig })
	androidInstallCheckNow = func(context.Context) updates.Status { return notReady }
	rec := postUpdate(t, "/api/update/android-install")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), httpx.T("en", "settings.update.error.not_ready")) {
		t.Fatalf("status %d body %q, want 409 with the not-ready text", rec.Code, rec.Body.String())
	}
}

// The setup wizard asks by itself: it offers nothing. Pressing its button in
// the moment before the file is there says why, not "already up to date".
func TestSetupUpdate_NotReady(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	applyCalls := stubSetupUpdateSeams(t, notReady, true, nil)
	if body := postSetupUpdate(t, mux, "/api/setup/update-check").Body.String(); strings.TrimSpace(body) != "" {
		t.Errorf("the wizard offered something: %q", body)
	}
	body := postSetupUpdate(t, mux, "/api/setup/update-apply").Body.String()
	if !strings.Contains(body, httpx.T("en", "settings.update.error.not_ready")) || *applyCalls != 0 {
		t.Errorf("apply: calls %d, body %q, want 0 and the not-ready text", *applyCalls, body)
	}
}

func TestAutoUpdateTick_NotReadyNeverApplies(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "true")
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateTime, tickHHMM)
	applyCalls := stubAutoUpdateSeams(t, updates.Status{Available: true, Latest: "9.9.9"}, notReady, true, nil)
	autoUpdateTick(t.Context(), dp, tickNow)
	if *applyCalls != 0 {
		t.Fatalf("applied a release without this till's file (%d calls)", *applyCalls)
	}
}

// The race: the file was listed when offered and is gone, or never came.
func TestUpdateError_FileMissingHasItsOwnText(t *testing.T) {
	err := fmt.Errorf("%w: no macOS .dmg in release v0.46.3", selfupdate.ErrFileMissing)
	if got := followErrorCode(err); got != "no_archive" {
		t.Errorf("code = %q, want no_archive", got)
	}
	if got := updateApplyErrorKey(err); got != "settings.update.error.not_ready" {
		t.Errorf("key = %q, want settings.update.error.not_ready", got)
	}
	if got := updateApplyErrorStatus(err); got != http.StatusConflict {
		t.Errorf("status = %d, want 409", got)
	}
}

// An additional till waits while it knows its file is missing, and an attempt
// that finds it missing is repeated an hour later, without a restart.
func TestFollowTick_FileNotReady(t *testing.T) {
	t.Run("known: no attempt is spent", func(t *testing.T) {
		dp := newFollowReplicaDeps(t, "9.9.9")
		stubAutoUpdateSeams(t, notReady, notReady, true, nil)
		applied := stubFollowSeams(t, "1.3.0", true, nil)
		autoUpdateTick(t.Context(), dp, tickNow)
		if len(*applied) != 0 || settingOf(t, dp, keyFollowAttempted) != "" {
			t.Fatalf("applied %v, attempted %q, want nothing yet", *applied, settingOf(t, dp, keyFollowAttempted))
		}
		autoUpdateCurrent = func() updates.Status { return updates.Status{Latest: "9.9.9", Available: true} }
		autoUpdateTick(t.Context(), dp, tickNow.Add(time.Hour))
		if len(*applied) != 1 {
			t.Fatalf("applied %v once the file is there, want one", *applied)
		}
	})
	t.Run("another version's missing file does not hold it", func(t *testing.T) {
		dp := newFollowReplicaDeps(t, "1.4.0")
		stubAutoUpdateSeams(t, notReady, notReady, true, nil)
		applied := stubFollowSeams(t, "1.3.0", true, nil)
		autoUpdateTick(t.Context(), dp, tickNow)
		if len(*applied) != 1 {
			t.Fatalf("applied %v, want 1.4.0", *applied)
		}
	})
	t.Run("found missing: again after an hour", func(t *testing.T) {
		dp := newFollowReplicaDeps(t, "1.4.0")
		applied := stubFollowSeams(t, "1.3.0", true, fmt.Errorf("x: %w", selfupdate.ErrFileMissing))
		for _, after := range []time.Duration{0, 30 * time.Second, 59 * time.Minute} {
			autoUpdateTick(t.Context(), dp, tickNow.Add(after))
		}
		if len(*applied) != 1 {
			t.Fatalf("applied %v within the hour, want one", *applied)
		}
		autoUpdateTick(t.Context(), dp, tickNow.Add(61*time.Minute))
		if len(*applied) != 2 {
			t.Fatalf("applied %v after an hour, want a second try", *applied)
		}
	})
}

// An additional till's panel offers no button for a file that is not there.
func TestPowerUpdateOffer_AdditionalTillFileNotReady(t *testing.T) {
	dp := newFollowReplicaDeps(t, "9.9.9")
	stubFollowSeams(t, "1.3.0", true, nil)
	orig := updateApplySupported
	t.Cleanup(func() { updateApplySupported = orig })
	updateApplySupported = func() bool { return true }
	origCurrent := autoUpdateCurrent
	t.Cleanup(func() { autoUpdateCurrent = origCurrent })
	autoUpdateCurrent = func() updates.Status { return notReady }
	if got := powerUpdateOffer(t.Context(), dp); got.Version != "" {
		t.Fatalf("offer = %+v, want none", got)
	}
	autoUpdateCurrent = func() updates.Status { return updates.Status{Latest: "9.9.9", Available: true} }
	if got := powerUpdateOffer(t.Context(), dp); got.Version != "9.9.9" {
		t.Fatalf("offer = %+v, want 9.9.9 once the file is there", got)
	}
}

// A system the releases have no file for: every place says that, and none
// says "not ready yet" or "up to date" or starts an install.
func TestUpdate_NoFileForThisSystem(t *testing.T) {
	noFile := updates.Status{Latest: "9.9.9", NoFile: true}
	result := html.EscapeString(fmt.Sprintf(httpx.T("en", "settings.update.no_file"), "9.9.9"))
	refused := httpx.T("en", "settings.update.error.no_file")
	if strings.Contains(result+refused, "settings.update") {
		t.Fatal("the texts are missing")
	}
	origCheck, origApply, origAndroid := updateCheckNow, updateApplyCheckNow, androidInstallCheckNow
	origSupported, origPrepare := updateApplySupported, updateApplyPrepare
	t.Cleanup(func() {
		updateCheckNow, updateApplyCheckNow, androidInstallCheckNow = origCheck, origApply, origAndroid
		updateApplySupported, updateApplyPrepare = origSupported, origPrepare
	})
	answer := func(context.Context) updates.Status { return noFile }
	updateCheckNow, updateApplyCheckNow, androidInstallCheckNow = answer, answer, answer
	updateApplySupported = func() bool { return true }
	updateApplyPrepare = func(context.Context, func() bool) (func() error, error) {
		t.Error("an install was started")
		return func() error { return nil }, nil
	}
	if body := postUpdate(t, "/api/update/check").Body.String(); !strings.Contains(body, result) {
		t.Errorf("check: %q, want %q", body, result)
	}
	for _, path := range []string{"/api/update/apply", "/api/update/android-install"} {
		if rec := postUpdate(t, path); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), refused) {
			t.Errorf("%s: %d %q, want 409 %q", path, rec.Code, rec.Body.String(), refused)
		}
	}
	mux, _, _ := newFullAuthDeps(t)
	applyCalls := stubSetupUpdateSeams(t, noFile, true, nil)
	if body := postSetupUpdate(t, mux, "/api/setup/update-apply").Body.String(); !strings.Contains(body, refused) || *applyCalls != 0 {
		t.Errorf("setup: calls %d, body %q", *applyCalls, body)
	}
	dp := newFollowReplicaDeps(t, "9.9.9")
	stubAutoUpdateSeams(t, noFile, noFile, true, nil)
	applied := stubFollowSeams(t, "1.3.0", true, nil)
	autoUpdateTick(t.Context(), dp, tickNow)
	if len(*applied) != 0 || powerUpdateOffer(t.Context(), dp).Version != "" {
		t.Errorf("additional till: applied %v, or offered", *applied)
	}
}
