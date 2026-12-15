package logging

import (
	"regexp"
	"strings"
	"sync"
	"time"
)

// In-memory event ring for tills that write no log file (Android and iOS,
// ADR-0092 follow-up). It keeps, per warn/error line, ONLY the level, a
// component name and a short error class — never the message text — so a
// shop can copy it into a support chat without leaking a receipt, price,
// product name or customer detail. It is bounded twice: at most
// ringMaxEntries entries (oldest evicted) and at most ringMaxBytes of text.
const (
	ringMaxEntries = 200
	ringMaxBytes   = 16 * 1024
)

// ringEntry is one kept event: no free text.
type ringEntry struct {
	At        time.Time
	Level     Level
	Component string
	Code      string
}

type eventRing struct {
	mu  sync.Mutex
	max int
	buf []ringEntry
}

func newEventRing(max int) *eventRing { return &eventRing{max: max} }

var globalRing = newEventRing(ringMaxEntries)

// componentRe accepts a code-style prefix ("cloudsync:", "[Backup]"): letters,
// underscore, dot, hyphen only — no digits, spaces or punctuation that would
// come from data. Anything else is "app".
var componentRe = regexp.MustCompile(`^\[?([A-Za-z][A-Za-z_.-]{0,31})[\]:]`)

// codeRules map substrings of a message to a fixed error class. The returned
// class is a constant from this table, so no message text can reach the ring.
var codeRules = []struct{ sub, code string }{
	{"timeout", "timeout"},
	{"timed out", "timeout"},
	{"deadline exceeded", "timeout"},
	{"connection refused", "refused"},
	{"no such host", "dns"},
	{"unreachable", "unreachable"},
	{"tls", "tls"},
	{"certificate", "tls"},
	{"disk full", "disk_full"},
	{"no space", "disk_full"},
	{"permission denied", "permission"},
	{"checksum", "checksum"},
	{"signature", "signature"},
	{"exit code", "plugin_exit"},
	{"exit_code", "plugin_exit"},
	{"panic", "panic"},
	{"401", "http_401"},
	{"403", "http_403"},
	{"404", "http_404"},
	{"409", "http_409"},
	{"426", "http_426"},
	{"429", "http_429"},
	{"500", "http_5xx"},
	{"502", "http_5xx"},
	{"503", "http_5xx"},
	{"locked", "db_locked"},
	{"not found", "not_found"},
	{"refused", "refused"},
	{"failed", "failed"},
}

// classify takes the component from the FORMAT string (a source-code literal),
// never from the formatted message: "%s: cannot read" with a product name as
// the argument would otherwise put that name in the ring as the component.
func classify(format, msg string) (component, code string) {
	component = "app"
	if m := componentRe.FindStringSubmatch(format); m != nil {
		component = strings.ToLower(m[1])
	}
	code = "other"
	low := strings.ToLower(msg)
	for _, r := range codeRules {
		if strings.Contains(low, r.sub) {
			code = r.code
			break
		}
	}
	return component, code
}

func (r *eventRing) add(at time.Time, level Level, format, msg string) {
	if level < Warn {
		return
	}
	c, code := classify(format, msg)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, ringEntry{At: at.UTC(), Level: level, Component: c, Code: code})
	if len(r.buf) > r.max {
		r.buf = append([]ringEntry(nil), r.buf[len(r.buf)-r.max:]...)
	}
}

func (r *eventRing) snapshot() []ringEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ringEntry(nil), r.buf...)
}

// text renders oldest-first, one line per entry, dropping the oldest lines
// until it fits ringMaxBytes.
func (r *eventRing) text() string {
	es := r.snapshot()
	lines := make([]string, len(es))
	total := 0
	for i, e := range es {
		lines[i] = e.At.Format(time.RFC3339) + " " + e.Level.String() + " " + e.Component + " " + e.Code + "\n"
		total += len(lines[i])
	}
	start := 0
	for total > ringMaxBytes && start < len(lines) {
		total -= len(lines[start])
		start++
	}
	return strings.Join(lines[start:], "")
}

// RingText is the redaction-safe recent-event text ("" when nothing was kept).
func RingText() string { return globalRing.text() }

// ResetRing clears the ring. Test-only.
func ResetRing() {
	globalRing.mu.Lock()
	globalRing.buf = nil
	globalRing.mu.Unlock()
}
