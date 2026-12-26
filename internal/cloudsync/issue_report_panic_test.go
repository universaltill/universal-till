package cloudsync

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/issuereport"
	"github.com/universaltill/universal-till/internal/logging"
)

// One job that panics must not end the sync loop (ut-docs#8773): the tick goes
// on, and a panic that still reaches the loop becomes an error of that tick.
func TestTickSurvivesAPanickingReportJob(t *testing.T) {
	withTempPendingDir(t)
	db := openMigratedDB(t, "issue_reports_panic.db").DB
	orig := issuereport.PrivateValuesLookup
	t.Cleanup(func() { issuereport.PrivateValuesLookup = orig })
	issuereport.PrivateValuesLookup = func(string) (issuereport.PrivateValues, error) { panic("boom") }
	logging.L().Errorf("odd line")
	// Saved with the lookup panicking too: the report is still made.
	if _, err := issuereport.SaveReport(issuereport.SaveInput{Note: "x"}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer srv.Close()
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("the tick panicked: %v", r)
			}
		}()
		_, _ = tick(context.Background(), registeredCfg(srv.URL), db, Hooks{})
	}()
}

func TestSafeTickTurnsAPanicIntoAnError(t *testing.T) {
	orig := tickFn
	t.Cleanup(func() { tickFn = orig })
	tickFn = func(context.Context, *config.Config, *sql.DB, Hooks) (bool, error) { panic("boom") }
	contacted, err := safeTick(context.Background(), nil, nil, Hooks{})
	if contacted || err == nil || !errors.Is(err, errTickPanicked) {
		t.Fatalf("contacted %v, err %v", contacted, err)
	}
}

// The parts around the tick must not end the loop either.
func TestSyncRoundSurvivesPanickingHooks(t *testing.T) {
	orig := tickFn
	t.Cleanup(func() { tickFn = orig })
	ticked := false
	tickFn = func(context.Context, *config.Config, *sql.DB, Hooks) (bool, error) {
		ticked = true
		return true, nil // reached the cloud: the terms notices run, with no database
	}
	after := false
	err := syncRound(context.Background(), nil, nil, Hooks{
		BeforeTick: func() { panic("before") },
		AfterTick:  func(context.Context, bool, error) { after = true; panic("after") },
	})
	if err != nil || !ticked || !after {
		t.Fatalf("err %v, ticked %v, after %v", err, ticked, after)
	}
}
