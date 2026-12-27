package notify

import (
	"net/url"
	"regexp"
	"strings"
	"sync"
)

// Target is a registered, safe place a notification's button may open. A row
// stores only the key (and params); the href is built here, never from stored
// or request text, so a row can never carry javascript:, an absolute URL or a
// path the till did not register (ADR-0193 decision 7).
type Target struct {
	Path         string         // relative, starts "/", not "//", no "\\", no ".."
	Anchor       string         // without '#'
	ParamPattern *regexp.Regexp // nil = no params allowed; every value must match
	Permission   string
	LabelKey     string      // locale key of the button naming the destination (UX: never a bare "Open")
	Available    func() bool // nil = always
}

var (
	targetsMu sync.RWMutex
	targets   = map[string]Target{
		"settings.update":       {Path: "/settings", Anchor: "settings-update", Permission: "settings", LabelKey: "notifications.action.open_settings"},
		"settings.about":        {Path: "/settings", Anchor: "settings-about", Permission: "settings", LabelKey: "notifications.action.open_settings"},
		"settings.registration": {Path: "/settings", Anchor: "registration", Permission: "settings", LabelKey: "notifications.action.open_settings"},
		"plugins.updates":       {Path: "/plugins", Permission: "plugin_management", LabelKey: "notifications.action.open_plugins"},
		"help.updates":          {Path: "/help/updates", Permission: ViewPermission, LabelKey: "notifications.action.open_help"},
		"tills":                 {Path: "/tills", Permission: "settings", LabelKey: "notifications.action.open_tills"},
		"terms.notice":          {Path: "/terms-notice", Permission: "settings", LabelKey: "notifications.action.open_terms_notice"},
	}
)

// Targets returns a copy of the registry (for the target guard).
func Targets() map[string]Target {
	targetsMu.RLock()
	defer targetsMu.RUnlock()
	out := make(map[string]Target, len(targets))
	for k, v := range targets {
		out[k] = v
	}
	return out
}

// SetAvailable sets the availability check of a registered target (pages wires
// the channel check at init so this package stays free of build imports).
func SetAvailable(key string, fn func() bool) {
	targetsMu.Lock()
	defer targetsMu.Unlock()
	if t, ok := targets[key]; ok {
		t.Available = fn
		targets[key] = t
	}
}

// safePath reports whether p is a plain relative path.
func safePath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return false
	}
	if strings.ContainsAny(p, "\\\r\n\t ") || strings.Contains(p, "..") || strings.Contains(p, "://") {
		return false
	}
	return true
}

// Href builds the escaped href for a target key. ok is false for an unknown
// key, a bad path or param, or a target that is not available on this till.
func Href(key string, params map[string]string) (string, bool) {
	targetsMu.RLock()
	t, ok := targets[key]
	targetsMu.RUnlock()
	if !ok || !safePath(t.Path) {
		return "", false
	}
	if t.Anchor != "" && strings.ContainsAny(t.Anchor, " #?/\\\r\n") {
		return "", false
	}
	if t.Available != nil && !t.Available() {
		return "", false
	}
	if len(params) > 0 && t.ParamPattern == nil {
		return "", false
	}
	q := url.Values{}
	for k, v := range params {
		if !t.ParamPattern.MatchString(v) || k == "" {
			return "", false
		}
		q.Set(k, v)
	}
	href := t.Path
	if len(q) > 0 {
		href += "?" + q.Encode()
	}
	if t.Anchor != "" {
		href += "#" + t.Anchor
	}
	return href, true
}
