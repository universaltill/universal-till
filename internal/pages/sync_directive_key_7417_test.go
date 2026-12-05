package pages

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/directivekey"
)

// useDirectiveKeyStore points the endpoint at a temp-dir store.
func useDirectiveKeyStore(t *testing.T) *directivekey.Store {
	t.Helper()
	st := directivekey.NewAt(filepath.Join(t.TempDir(), "secrets", "directive-x25519.key"))
	prev := directiveKeyStore
	directiveKeyStore = func() *directivekey.Store { return st }
	t.Cleanup(func() { directiveKeyStore = prev })
	return st
}

func getDirectiveKey(mux *http.ServeMux, bearer string, withTLS bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/sync/directive-key", nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if withTLS {
		req.TLS = &tls.ConnectionState{}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func newDirectiveKeyMux(t *testing.T) (*http.ServeMux, *directivekey.Store) {
	t.Helper()
	_, dp := newSyncUsersTestDeps(t)
	st := useDirectiveKeyStore(t)
	mux := http.NewServeMux()
	registerSyncDirectiveKey(mux, dp)
	return mux, st
}

func TestDirectiveKeyEndpoint_401WithoutBearer(t *testing.T) {
	mux, st := newDirectiveKeyMux(t)
	for _, b := range []string{"", "wrong-bearer"} {
		rec := getDirectiveKey(mux, b, true)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("bearer %q: status %d, want 401", b, rec.Code)
		}
	}
	if _, err := os.Stat(st.Path()); err == nil {
		t.Fatal("key created for an unauthenticated request")
	}
}

func TestDirectiveKeyEndpoint_403OverPlainHTTP(t *testing.T) {
	mux, st := newDirectiveKeyMux(t)
	rec := getDirectiveKey(mux, syncUsersBearer, false)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403 (body %q)", rec.Code, rec.Body.String())
	}
	out := decodeSyncUserApply(t, rec)
	if out.Error == nil || out.Error.Code != "tls_required" {
		t.Fatalf("error = %+v, want tls_required", out.Error)
	}
	if _, err := os.Stat(st.Path()); err == nil {
		t.Fatal("key created over plain HTTP")
	}
}

func TestDirectiveKeyEndpoint_409OnReplica(t *testing.T) {
	_, dp := newSyncUsersTestDeps(t)
	st := useDirectiveKeyStore(t)
	if err := dp.Settings.Set(t.Context(), "sync.primary_url", "https://main.lan:8443"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerSyncDirectiveKey(mux, dp)
	rec := getDirectiveKey(mux, syncUsersBearer, true)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409", rec.Code)
	}
	if out := decodeSyncUserApply(t, rec); out.Error == nil || out.Error.Code != "replica" {
		t.Fatalf("error = %+v, want replica", out.Error)
	}
	if _, err := os.Stat(st.Path()); err == nil {
		t.Fatal("a replica created a directive key")
	}
}

func TestDirectiveKeyEndpoint_CreatesKeyOnLANOnlyMain_SameKidAsReport(t *testing.T) {
	mux, st := newDirectiveKeyMux(t)
	if _, err := os.Stat(st.Path()); err == nil {
		t.Fatal("key exists before the first request")
	}
	rec := getDirectiveKey(mux, syncUsersBearer, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (body %q)", rec.Code, rec.Body.String())
	}
	var env struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(st.Path()); err != nil {
		t.Fatalf("key file not created: %v", err)
	}
	rep := st.Report()
	if env.Data["kid"] == "" || env.Data["kid"] != rep["kid"] || env.Data["public_key"] != rep["public_key"] {
		t.Fatalf("served %v, store reports %v", env.Data, rep)
	}
	if _, err := directivekey.ParsePublic(env.Data["kid"], env.Data["public_key"]); err != nil {
		t.Fatalf("served key does not parse: %v", err)
	}
}
