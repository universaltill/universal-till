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

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/updates"
)

// ut-docs#5274: the apply/install endpoints must never put err.Error() in the
// response; the operator gets a translated message, the log gets the detail.

func TestUpdateApplyErrorKey(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"unsupported", selfupdate.ErrUnsupported, "settings.update.unavailable_here"},
		{"wrapped unsupported", fmt.Errorf("x: %w", selfupdate.ErrUnsupported), "settings.update.unavailable_here"},
		{"busy", selfupdate.ErrApplyInProgress, "settings.update.error.busy"},
		{"wrapped busy", fmt.Errorf("x: %w", selfupdate.ErrApplyInProgress), "settings.update.error.busy"},
		{"network", fmt.Errorf("download: %w", &url.Error{Op: "Get", URL: "https://x", Err: errors.New("no route")}), "settings.update.check_failed"},
		{"releases API", errors.New("releases API: HTTP 403"), "settings.update.check_failed"},
		{"checksum mismatch", errors.New("checksum mismatch: got a want b"), "settings.update.error.verify_failed"},
		{"no checksums", errors.New("release v1 has no checksums.txt — refusing to install an unverified update"), "settings.update.error.verify_failed"},
		{"bad signature (ADR-0178)", fmt.Errorf("v1 checksums.txt: %w", selfupdate.ErrSignature), "settings.update.error.verify_failed"},
		{"untrusted asset (stand-in for #2285)", errors.New("release asset is not on the trusted release host"), "settings.update.error.failed"},
		{"unknown", errors.New("disk full"), "settings.update.error.failed"},
		// ut-docs#7793: a transient give-up names its own step.
		{"release unreachable", &selfupdate.StepError{Step: selfupdate.StepRelease, Tries: 6, Transient: true, Err: errors.New("releases API: HTTP 502")}, "settings.update.error.release_unreachable_plural"},
		{"checksums unreachable", &selfupdate.StepError{Step: selfupdate.StepChecksums, Tries: 6, Transient: true, Err: &url.Error{Op: "Get", URL: "https://x", Err: errors.New("TLS handshake timeout")}}, "settings.update.error.checksums_unreachable_plural"},
		{"download unreachable", fmt.Errorf("download: %w", &selfupdate.StepError{Step: selfupdate.StepDownload, Tries: 6, Transient: true, Err: &url.Error{Op: "Get", URL: "https://x", Err: errors.New("TLS handshake timeout")}}), "settings.update.error.download_unreachable_plural"},
		{"download 404 is not an outage", fmt.Errorf("download: %w", &selfupdate.StepError{Step: selfupdate.StepDownload, Tries: 1, Err: errors.New("HTTP 404")}), "settings.update.error.failed"},
		{"download local write failure is not an outage", fmt.Errorf("download: %w", &selfupdate.StepError{Step: selfupdate.StepDownload, Tries: 1, Err: errors.New("write /x: no space left on device")}), "settings.update.error.failed"},
		{"release 403 stays check_failed", &selfupdate.StepError{Step: selfupdate.StepRelease, Tries: 1, Err: errors.New("releases API: HTTP 403")}, "settings.update.check_failed"},
		{"verify step keeps verify_failed", &selfupdate.StepError{Step: selfupdate.StepVerify, Err: errors.New("checksum mismatch: got a want b")}, "settings.update.error.verify_failed"},
		{"install step keeps failed", &selfupdate.StepError{Step: selfupdate.StepInstall, Err: errors.New("back up current binary: permission denied")}, "settings.update.error.failed"},
	} {
		if got := updateApplyErrorKey(c.err); got != c.want {
			t.Errorf("%s: updateApplyErrorKey(%q) = %q, want %q", c.name, c.err, got, c.want)
		}
	}
}

func TestUpdateApplyAlreadyCurrentRace(t *testing.T) {
	if !updateApplyAlreadyCurrent(fmt.Errorf("wrap: %w", errors.New("already on the latest version"))) &&
		!updateApplyAlreadyCurrent(errors.New("already on the latest version")) {
		t.Error("the already-on-the-latest race must read as already-current")
	}
	if updateApplyAlreadyCurrent(errors.New("disk full")) || updateApplyAlreadyCurrent(selfupdate.ErrApplyInProgress) {
		t.Error("other errors are not already-current")
	}
}

func TestRespondUpdateApplyError_LocalizedNoRawText(t *testing.T) {
	chdirRoot(t)
	initAuthTestI18n(t)
	raw := errors.New("copy /opt/ut/bin/unitill: permission denied (secret-path-xyz)")
	// A key the tr pack already carries: this PR's new keys are English-only
	// in the repo (ADR-0160, translations come from Weblate), so they can't
	// prove the request's locale is honoured.
	const key = "settings.update.check_failed"
	for _, loc := range []string{"en", "tr"} {
		req := httptest.NewRequest(http.MethodPost, "/api/update/apply?lang="+loc, nil)
		rec := httptest.NewRecorder()
		respondUpdateApplyError(rec, req, http.StatusBadGateway, key, "update_apply", raw)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("%s: status %d, want 502", loc, rec.Code)
		}
		var env struct {
			Data  any    `json:"data"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s: decode: %v (%s)", loc, err, rec.Body.String())
		}
		want := httpx.T(loc, key)
		if env.Data != nil || env.Error != want || want == key {
			t.Errorf("%s: envelope %+v, want data:null error:%q", loc, env, want)
		}
		if strings.Contains(rec.Body.String(), "secret-path-xyz") || strings.Contains(rec.Body.String(), "permission denied") {
			t.Errorf("%s: raw error leaked into the response: %s", loc, rec.Body.String())
		}
	}
	if httpx.T("tr", key) == httpx.T("en", key) {
		t.Error("tr must not be an English copy")
	}
}

func TestAndroidInstallResponsesAreLocalized(t *testing.T) {
	api, d := androidInstallMux(t)
	if err := d.Settings.Set(t.Context(), "security.power_pin", "on"); err != nil {
		t.Fatal(err)
	}
	orig := androidInstallCheckNow
	androidInstallCheckNow = func(context.Context) updates.Status { return updates.Status{Available: true} }
	t.Cleanup(func() { androidInstallCheckNow = orig })

	errOf := func(rec *httptest.ResponseRecorder) string {
		var env struct {
			Error string `json:"error"`
			Data  struct {
				Message string `json:"message"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode: %v (%s)", err, rec.Body.String())
		}
		if env.Error != "" {
			return env.Error
		}
		return env.Data.Message
	}

	// 403: cashier, no PIN.
	rec := postForm(api, "/api/update/android-install?lang=tr", url.Values{}, &cashUser)
	if rec.Code != http.StatusForbidden || errOf(rec) != httpx.T("tr", "settings.update.android.pin_needed") {
		t.Errorf("cashier = %d %q, want 403 + tr pin_needed", rec.Code, errOf(rec))
	}
	// 200: manager session.
	rec = postForm(api, "/api/update/android-install?lang=tr", url.Values{}, &mgrUser)
	if rec.Code != http.StatusOK || errOf(rec) != httpx.T("tr", "settings.update.android.authorized") {
		t.Errorf("manager = %d %q, want 200 + tr authorized", rec.Code, errOf(rec))
	}
	if errOf(rec) == "authorized" || httpx.T("tr", "settings.update.android.authorized") == "settings.update.android.authorized" {
		t.Errorf("authorized message not translated: %s", rec.Body.String())
	}
}

func TestUpdateApplySuccessHelpersAreLocalized(t *testing.T) {
	chdirRoot(t)
	initAuthTestI18n(t)
	rec := httptest.NewRecorder()
	respondUpdateApplyCurrent(rec, "tr")
	if !strings.Contains(rec.Body.String(), httpx.T("tr", "status.update_uptodate")) {
		t.Errorf("current message not localized: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	respondUpdateApplyStarted(rec, "tr", "1.2.3")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), httpx.T("tr", "status.update_checking")) || !strings.Contains(rec.Body.String(), `"version":"1.2.3"`) || !strings.Contains(rec.Body.String(), `"started":true`) {
		t.Errorf("started message not localized / version missing: %d %s", rec.Code, rec.Body.String())
	}
}

// Tester addition (ut-docs#5274): the wrong-PIN 403 and the lockout 429 must
// also be localized (a mutation of the 429 key previously survived).
func TestAndroidInstallPINFailuresAreLocalized(t *testing.T) {
	api, _ := androidInstallMux(t)
	orig := androidInstallCheckNow
	androidInstallCheckNow = func(context.Context) updates.Status { return updates.Status{Available: true} }
	t.Cleanup(func() { androidInstallCheckNow = orig })

	errOf := func(rec *httptest.ResponseRecorder) string {
		var env struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode: %v (%s)", err, rec.Body.String())
		}
		return env.Error
	}
	form := url.Values{"manager_pin": {"9999"}}
	rec := postForm(api, "/api/update/android-install?lang=tr", form, &cashUser)
	if rec.Code != http.StatusForbidden || errOf(rec) != httpx.T("tr", "settings.update.android.pin_needed") {
		t.Errorf("wrong PIN = %d %q, want 403 + tr pin_needed", rec.Code, errOf(rec))
	}
	for range 5 {
		postForm(api, "/api/update/android-install?lang=tr", form, &cashUser)
	}
	rec = postForm(api, "/api/update/android-install?lang=tr", form, &cashUser)
	if rec.Code != http.StatusTooManyRequests || errOf(rec) != httpx.T("tr", "auth.error.locked") {
		t.Errorf("locked out = %d %q, want 429 + tr auth.error.locked", rec.Code, errOf(rec))
	}
	if httpx.T("tr", "auth.error.locked") == "auth.error.locked" {
		t.Error("auth.error.locked missing in tr")
	}
}

func TestUpdateApplyErrorStatus(t *testing.T) {
	if got := updateApplyErrorStatus(selfupdate.ErrApplyInProgress); got != http.StatusConflict {
		t.Errorf("busy: status %d, want 409", got)
	}
	if got := updateApplyErrorStatus(errors.New("disk full")); got != http.StatusBadGateway {
		t.Errorf("other: status %d, want 502", got)
	}
}

// ut-docs#6958: a refused-because-pre-release install is a 409 refusal with
// its own message, never the generic "could not be installed".
func TestUpdateApplyErrorKey_NewerData(t *testing.T) {
	err := fmt.Errorf("v0.36.3: %w (running build v0.0.0-6955 is a pre-release)", updates.ErrNewerData)
	if got := updateApplyErrorKey(err); got != "settings.update.error.newer_data" {
		t.Errorf("key = %q", got)
	}
	if got := updateApplyErrorStatus(err); got != http.StatusConflict {
		t.Errorf("status = %d, want 409", got)
	}
	if got := followErrorCode(err); got != "newer_data" {
		t.Errorf("followErrorCode = %q", got)
	}
}
