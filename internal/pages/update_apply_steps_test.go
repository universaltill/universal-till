package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/updates"
)

// ut-docs#7793: POST /api/update/apply names the step that gave up and says
// truthfully what happens next.

// statusAnswer is GET /api/update/status after a failed apply.
type statusAnswer struct {
	Code int
	Data struct {
		Step  string `json:"step"`
		Error string `json:"error"`
	} `json:"data"`
}

// harness fakes the update seams (restored on cleanup) and returns a mux.
func updateHarness(t *testing.T, dp *common.Deps, tweak ...func()) *http.ServeMux {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	chdirRoot(t)
	initAuthTestI18n(t)
	origPrep, origProg, origSupported, origCheck, origVer := updateApplyPrepare, updateProgressFn, updateApplySupported, updateApplyCheckNow, autoUpdateBuildVersion
	t.Cleanup(func() {
		updateApplyPrepare, updateProgressFn, updateApplySupported, updateApplyCheckNow, autoUpdateBuildVersion = origPrep, origProg, origSupported, origCheck, origVer
	})
	updateApplySupported = func() bool { return true }
	updateApplyCheckNow = func(context.Context) updates.Status { return updates.Status{Available: true, Latest: "9.9.9"} }
	autoUpdateBuildVersion = func() string { return "1.4.0" }
	for _, f := range tweak {
		if f != nil {
			f()
		}
	}
	mux := http.NewServeMux()
	registerUpdateAPI(mux, dp)
	return mux
}

// statusAfterFailure reports what GET /api/update/status says when the last
// apply failed with err (the error text moved from the POST answer to the
// status record in ut-docs#7799).
func statusAfterFailure(t *testing.T, dp *common.Deps, err error, tweak ...func()) statusAnswer {
	t.Helper()
	mux := updateHarness(t, dp, tweak...)
	updateProgressFn = func() selfupdate.Progress { return selfupdate.Progress{Step: selfupdate.PhaseFailed, Err: err} }
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/update/status?lang=en", nil))
	a := statusAnswer{Code: rec.Code}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if e := json.Unmarshal(rec.Body.Bytes(), &env); e != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), e)
	}
	if e := json.Unmarshal(env.Data, &a.Data); e != nil {
		t.Fatalf("decode data %q: %v", rec.Body.String(), e)
	}
	return a
}

func stepErr(step selfupdate.Step, tries int, transient bool, inner error) error {
	var err error = &selfupdate.StepError{Step: step, Tries: tries, Transient: transient, Err: inner}
	if step == selfupdate.StepDownload {
		err = fmt.Errorf("download: %w", err)
	}
	return err
}

func TestUpdateApply_StepMessages_7793(t *testing.T) {
	timeout := &url.Error{Op: "Get", URL: "https://x", Err: errors.New("net/http: TLS handshake timeout")}
	seen := map[string]string{}
	for _, step := range []selfupdate.Step{selfupdate.StepRelease, selfupdate.StepChecksums, selfupdate.StepDownload} {
		dp := newAutoUpdateTestDeps(t)
		st := statusAfterFailure(t, dp, stepErr(step, 6, true, timeout))
		a := st.Data
		if st.Code != http.StatusOK || a.Step != "failed" || a.Error == "" {
			t.Errorf("%s: status = %d step=%q error=%q, want 200, failed and a message", step, st.Code, a.Step, a.Error)
		}
		if a.Error == httpx.T("en", "settings.update.check_failed") {
			t.Errorf("%s: shows the generic check_failed text", step)
		}
		if !strings.Contains(a.Error, "6 tries") {
			t.Errorf("%s: %q does not say how many tries", step, a.Error)
		}
		if !strings.Contains(a.Error, "Selling is not affected") {
			t.Errorf("%s: %q lacks the reassurance", step, a.Error)
		}
		if other, dup := seen[a.Error]; dup {
			t.Errorf("%s and %s share the message %q", step, other, a.Error)
		}
		seen[a.Error] = string(step)
	}
	// Raw error text never reaches the operator.
	dp := newAutoUpdateTestDeps(t)
	a := statusAfterFailure(t, dp, stepErr(selfupdate.StepDownload, 1, true, errors.New("secret-path-xyz"))).Data
	if strings.Contains(a.Error, "secret-path-xyz") {
		t.Errorf("raw error leaked: %q", a.Error)
	}
	// One try uses the singular form.
	a = statusAfterFailure(t, dp, stepErr(selfupdate.StepRelease, 1, true, timeout)).Data
	if !strings.Contains(a.Error, "after 1 try ") {
		t.Errorf("singular form missing: %q", a.Error)
	}
}

func TestUpdateApply_StatusMappingUnchanged_7793(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	mux := updateHarness(t, dp)
	updateApplyPrepare = func(context.Context, func() bool) (func() error, error) { return nil, selfupdate.ErrApplyInProgress }
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/update/apply?lang=en", nil))
	if rec.Code != http.StatusConflict {
		t.Errorf("busy status = %d, want 409", rec.Code)
	}
	if a := statusAfterFailure(t, dp, stepErr(selfupdate.StepVerify, 0, false, errors.New("checksum mismatch: got a want b"))).Data; a.Error != httpx.T("en", "settings.update.error.verify_failed") {
		t.Errorf("verify answer = %+v", a)
	}
}

func TestUpdateApply_RetryHintTruthful_7793(t *testing.T) {
	origJitter := autoUpdateJitter
	t.Cleanup(func() { autoUpdateJitter = origJitter })
	autoUpdateJitter = func(context.Context, *common.Deps) time.Duration { return 7 * time.Minute }
	from, to, _ := followNightlyWindow("03:00", 7*time.Minute)
	nightly := fmt.Sprintf(httpx.T("en", "settings.update.error.retry_nightly"), from, to)
	manual := httpx.T("en", "settings.update.error.retry_manual")
	inner := &url.Error{Op: "Get", URL: "https://x", Err: errors.New("i/o timeout")}

	for _, c := range []struct {
		name  string
		setup func(t *testing.T, dp *common.Deps)
		tweak func()
		want  string
	}{
		{"auto on, main till", func(t *testing.T, dp *common.Deps) {
			_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "true")
			_ = dp.Settings.Set(t.Context(), keyAutoUpdateTime, "03:00")
		}, nil, nightly},
		{"auto on by default", func(t *testing.T, dp *common.Deps) {}, nil, nightly},
		{"auto off", func(t *testing.T, dp *common.Deps) {
			_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "false")
		}, nil, manual},
		{"replica", func(t *testing.T, dp *common.Deps) {
			_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "true")
			_ = dp.Settings.Set(t.Context(), "sync.primary_url", "http://main.local:8080")
		}, nil, manual},
		{"dev build", func(t *testing.T, dp *common.Deps) {
			_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "true")
		}, func() { autoUpdateBuildVersion = func() string { return "dev" } }, manual},
	} {
		t.Run(c.name, func(t *testing.T) {
			dp := newAutoUpdateTestDeps(t)
			c.setup(t, dp)
			a := statusAfterFailure(t, dp, stepErr(selfupdate.StepDownload, 6, true, inner), c.tweak).Data
			if !strings.HasSuffix(a.Error, " "+c.want) {
				t.Fatalf("message %q does not end with %q", a.Error, c.want)
			}
			if c.want == manual && strings.Contains(a.Error, "tries again") {
				t.Errorf("promised an automatic retry that is not scheduled: %q", a.Error)
			}
		})
	}
}
