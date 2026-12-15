package actiontrail

import (
	"net/http"
	"strconv"
	"strings"
)

// MaxLineBytes bounds one trail line; 50 lines stay far under 16 KiB.
const MaxLineBytes = 256

const (
	maxIDLen    = 48
	maxRouteLen = 120
	maxMethod   = 8
)

// sanitizeID keeps only [A-Za-z0-9_-], replaces digit runs with "#" and caps
// the result, so a client-supplied element id can never carry typed text.
func sanitizeID(s string) string {
	var b strings.Builder
	inDigits := false
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			if !inDigits {
				b.WriteByte('#')
				inDigits = true
			}
			continue
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_', c == '-':
			b.WriteRune(c)
		}
		inDigits = false
	}
	out := b.String()
	if len(out) > maxIDLen {
		out = out[:maxIDLen]
	}
	return out
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// routeOf returns the ServeMux pattern without method or host, or
// "(unmatched)".
func routeOf(r *http.Request) string {
	p := r.Pattern
	if p == "" {
		return "(unmatched)"
	}
	if i := strings.IndexByte(p, ' '); i >= 0 {
		p = p[i+1:]
	}
	if i := strings.IndexByte(p, '/'); i > 0 {
		p = p[i:] // drop host part
	}
	return clip(p, maxRouteLen)
}

// Line renders the entry as one bounded line.
func (e Entry) Line() string {
	var b strings.Builder
	b.WriteString(clip(e.Kind, 4))
	b.WriteByte(' ')
	b.WriteString(clip(e.Method, maxMethod))
	b.WriteByte(' ')
	b.WriteString(clip(e.Route, maxRouteLen))
	b.WriteString(" -> ")
	b.WriteString(strconv.Itoa(e.Status))
	b.WriteByte(' ')
	b.WriteString(strconv.FormatInt(e.DurMS, 10))
	b.WriteString("ms")
	if e.Trigger != "" {
		b.WriteString(" trigger=" + clip(e.Trigger, maxIDLen))
	}
	if e.TriggerName != "" {
		b.WriteString(" name=" + clip(e.TriggerName, maxIDLen))
	}
	if e.LAN {
		b.WriteString(" lan")
	}
	return clip(b.String(), MaxLineBytes)
}
