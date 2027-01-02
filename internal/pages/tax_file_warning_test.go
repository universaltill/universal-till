package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/diskspace"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/plugins"
)

// A tax file the till cannot fetch or store: the admin sees it and the cloud
// learns why, the same day (ut-docs#8977).

func (e *exportEnv) warned(t *testing.T, now time.Time) string {
	t.Helper()
	raw, err := json.Marshal(taxFileProblems(t.Context(), e.dp, now))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (e *exportEnv) failWith(err error) {
	ok := e.x.fetch
	e.x.fetch = func(ctx context.Context, signer string, dl plugins.Download, w io.Writer, limit int64) (int64, error) {
		if err != nil {
			return 0, err
		}
		return ok(ctx, signer, dl, w, limit)
	}
}

func TestTaxFileWarning_ARefusalIsSaidAtOnceAndGoesWithTheFile(t *testing.T) {
	e := newExportEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.close(t, "day-1", "2026-01-15T12:00:00Z")
	e.files["closing"] = closingZIP("2026-01-15_00001")
	e.files["device"] = deviceTAR(unix("2026-01-15T11:59:00Z"))
	now := time.Date(2026, 1, 15, 12, 30, 0, 0, time.UTC)
	good := e.x.fetch
	e.failWith(&plugins.DownloadRefused{Host: "files.example.com", Status: http.StatusForbidden})
	e.x.round(t.Context(), now)
	want := `{"closing":{"code":"needs_product","since":"2026-01-15T12:30:00Z"},"device_log":{"code":"needs_product","since":"2026-01-15T12:30:00Z"}}`
	if got := e.warned(t, now); got != want {
		t.Fatalf("after a refusal: %s", got)
	}
	// Still refused: the same since, so the cloud gets no new report.
	e.x.round(t.Context(), now.Add(time.Hour))
	if got := e.warned(t, now.Add(time.Hour)); got != want {
		t.Errorf("an hour later: %s", got)
	}
	e.x.fetch = good
	e.x.round(t.Context(), now.Add(5*time.Hour))
	if got := e.warned(t, now.Add(5*time.Hour)); got != "{}" || len(e.sent) != 2 {
		t.Errorf("with the files there: %s, sent %v", got, e.kinds())
	}
}

func TestTaxFileWarning_Codes(t *testing.T) {
	for name, c := range map[string]struct {
		fetch, send error
		full        bool
		code        string
		at          time.Duration // when it is said
	}{
		"unauthorised":      {fetch: &plugins.DownloadRefused{Status: 401}, code: "no_access"},
		"payment required":  {fetch: &plugins.DownloadRefused{Status: 402}, code: "needs_product"},
		"names a product":   {fetch: &plugins.DownloadRefused{Status: 400, Product: true}, code: "needs_product"},
		"bad request":       {fetch: &plugins.DownloadRefused{Status: 400}, code: "refused"},
		"service down":      {fetch: &plugins.DownloadRefused{Status: 503}, code: "unreachable", at: time.Hour},
		"too many requests": {fetch: &plugins.DownloadRefused{Status: 429}, code: "unreachable", at: time.Hour},
		"no connection":     {fetch: errors.New("dial"), code: "unreachable", at: time.Hour},
		"our archive":       {send: fmt.Errorf("%w (400)", cloudsync.ErrRecordsRefused), code: "archive", at: time.Hour},
		"full disk":         {full: true, code: "till", at: time.Hour},
		"not found":         {fetch: &plugins.DownloadRefused{Status: 404, Product: true}, code: "empty", at: 6 * time.Hour},
		"no file yet":       {code: "empty", at: 6 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			e := newExportEnv(t)
			e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
			e.close(t, "day-1", "2026-01-15T12:00:00Z")
			if c.send != nil {
				e.files["closing"], e.refuse = closingZIP("2026-01-15_00001"), c.send
			}
			if c.fetch != nil {
				e.failWith(c.fetch)
			}
			if c.full {
				e.disk = func() diskspace.Usage { return diskspace.Usage{Free: 1, Total: 32 << 30} }
			}
			start := time.Date(2026, 1, 15, 12, 30, 0, 0, time.UTC)
			for at := time.Duration(0); at <= c.at; at += time.Hour {
				e.x.round(t.Context(), start.Add(at))
				got := taxFileProblems(t.Context(), e.dp, start.Add(at))["closing"].Code
				if at < c.at && got != "" {
					t.Fatalf("said %q after %v, a short trouble is no news", got, at)
				}
				if at == c.at && got != c.code {
					t.Fatalf("after %v: %q, want %q", at, got, c.code)
				}
			}
		})
	}
}

// One old closing that is refused stays a missing file when newer ones come.
func TestTaxFileWarning_OneMissingClosingIsEnough(t *testing.T) {
	e := newExportEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.close(t, "day-1", "2026-01-15T12:00:00Z")
	e.close(t, "day-2", "2026-01-16T12:00:00Z")
	e.files["closing"] = closingZIP("x")
	e.files["device"] = deviceTAR(unix("2026-01-16T11:59:00Z"))
	n, ok := 0, e.x.fetch
	e.x.fetch = func(ctx context.Context, signer string, dl plugins.Download, w io.Writer, limit int64) (int64, error) {
		if n++; n == 2 { // the newest closing is first
			return 0, &plugins.DownloadRefused{Status: 400}
		}
		return ok(ctx, signer, dl, w, limit)
	}
	now := time.Date(2026, 1, 16, 12, 30, 0, 0, time.UTC)
	e.x.round(t.Context(), now)
	if got := taxFileProblems(t.Context(), e.dp, now)["closing"].Code; got != "refused" {
		t.Errorf("closing = %q", got)
	}
	e.takes = false // the archive is off: nothing is expected any more
	e.x.round(t.Context(), now.Add(time.Hour))
	if got := e.warned(t, now.Add(time.Hour)); got != "{}" {
		t.Errorf("with the archive off: %s", got)
	}
}

func TestTaxFileWarning_ReportOnlyWhenAsked(t *testing.T) {
	e := newExportEnv(t)
	report := func() any {
		extra := map[string]any{}
		addTaxFiles(t.Context(), e.dp, extra)
		return extra["tax_files"]
	}
	if got := report(); got != nil {
		t.Errorf("not asked: %v", got)
	}
	if err := e.dp.Settings.Set(t.Context(), entitlement.KeySetupReports, "tax_files"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(report()); string(raw) != "{}" {
		t.Errorf("all well: %s, want an empty object, so the cloud can end its alarm", raw)
	}
	if err := e.dp.Settings.Set(t.Context(), "sync.primary_url", "http://main:8080"); err != nil {
		t.Fatal(err)
	}
	if got := report(); got != nil {
		t.Errorf("an additional till: %v", got)
	}
}

func TestTaxFileChip(t *testing.T) {
	chdirRoot(t)
	mux, _, d := newFullAuthDeps(t)
	registerReportArchiveChip(mux, d)
	if rec := getAs(mux, "/ui/report-archive-chip", &mgrUser); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "" {
		t.Fatalf("all well: %d %q", rec.Code, rec.Body)
	}
	for code, want := range map[string]string{
		"needs_product": "Ask us for help", "no_access": "Check the signing account", "unreachable": "Check the internet",
		"till": "Free some space", "refused": "Keep this till on", "empty": "Keep this till on", "archive": "Keep this till on",
	} {
		noteTaxFile(t.Context(), d, taxFileClosing, code, time.Now().Add(-24*time.Hour))
		body := getAs(mux, "/ui/report-archive-chip", &mgrUser).Body.String()
		if !strings.Contains(body, "Tax file missing") || !strings.Contains(body, want) || !strings.Contains(body, "Selling goes on") {
			t.Errorf("%s: %s", code, body)
		}
		if strings.Contains(body, "<dialog") || strings.Contains(body, "status.tax_file") {
			t.Errorf("%s: a dialog or a text key: %s", code, body)
		}
		noteTaxFile(t.Context(), d, taxFileClosing, "", time.Now())
	}
	noteTaxFile(t.Context(), d, taxFileDevice, "refused", time.Now())
	if rec := getAs(mux, "/ui/report-archive-chip", &cashUser); strings.TrimSpace(rec.Body.String()) != "" {
		t.Errorf("a cashier sees %q", rec.Body)
	}
}
