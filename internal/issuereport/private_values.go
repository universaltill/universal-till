package issuereport

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/logging"
)

// PrivateValues are this shop's own names and numbers that a bug report's log
// lines must not carry (ut-docs#8773).
type PrivateValues struct {
	People    []string // staff login and display names
	Tills     []string
	Devices   []string
	Vouchers  []string // gift voucher numbers
	Customers []string // customer names
}

// PrivateValuesLookup, when set (Init), returns the shop's private values.
// text is all log text of one report, so the lookup can return only the
// voucher numbers that occur in it. Kept a hook so this package stays free of
// internal/data.
var PrivateValuesLookup func(text string) (PrivateValues, error)

// minPrivateLen: a shorter value would blank ordinary letters all over a line.
const minPrivateLen = 3

// roleWords are login names that name a job, not a person. They also occur in
// routes and messages ("/admin"), where support needs them.
var roleWords = map[string]bool{
	"admin": true, "cashier": true, "manager": true, "owner": true, "staff": true, "super_admin": true, "supervisor": true, "user": true,
}

// A line longer than maxLineBytes is cut, so that 50 panic stacks cannot make
// the search for names slow. cutMargin more is searched and then dropped: a
// name lying across the cut is masked whole, not left half.
const (
	maxLineBytes = 8 << 10
	cutMargin    = 1 << 10
)

// MaskLogs returns a copy of logs with secrets and personal values removed:
// the shop's own values first, by exact match, then whatever logging.MaskLine
// recognises by its shape. An error says that the shop's records could not be
// read in full: the lines, masked with what was read, may still hold a name.
// A report is saved all the same, because a broken database is itself worth
// reporting; the upload masks again and must not send such lines.
//
// It never panics: a value it cannot handle drops the lines, with an error.
func MaskLogs(logs []logging.Problem) (out []logging.Problem, err error) {
	if len(logs) == 0 {
		return logs, nil
	}
	defer func() {
		if r := recover(); r != nil {
			out = []logging.Problem{{At: logs[0].At, Level: "WARN", Msg: fmt.Sprintf("%d log lines left out: they could not be masked", len(logs))}}
			err = fmt.Errorf("mask log lines: %v", r)
		}
	}()
	out = append([]logging.Problem(nil), logs...)
	long := make([]bool, len(out))
	var text strings.Builder
	for i := range out {
		msg := logging.Redact(out[i].Msg)
		if len(msg) > maxLineBytes+cutMargin {
			msg, long[i] = cutBytes(msg, maxLineBytes+cutMargin), true
		}
		out[i].Msg = msg
		text.WriteString(msg)
		text.WriteByte('\n')
		if strings.ContainsAny(msg, `%\+`) {
			text.WriteString(unescape(msg))
			text.WriteByte('\n')
		}
	}
	views := make([]view, len(out))
	words := map[string]bool{}
	for i := range out {
		views[i] = readView(out[i].Msg)
		for w := range strings.FieldsFuncSeq(views[i].text, notWordRune) {
			words[w] = true
		}
	}
	var values []privateValue
	if PrivateValuesLookup != nil {
		pv, lerr := lookupPrivateValues(text.String())
		if lerr != nil {
			err = fmt.Errorf("read the shop's names: %w", lerr)
		}
		values = pv.compile(words) // on an error, what could be read is still used
	}
	for i := range out {
		msg := maskValues(out[i].Msg, views[i], values)
		msg = logging.MaskLine(msg)
		if long[i] {
			msg = cutBytes(msg, min(maxLineBytes, len(msg)-cutMargin)) + "…"
		}
		out[i].Msg = msg
	}
	return out, err
}

// lookupPrivateValues calls the hook; a panic in it is an error, not the end
// of the report or of the sync loop.
func lookupPrivateValues(text string) (pv PrivateValues, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("lookup panicked: %v", r)
		}
	}()
	return PrivateValuesLookup(text)
}

// cutBytes returns at most n bytes of s and never splits a character.
func cutBytes(s string, n int) string {
	for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:max(n, 0)]
}

var escapeRe = regexp.MustCompile(`(?:%[0-9A-Fa-f]{2})+|\+|\\u[0-9A-Fa-f]{4}|\\["\\]`)

// unescape undoes URL and %q escapes wherever they stand, so that a voucher
// number written that way is found in the shop's list.
func unescape(s string) string {
	return escapeRe.ReplaceAllStringFunc(s, func(m string) string {
		if m[0] == '\\' {
			if u, err := strconv.Unquote(`"` + m + `"`); err == nil {
				return u
			}
			return m
		}
		if u, err := url.QueryUnescape(m); err == nil {
			return u
		}
		return m
	})
}

// MaxMaskFailCount is how many upload ticks a report waits for the shop's
// names to become readable. On the last one it goes without its log lines:
// the reporter's words are worth more than the lines, and a name must not
// leave the till (ut-docs#8773).
const MaxMaskFailCount = 4

// maskFailures counts in memory too, for a disk that takes no write.
type maskFailures struct {
	mu     sync.Mutex
	counts map[string]int
}

var maskFailMemory = &maskFailures{counts: map[string]int{}}

func (m *maskFailures) raise(id string, stored int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counts[id] = max(m.counts[id], stored) + 1
	return m.counts[id]
}

func (m *maskFailures) clear(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.counts, id)
}

// RecordMaskFailure counts an upload tick at which a report's log lines could
// not be masked in full, and returns the count.
func RecordMaskFailure(id string) int {
	meta, path, err := loadMeta(id)
	n := maskFailMemory.raise(id, meta.MaskFailCount)
	if err == nil {
		meta.MaskFailCount = n
		if err := writeMeta(path, meta); err != nil {
			logging.L().Warnf("issue report %s: mask-fail count not stored: %v", id, err)
		}
	}
	return n
}

// ClearMaskFailure starts the count again once the names could be read.
func ClearMaskFailure(id string) {
	maskFailMemory.clear(id)
	meta, path, err := loadMeta(id)
	if err != nil || meta.MaskFailCount == 0 {
		return
	}
	meta.MaskFailCount = 0
	if err := writeMeta(path, meta); err != nil {
		logging.L().Warnf("issue report %s: mask-fail count not cleared: %v", id, err)
	}
}

func loadMeta(id string) (Meta, string, error) {
	var meta Meta
	path := filepath.Join(PendingDir, id, "meta.json")
	mb, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(mb, &meta)
	}
	return meta, path, err
}
