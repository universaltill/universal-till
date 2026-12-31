package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/selfupdate"
)

// ut-docs#2759: after "Update now" the status bar polls this endpoint and
// reloads only once the NEW version answers — /healthz alone is answered by
// the old process too, which is how "updated" tills kept running old code.
func TestUpdateStatus_ReportsRestartPending(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	old := updateStatusFn
	updateStatusFn = func() selfupdate.Status {
		return selfupdate.Status{Running: "0.22.1", Installed: "0.22.2", RestartPending: true}
	}
	t.Cleanup(func() { updateStatusFn = old })

	mux := http.NewServeMux()
	registerUpdateAPI(mux, &common.Deps{})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/update/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/update/status: %d %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data struct {
			Running        string `json:"running_version"`
			Installed      string `json:"installed_version"`
			RestartPending bool   `json:"restart_pending"`
		} `json:"data"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("not the JSON envelope: %v (%s)", err, rec.Body.String())
	}
	if env.Error != nil || env.Data.Running != "0.22.1" || env.Data.Installed != "0.22.2" || !env.Data.RestartPending {
		t.Fatalf("envelope = %+v", env)
	}
}

// Same gate as apply: only someone allowed to update learns the versions.
func TestUpdateStatus_ManagerGate(t *testing.T) {
	t.Setenv("UT_AUTH", "")
	mux := http.NewServeMux()
	registerUpdateAPI(mux, &common.Deps{})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/update/status", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET /api/update/status without manager: %d, want 403", rec.Code)
	}
}

// The accepted answer names the version being installed, so the status bar
// can wait for exactly that version to answer (ut-docs#2759 review, #7799).
func TestUpdateApplyStartedResponseNamesVersion(t *testing.T) {
	rec := httptest.NewRecorder()
	respondUpdateApplyStarted(rec, "en", "0.22.2")
	var env struct {
		Data struct {
			Started bool   `json:"started"`
			Message string `json:"message"`
			Version string `json:"version"`
		} `json:"data"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("not the JSON envelope: %v (%s)", err, rec.Body.String())
	}
	if rec.Code != http.StatusAccepted || env.Error != nil || !env.Data.Started || env.Data.Version != "0.22.2" || env.Data.Message == "" {
		t.Fatalf("apply accepted = %d %+v", rec.Code, env)
	}
}

// restart_pending=false alone is not proof: if the marker write failed, the
// OLD process reports false too and the page would reload onto the old
// build. The popup must say "Updated" only when running_version is the
// version being installed.
func TestUpdateStatusPollReloadsOnlyOnTargetVersion(t *testing.T) {
	src := readRepoFile(t, "web/public/update-progress.js")
	if !strings.Contains(src, "plain(st.running_version) === mine.version") {
		t.Error("the popup does not compare running_version with the version being installed")
	}
	if !strings.Contains(src, "mine.version = plain(data.version)") {
		t.Error("the popup ignores the version the apply response names")
	}
}
