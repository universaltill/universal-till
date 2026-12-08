package actiontrail

import (
	"net"
	"net/http"
	"strings"
	"time"
)

type statusWriter struct {
	http.ResponseWriter
	status int
	first  []byte // up to 512 bytes of the first Write, for content sniffing
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 && code >= 200 { // 1xx are informational, not final
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	if s.first == nil && len(b) > 0 {
		n := len(b)
		if n > 512 {
			n = 512
		}
		s.first = append([]byte(nil), b[:n]...)
	}
	return s.ResponseWriter.Write(b)
}

// Flush forwards to the underlying Flusher, if any.
func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// contentType is the handler's Content-Type, or what net/http will sniff
// from the first bytes written when the handler left it unset.
func (s *statusWriter) contentType() string {
	if ct := s.ResponseWriter.Header().Get("Content-Type"); ct != "" {
		return ct
	}
	if len(s.first) > 0 {
		return http.DetectContentType(s.first)
	}
	return ""
}

// Unwrap lets http.ResponseController reach Flusher and friends.
func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func isLAN(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip := net.ParseIP(host)
	return ip == nil || !ip.IsLoopback()
}

// Middleware records every request not skipped. It must wrap the ServeMux
// directly: ServeMux sets r.Pattern on the request it receives, and wrappers
// that clone the request (r.WithContext) would hide it.
func Middleware(next http.Handler, skip func(*http.Request) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if skip != nil && skip(r) {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		trig := sanitizeID(r.Header.Get("HX-Trigger"))
		name := sanitizeID(r.Header.Get("HX-Trigger-Name"))
		hx := r.Header.Get("HX-Request") != ""
		boosted := r.Header.Get("HX-Boosted") == "true"
		done := false
		record := func(status int) {
			kind := "call"
			if r.Method == http.MethodGet && (!hx || boosted) && strings.HasPrefix(sw.contentType(), "text/html") {
				kind = "page"
			}
			route := routeOf(r)
			// The catch-all "/" pattern answers unknown URLs with 404.
			if route == "/" && status == http.StatusNotFound && r.URL.Path != "/" {
				route = "(unmatched)"
			}
			Record(Entry{
				At: start.UTC(), Method: r.Method, Route: route, Kind: kind,
				Status: status, DurMS: time.Since(start).Milliseconds(),
				Trigger: trig, TriggerName: name, LAN: isLAN(r.RemoteAddr),
			})
		}
		defer func() {
			if done {
				return
			}
			// next panicked; recoverMiddleware (outside) handles it. No recover()
			// here, so the panic keeps its original stack for that log line.
			// Keep a status already written, else 500.
			if sw.status != 0 {
				record(sw.status)
				return
			}
			record(http.StatusInternalServerError)
		}()
		next.ServeHTTP(sw, r)
		done = true
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		record(status)
	})
}
