package pages

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
)

// Every registered /api/sync/ route, called from another device on the shop
// network without a credential, answers with a refusal. The few routes a new
// till needs before it has a credential are named, and even they must not
// answer an empty request with success.
func TestLANSyncRoutesRefuseWithoutCredential(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(moduleRootForSweep(t), "internal", "pages", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`HandleFunc\("([A-Z]+) (/api/sync/[^"]*)"`)
	type route struct{ method, path string }
	routes := map[route]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			routes[route{m[1], m[2]}] = true
		}
	}
	if len(routes) < 40 {
		t.Fatalf("found only %d sync routes", len(routes))
	}
	h := initHandlerForGuard(t, &config.Config{})
	param := regexp.MustCompile(`\{[^}]*\}`)
	for rt := range routes {
		for _, bearer := range []string{"", "Bearer wrong"} {
			r := httptest.NewRequest(rt.method, param.ReplaceAllString(rt.path, "1"), strings.NewReader("{}"))
			r.RemoteAddr = "203.0.113.50:50000"
			r.Header.Set("Content-Type", "application/json")
			if bearer != "" {
				r.Header.Set("Authorization", bearer)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			t.Logf("%s %s %q -> %d", rt.method, rt.path, bearer, rec.Code)
			if rec.Code < http.StatusBadRequest {
				t.Errorf("%s %s %q = %d %.200s", rt.method, rt.path, bearer, rec.Code, rec.Body.String())
			}
		}
	}
}

func moduleRootForSweep(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir {
			t.Fatal("no go.mod above the test")
		}
		dir = up
	}
}
