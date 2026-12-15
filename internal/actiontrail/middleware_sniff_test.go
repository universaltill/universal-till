package actiontrail

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Real handlers (template.Execute) never set Content-Type; net/http sniffs it
// after the first Write, so the middleware must still classify an HTML GET as
// a page (tester, ut-docs#7792).
func TestMiddlewarePageKindWhenContentTypeSniffed(t *testing.T) {
	r := &Ring{}
	t.Cleanup(SwapDefaultForTest(r))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /p", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<!doctype html><html><body>hi</body></html>"))
	})
	Middleware(mux, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/p", nil))
	s := r.Snapshot()
	if len(s) != 1 || s[0].Kind != "page" {
		t.Fatalf("want kind page, got %+v", s)
	}
}
