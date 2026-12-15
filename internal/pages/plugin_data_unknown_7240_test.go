package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/db/plugindb"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#7240: data held because its retention could not be read.

func unknownRetentionPlugin(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	st, err := plugins.DataManager().Open(ctx, id, plugindb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(ctx, `CREATE TABLE t(v)`); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.DataManager().UninstallRetentionUnknown(id); err != nil {
		t.Fatal(err)
	}
}

func TestDeletePluginData_RetentionUnknown409(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	mux := http.NewServeMux()
	registerPluginAPI(mux, dp)
	id := "com.test.unknownret"
	unknownRetentionPlugin(t, id)

	rec := postDataDelete(mux, id, url.Values{"confirm": {"yes"}})
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete = %d %s, want 409", rec.Code, rec.Body.String())
	}
	var body struct {
		Error string         `json:"error"`
		Data  map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := httpx.T("en", "plugins.data.delete_now.retention_unknown")
	if body.Error != want || !strings.Contains(want, "could not read") {
		t.Fatalf("error = %q, want %q", body.Error, want)
	}
	if body.Data["retention_unknown"] != true {
		t.Fatalf("data = %v, want retention_unknown true", body.Data)
	}
	if _, err := plugins.DataManager().RemovedInfo(id); err != nil {
		t.Fatalf("data must still be kept: %v", err)
	}
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='plugin_data_delete_now'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("audit rows = %d, %v; want 0", n, err)
	}
}

func TestPluginDataStatus_RetentionUnknown(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	mux := http.NewServeMux()
	registerPluginAPI(mux, dp)
	id := "com.test.unknownstat"
	unknownRetentionPlugin(t, id)

	req := httptest.NewRequest(http.MethodGet, "/api/plugins/"+id+"/data/status", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data["retained"] != true || body.Data["retention_unknown"] != true {
		t.Fatalf("data = %v", body.Data)
	}
	if body.Data["reason"] != httpx.T("en", "plugins.data.delete_now.retention_unknown") {
		t.Fatalf("reason = %v", body.Data["reason"])
	}
	if _, ok := body.Data["retain_until"]; ok {
		t.Fatalf("retain_until must be omitted: %v", body.Data)
	}
	// Held data is not "deleted automatically": no such message or date.
	for _, k := range []string{"message", "purge_after"} {
		if _, ok := body.Data[k]; ok {
			t.Fatalf("%s must be omitted for held data: %v", k, body.Data)
		}
	}
	if _, ok := body.Data["reason_key"]; ok {
		t.Fatalf("reason_key must be omitted: %v", body.Data)
	}
}

func TestPluginsPage_UninstallDialogHidesDeleteWhenRetentionUnknown(t *testing.T) {
	initTestPaths(t)
	d := pluginsManagerTestDeps(t)
	seedTestPlugin(t, d.Db, "com.x.broken", "Broken", "1.0.0")
	dir := filepath.Join(paths.Plugins(), "com.x.broken")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := plugins.DataManager().Open(ctx, "com.x.broken", plugindb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(ctx, `CREATE TABLE t(v)`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	it := pluginsManagerJSON(t, mux)["com.x.broken"]
	if !it.Retained || it.RetainedReason != httpx.T("en", "plugins.data.delete_now.retention_unknown") {
		t.Fatalf("retained=%v reason=%q", it.Retained, it.RetainedReason)
	}
}
