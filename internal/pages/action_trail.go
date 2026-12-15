package pages

import (
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/auth"
)

// trailSkipPrefixes are assets, probes and till-to-till traffic the bug report
// action trail never records (ut-docs#7792).
var trailSkipPrefixes = []string{"/public/", "/themes/", "/plugin-icons/", "/plugin-fonts/", "/api/sync/", "/o/"}

// trailSkipPaths are exact paths skipped: health/CSP probes, the heartbeat and
// the bug report's own routes.
var trailSkipPaths = map[string]bool{
	"/healthz":                    true,
	"/csp-report":                 true,
	"/api/window/input-heartbeat": true,
	"/ui/bugreport-chip":          true,
	"/ui/bugreport-contact":       true,
	"/api/issue-reports":          true,
	"/my-reports":                 true,
}

// trailSkip reports whether a request stays out of the action trail: any
// background poll (the one classifier auth uses for session touch) plus the
// lists above.
func trailSkip(r *http.Request) bool {
	if auth.IsBackgroundRequest(r) || trailSkipPaths[r.URL.Path] {
		return true
	}
	for _, p := range trailSkipPrefixes {
		if strings.HasPrefix(r.URL.Path, p) {
			return true
		}
	}
	return false
}
