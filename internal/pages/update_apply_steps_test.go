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

type applyAnswer struct {
	Code  int
	Data  any    `json:"data"`
	Error string `json:"error"`
}

// postApplyWith runs POST /api/update/apply with the apply call faking err.
func postApplyWith(t *testing.T, dp *common.Deps, err error, tweak ...func()) applyAnswer {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	chdirRoot(t)
	initAuthTestI18n(t)
	origApply, origSupported, origCheck, origVer := updateApplyFn, updateApplySupported, updateApplyCheckNow, autoUpdateBuildVersion
	t.Cleanup(func() {
		updateApplyFn, updateApplySupported, updateApplyCheckNow, autoUpdateBuildVersion = origApply, origSupported, origCheck, origVer
	})
	updateApplyFn = func(context.Context) error { return err }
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
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/update/apply?lang=en", nil))
	a := applyAnswer{Code: rec.Code}
	if e := json.Unmarshal(rec.Body.Bytes(), &a); e != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), e)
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
		a := postApplyWith(t, dp, stepErr(step, 6, true, timeout))
		if a.Code != http.StatusBadGateway {
			t.Errorf("%s: status = %d, want 502", step, a.Code)
		}
		if a.Data != nil || a.Error == "" {
			t.Errorf("%s: envelope data=%v error=%q, want data:null and a message", step, a.Data, a.Error)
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
	a := postApplyWith(t, dp, stepErr(selfupdate.StepDownload, 1, true, errors.New("secret-path-xyz")))
	if strings.Contains(a.Error, "secret-path-xyz") {
		t.Errorf("raw error leaked: %q", a.Error)
	}
	// One try uses the singular form.
	a = postApplyWith(t, dp, stepErr(selfupdate.StepRelease, 1, true, timeout))
	if !strings.Contains(a.Error, "after 1 try ") {
		t.Errorf("singular form missing: %q", a.Error)
	}
}

func TestUpdateApply_StatusMappingUnchanged_7793(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	if a := postApplyWith(t, dp, selfupdate.ErrApplyInProgress); a.Code != http.StatusConflict {
		t.Errorf("busy status = %d, want 409", a.Code)
	}
	if a := postApplyWith(t, dp, stepErr(selfupdate.StepVerify, 0, false, errors.New("checksum mismatch: got a want b"))); a.Code != http.StatusBadGateway || a.Error != httpx.T("en", "settings.update.error.verify_failed") {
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
			a := postApplyWith(t, dp, stepErr(selfupdate.StepDownload, 6, true, inner), c.tweak)
			if !strings.HasSuffix(a.Error, " "+c.want) {
				t.Fatalf("message %q does not end with %q", a.Error, c.want)
			}
			if c.want == manual && strings.Contains(a.Error, "tries again") {
				t.Errorf("promised an automatic retry that is not scheduled: %q", a.Error)
			}
		})
	}
}
