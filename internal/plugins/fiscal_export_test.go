package plugins

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// ut-docs#8977: the till makes a download that a plugin described, under that
// plugin's own network permissions, for files larger than a plugin can hold.
func TestFetchFor(t *testing.T) {
	cert, pool := egressTestCert(t)
	var other atomic.Int32
	big := strings.Repeat("0123456789", 60_000) // more than http_request's 256 KB
	mux := http.NewServeMux()
	mux.HandleFunc("/file", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("accesstoken") != "secret-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(big))
	})
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://other.example.com/steal", http.StatusFound)
	})
	mux.HandleFunc("/licence", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"No active Subscription for Acme"}`))
	})
	mux.HandleFunc("/steal", func(http.ResponseWriter, *http.Request) { other.Add(1) })
	mux.HandleFunc("/cut", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	env := &egressEnv{dns: map[string][]string{"files.example.com": {"93.184.216.34"}, "other.example.com": {"93.184.216.34"}},
		route: map[string]string{"93.184.216.34": srv.Listener.Addr().String()}}
	db := hostfnTestDB(t)
	seedPlugin(t, db, "p1")
	seedPlugin(t, db, "p2")
	grantPerm(t, db, "p1", "net:files.example.com")
	grantPerm(t, db, "p1", "net:other.example.com")
	get := func(id, path string, limit int64) (string, error) {
		var b bytes.Buffer
		_, err := fetchFor(context.Background(), db, env.client(pool), id, Download{Method: "POST", URL: "https://" + path, Headers: map[string]string{"accesstoken": "secret-1"}}, &b, limit)
		return b.String(), err
	}
	if got, err := get("p1", "files.example.com/file", 1<<20); err != nil || got != big {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
	for name, c := range map[string]struct {
		id, path string
		limit    int64
	}{
		"a host without permission": {"p1", "third.example.com/file", 1 << 20},
		"another plugin":            {"p2", "files.example.com/file", 1 << 20},
		"a redirect":                {"p1", "files.example.com/away", 1 << 20},
		"not found":                 {"p1", "files.example.com/none", 1 << 20},
		"a cut connection":          {"p1", "files.example.com/cut?t=secret-1", 1 << 20},
		"too large":                 {"p1", "files.example.com/file", 1000},
	} {
		if _, err := get(c.id, c.path, c.limit); err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "secret-1") {
			t.Errorf("%s: the error shows the token: %v", name, err)
		}
	}
	if _, err := fetchFor(context.Background(), db, env.client(pool), "p1", Download{Method: "POST", URL: "https://files.example.com/file", Headers: map[string]string{"secret-1 x": "v"}}, io.Discard, 1<<20); err == nil || strings.Contains(err.Error(), "secret-1") {
		t.Errorf("an invalid header name: %v", err)
	}
	// Why it was refused, for the shop's warning; the answer's text is never kept.
	for path, want := range map[string]DownloadRefused{
		"none": {Host: "files.example.com", Status: 404}, "licence": {Host: "files.example.com", Status: 400, Product: true},
	} {
		var refused *DownloadRefused
		if _, err := get("p1", "files.example.com/"+path, 1<<20); !errors.As(err, &refused) || *refused != want || strings.Contains(err.Error(), "Acme") {
			t.Errorf("%s: %v", path, err)
		}
	}
	if other.Load() != 0 {
		t.Error("the token went to the redirect's target")
	}
}

// The answer to fiscal.export.ask holds the account's access token, however
// short it is: only its size may reach the log (ut-docs#8977).
func TestFiscalExportAnswerIsNeverLogged(t *testing.T) {
	for _, out := range []string{
		`{"status":"ready","request":{"url":"https://a","headers":{"accesstoken":"secret-1"}}}`,
		`{"accesstoken":"secret-1"}`,
		`secret-1`,
	} {
		if line := wasmResultLogLine("p", FiscalExportAskEvent, out); strings.Contains(line, "secret-1") {
			t.Errorf("the log shows the token: %s", line)
		}
	}
}
