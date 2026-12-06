package pages

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/actiontrail"
	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/issuereport"
)

func TestTrailSkip(t *testing.T) {
	skip := []struct{ m, target string }{
		{"GET", "/healthz"},
		{"POST", "/csp-report"},
		{"GET", "/public/app.js"},
		{"GET", "/themes/x.css"},
		{"GET", "/plugin-icons/x.png"},
		{"GET", "/plugin-fonts/x.woff2"},
		{"POST", "/api/sync/push"},
		{"GET", "/o/abc"},
		{"POST", "/api/window/input-heartbeat"},
		{"GET", "/ui/bugreport-chip"},
		{"GET", "/ui/bugreport-contact"},
		{"POST", "/api/issue-reports"},
		{"GET", "/my-reports"},
		{"GET", "/ui/orders"}, // background poll via auth.IsBackgroundRequest
	}
	for _, c := range skip {
		if !trailSkip(httptest.NewRequest(c.m, c.target, nil)) {
			t.Errorf("%s %s should be skipped", c.m, c.target)
		}
	}
	for _, c := range []struct{ m, target string }{{"GET", "/"}, {"POST", "/api/pos/scan"}, {"GET", "/ui/items"}} {
		if trailSkip(httptest.NewRequest(c.m, c.target, nil)) {
			t.Errorf("%s %s should be recorded", c.m, c.target)
		}
	}
}

func postReport(t *testing.T, mux *http.ServeMux, include string) {
	t.Helper()
	body := &bytes.Buffer{}
	w := multipart.NewWriter(body)
	_ = w.WriteField("note", "x")
	_ = w.WriteField("contact_email", "owner@shop.example")
	if include != "" {
		_ = w.WriteField("include_activity", include)
	}
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req = auth.WithUser(req, auth.User{ID: "mgr-1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestIssueReportAPI_IncludeActivity(t *testing.T) {
	for _, c := range []struct {
		field string
		want  int
	}{{"0", 0}, {"1", 1}, {"", 1}} {
		withTempIssueReportDir(t)
		mux := newIssueReportTestMux(t)
		// The ring is process-wide (other requests in this test add to it); a
		// unique route proves the trail reached, or stayed out of, the bundle.
		route := "/ui/x-include-" + c.field
		actiontrail.Record(actiontrail.Entry{At: time.Now().UTC(), Route: route, Kind: "page", Method: "GET", Status: 200})
		postReport(t, mux, c.field)
		bs, err := issuereport.Pending()
		if err != nil || len(bs) != 1 {
			t.Fatalf("pending: %v %d", err, len(bs))
		}
		got := 0
		for _, e := range bs[0].Meta.ActionTrail {
			if e.Route == route {
				got++
			}
		}
		if got != c.want || (c.want == 0 && len(bs[0].Meta.ActionTrail) != 0) {
			t.Errorf("include_activity=%q: %d entries for %s (trail len %d), want %d", c.field, got, route, len(bs[0].Meta.ActionTrail), c.want)
		}
	}
}
