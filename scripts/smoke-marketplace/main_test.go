package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// serve points the package-level baseURL at a server answering body for path.
func serve(t *testing.T, path, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old; srv.Close() })
}

// Shape of internal/pages/plugin_api.go handleCheckUpdates.
func TestCheckUpdates_DecodesDataEnvelope(t *testing.T) {
	serve(t, "/api/plugins/check-updates",
		`{"data":{"updates":[{"plugin_id":"task-runner","installed_version":"1.0.0","available_version":"1.1.0"}],"count":1},"error":null}`)
	got, err := checkUpdates()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0]["plugin_id"] != "task-runner" {
		t.Fatalf("want 1 update for task-runner, got %v", got)
	}
}

// Shape of internal/pages/plugin_api.go handleListPluginVersions.
func TestGetVersionHistory_DecodesDataEnvelope(t *testing.T) {
	serve(t, "/api/plugins/task-runner/versions",
		`{"data":{"versions":[{"version":"1.1.0","installed_at":"2026-01-02T00:00:00Z","is_active":true},{"version":"1.0.0","installed_at":"2026-01-01T00:00:00Z","is_active":false}]},"error":null}`)
	got, err := getVersionHistory("task-runner")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1]["version"] != "1.0.0" {
		t.Fatalf("want 2 versions, got %v", got)
	}
}
