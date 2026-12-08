package actiontrail

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func setup(t *testing.T, skip func(*http.Request) bool) (http.Handler, *Ring) {
	t.Helper()
	r := &Ring{}
	t.Cleanup(SwapDefaultForTest(r))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("POST /pay", func(w http.ResponseWriter, req *http.Request) { w.WriteHeader(500) })
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, req *http.Request) { panic("x") })
	mux.HandleFunc("GET /flush", func(w http.ResponseWriter, req *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			w.WriteHeader(501)
		}
	})
	return Middleware(mux, skip), r
}

func TestMiddlewareRecordsRouteNotValues(t *testing.T) {
	h, ring := setup(t, nil)
	req := httptest.NewRequest("GET", "/items/42?q=secret", strings.NewReader("pin=1234"))
	h.ServeHTTP(httptest.NewRecorder(), req)
	s := ring.Snapshot()
	if len(s) != 1 {
		t.Fatalf("len %d", len(s))
	}
	if s[0].Route != "/items/{id}" || s[0].Kind != "page" || s[0].Status != 200 {
		t.Fatalf("%+v", s[0])
	}
	line := s[0].Line()
	for _, bad := range []string{"42", "secret", "1234"} {
		if strings.Contains(line, bad) {
			t.Fatalf("line leaks %q: %s", bad, line)
		}
	}
}

func TestMiddlewareUnmatched(t *testing.T) {
	h, ring := setup(t, nil)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/nope", nil))
	s := ring.Snapshot()
	if len(s) != 1 || s[0].Route != "(unmatched)" || s[0].Status != 404 {
		t.Fatalf("%+v", s)
	}
}

func TestMiddlewareSkip(t *testing.T) {
	h, ring := setup(t, func(*http.Request) bool { return true })
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/items/1", nil))
	if n := len(ring.Snapshot()); n != 0 {
		t.Fatalf("recorded %d", n)
	}
}

func TestMiddlewareKinds(t *testing.T) {
	h, ring := setup(t, nil)
	boosted := httptest.NewRequest("GET", "/items/1", nil)
	boosted.Header.Set("HX-Request", "true")
	boosted.Header.Set("HX-Boosted", "true")
	h.ServeHTTP(httptest.NewRecorder(), boosted)
	frag := httptest.NewRequest("GET", "/items/1", nil)
	frag.Header.Set("HX-Request", "true")
	h.ServeHTTP(httptest.NewRecorder(), frag)
	post := httptest.NewRequest("POST", "/pay", nil)
	post.Header.Set("HX-Trigger", "pay-btn-123")
	post.Header.Set("HX-Trigger-Name", "ten der")
	h.ServeHTTP(httptest.NewRecorder(), post)
	s := ring.Snapshot()
	if s[0].Kind != "page" || s[1].Kind != "call" || s[2].Kind != "call" {
		t.Fatalf("%+v", s)
	}
	if s[2].Status != 500 || s[2].Trigger != "pay-btn-#" || s[2].TriggerName != "tender" {
		t.Fatalf("%+v", s[2])
	}
	if !s[0].LAN {
		// httptest RemoteAddr is 192.0.2.1:1234, not loopback
		t.Fatalf("lan not flagged: %+v", s[0])
	}
}

func TestMiddlewareLoopbackNotLAN(t *testing.T) {
	h, ring := setup(t, nil)
	req := httptest.NewRequest("GET", "/items/1", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	h.ServeHTTP(httptest.NewRecorder(), req)
	if ring.Snapshot()[0].LAN {
		t.Fatal("loopback flagged lan")
	}
}

func TestMiddlewarePanicRecordedAndRepanics(t *testing.T) {
	h, ring := setup(t, nil)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("did not re-panic")
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/boom", nil))
	}()
	s := ring.Snapshot()
	if len(s) != 1 || s[0].Status != 500 {
		t.Fatalf("%+v", s)
	}
}

func TestMiddlewareFlushThroughWrapper(t *testing.T) {
	h, _ := setup(t, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/flush", nil))
	if rec.Code != 200 {
		t.Fatalf("flush failed through wrapper: %d", rec.Code)
	}
}

func TestMiddlewareCatchAllRecordedUnmatchedOn404(t *testing.T) {
	r := &Ring{}
	t.Cleanup(SwapDefaultForTest(r))
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/" {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write([]byte("<html></html>"))
	})
	h := Middleware(mux, nil)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/nope/777", nil))
	s := r.Snapshot()
	if len(s) != 2 || s[0].Route != "/" || s[1].Route != "(unmatched)" {
		t.Fatalf("%+v", s)
	}
}

func TestMiddlewarePanicKeepsWrittenStatus(t *testing.T) {
	r := &Ring{}
	t.Cleanup(SwapDefaultForTest(r))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /late", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(200)
		panic("after write")
	})
	mux.HandleFunc("GET /abort", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	h := Middleware(mux, nil)
	for _, p := range []string{"/late", "/abort"} {
		func() {
			defer func() {
				if rec := recover(); rec == nil {
					t.Errorf("%s: panic swallowed by the middleware", p)
				}
			}()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", p, nil))
		}()
	}
	s := r.Snapshot()
	if len(s) != 2 || s[0].Status != 200 || s[1].Status != 500 {
		t.Fatalf("%+v", s)
	}
}

type flushRec struct {
	*httptest.ResponseRecorder
	flushed bool
}

func (f *flushRec) Flush() { f.flushed = true }

func TestMiddlewareStatusWriterIsFlusher(t *testing.T) {
	r := &Ring{}
	t.Cleanup(SwapDefaultForTest(r))
	rec := &flushRec{ResponseRecorder: httptest.NewRecorder()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /sse", func(w http.ResponseWriter, _ *http.Request) {
		f, ok := w.(http.Flusher)
		if !ok {
			w.WriteHeader(501)
			return
		}
		f.Flush()
	})
	Middleware(mux, nil).ServeHTTP(rec, httptest.NewRequest("GET", "/sse", nil))
	if !rec.flushed || rec.Code == 501 {
		t.Fatalf("flush not forwarded: %d", rec.Code)
	}
}
