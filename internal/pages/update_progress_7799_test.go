package pages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/selfupdate"
)

// ut-docs#7799: the manual apply runs in the background and the status
// endpoint carries the live progress.

func postApply(mux *http.ServeMux) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/update/apply?lang=en", nil))
	return rec
}

func TestUpdateApply_Returns202WhileApplyRuns_7799(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	block := make(chan struct{})
	started := make(chan struct{})
	mux := updateHarness(t, dp)
	updateApplyPrepare = func(context.Context, func() bool) (func() error, error) {
		return func() error { close(started); <-block; return nil }, nil
	}
	rec := postApply(mux)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", rec.Code, rec.Body.String())
	}
	var env struct {
		Data struct {
			Started bool   `json:"started"`
			Version string `json:"version"`
		} `json:"data"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if !env.Data.Started || env.Data.Version != "9.9.9" || env.Error != nil {
		t.Fatalf("answer = %s", rec.Body.String())
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("run never started")
	}
	close(block)
}

func TestUpdateApply_RunsOnBackgroundContext_7799(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	mux := updateHarness(t, dp)
	var gotCtx context.Context
	var wg sync.WaitGroup
	bg, stopBg := context.WithCancel(context.Background())
	t.Cleanup(stopBg)
	origCtx, origWG := updateApplyBgCtx, updateApplyWG
	updateApplyBgCtx, updateApplyWG = bg, &wg
	t.Cleanup(func() { updateApplyBgCtx, updateApplyWG = origCtx, origWG })
	updateApplyPrepare = func(ctx context.Context, _ func() bool) (func() error, error) {
		gotCtx = ctx
		return func() error { return nil }, nil
	}
	req := httptest.NewRequest(http.MethodPost, "/api/update/apply?lang=en", nil)
	reqCtx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(reqCtx)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	cancel() // the request is over
	wg.Wait()
	if gotCtx == nil || gotCtx.Err() != nil {
		t.Fatalf("apply ctx = %v, want one that outlives the request", gotCtx)
	}
	if stopBg(); gotCtx.Err() == nil {
		t.Fatal("the apply must end when the till shuts down")
	}
}

func TestUpdateApply_Busy409NoRun_7799(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	mux := updateHarness(t, dp)
	updateApplyPrepare = func(context.Context, func() bool) (func() error, error) { return nil, selfupdate.ErrApplyInProgress }
	rec := postApply(mux)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "\"error\":\"") {
		t.Fatalf("busy = %d %s, want 409 with a message", rec.Code, rec.Body.String())
	}
}

func getStatus(t *testing.T, mux *http.ServeMux) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/update/status?lang=en", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data  map[string]any `json:"data"`
		Error any            `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Error != nil {
		t.Fatalf("envelope error = %v", env.Error)
	}
	return env.Data
}

func TestUpdateStatus_ProgressFields_7799(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	mux := updateHarness(t, dp)
	updateProgressFn = func() selfupdate.Progress {
		return selfupdate.Progress{Step: selfupdate.PhaseDownloading, BytesDone: 500, BytesTotal: 400, Attempt: 3, Retrying: true}
	}
	d := getStatus(t, mux)
	for _, k := range []string{"running_version", "installed_version", "restart_pending", "step", "bytes_done", "bytes_total", "attempt", "retrying", "error"} {
		if _, ok := d[k]; !ok {
			t.Errorf("status lacks %q: %v", k, d)
		}
	}
	if d["step"] != "downloading" || d["bytes_total"] != float64(400) || d["bytes_done"] != float64(400) || d["attempt"] != float64(3) || d["retrying"] != true || d["error"] != "" {
		t.Errorf("values = %v (bytes_done must be clamped to the total)", d)
	}
}

func TestUpdateStatus_IdleWithNoApply_7799(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	mux := updateHarness(t, dp)
	updateProgressFn = func() selfupdate.Progress { return selfupdate.Progress{Step: selfupdate.PhaseIdle} }
	d := getStatus(t, mux)
	if d["step"] != "idle" || d["error"] != "" || d["bytes_done"] != float64(0) {
		t.Errorf("idle status = %v", d)
	}
}

func TestUpdateStatus_AlreadyCurrentRaceReadsIdle_7799(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	mux := updateHarness(t, dp)
	updateProgressFn = func() selfupdate.Progress {
		return selfupdate.Progress{Step: selfupdate.PhaseFailed, Err: errors.New("already on the latest version")}
	}
	d := getStatus(t, mux)
	if d["step"] != "idle" || d["error"] != "" {
		t.Errorf("already-current failure = %v, want idle and no error", d)
	}
}
