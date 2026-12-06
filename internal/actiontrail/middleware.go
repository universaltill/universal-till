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
	ctype  string
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
		s.ctype = s.ResponseWriter.Header().Get("Content-Type")
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
		s.ctype = s.ResponseWriter.Header().Get("Content-Type")
	}
	return s.ResponseWriter.Write(b)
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
			if r.Method == http.MethodGet && (!hx || boosted) && strings.HasPrefix(sw.ctype, "text/html") {
				kind = "page"
			}
			Record(Entry{
				At: start.UTC(), Method: r.Method, Route: routeOf(r), Kind: kind,
				Status: status, DurMS: time.Since(start).Milliseconds(),
				Trigger: trig, TriggerName: name, LAN: isLAN(r.RemoteAddr),
			})
		}
		defer func() {
			if done {
				return
			}
			// next panicked: record a 500 and let recoverMiddleware handle it.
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
