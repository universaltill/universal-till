package issuereport

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/logging"
)

// PrivateValues are this shop's own names and numbers that a bug report's log
// lines must not carry (ut-docs#8773).
type PrivateValues struct {
	People   []string // staff login and display names
	Tills    []string
	Devices  []string
	Vouchers []string // gift voucher numbers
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
func MaskLogs(logs []logging.Problem) ([]logging.Problem, error) {
	if len(logs) == 0 {
		return logs, nil
	}
	out := append([]logging.Problem(nil), logs...)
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
	var values []privateValue
	var err error
	if PrivateValuesLookup != nil {
		var pv PrivateValues
		pv, err = PrivateValuesLookup(text.String())
		if err != nil {
			err = fmt.Errorf("read the shop's names: %w", err)
		}
		values = pv.compile() // on an error, what could be read is still used
	}
	for i := range out {
		msg := out[i].Msg
		folded := foldCase(msg)
		for _, v := range values {
			if strings.Contains(folded, v.fold) {
				msg = v.mask(msg)
				folded = foldCase(msg)
			}
		}
		msg = logging.MaskLine(msg)
		if long[i] {
			msg = cutBytes(msg, min(maxLineBytes, len(msg)-cutMargin)) + "…"
		}
		out[i].Msg = msg
	}
	return out, err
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

// writtenForms returns v as it stands in plain text, in a URL and in a %q.
func writtenForms(v string) []string {
	forms := []string{v}
	inner := func(quoted string) string { return quoted[1 : len(quoted)-1] }
	for _, f := range []string{
		url.PathEscape(v), url.QueryEscape(v),
		inner(strconv.Quote(v)), inner(strconv.QuoteToASCII(v)),
	} {
		if !slices.Contains(forms, f) {
			forms = append(forms, f)
		}
	}
	return forms
}

// Turkish has i and I with and without a dot, and upper and lower case pair
// them as no other language does, so a name is found with any of the four, in
// plain text, URL-encoded or as \u escape.
var (
	dotlessI = strings.NewReplacer("İ", "i", "ı", "i", "i\u0307", "i", "%C4%B0", "i", "%C4%B1", "i", "%c4%b0", "i", "%c4%b1", "i",
		"i%CC%87", "i", "i%cc%87", "i", `\u0130`, "i", `\u0131`, "i", `i\u0307`, "i")
	anyI = strings.NewReplacer("i", iClass, "I", iClass)
)

const iClass = `(?:[iIİı](?:\x{0307}|%CC%87|\\u0307)?|%C4%B[01]|\\u013[01])`

func foldCase(s string) string { return dotlessI.Replace(strings.ToLower(s)) }

type privateValue struct {
	re   *regexp.Regexp
	fold string // foldCase of the written form: a cheap check before re
	mark string
}

func (pv PrivateValues) compile() []privateValue {
	var out []privateValue
	add := func(values []string, flags string, mark func(string) string) {
		for _, v := range values {
			v = strings.TrimSpace(v)
			if utf8.RuneCountInString(v) < minPrivateLen {
				continue
			}
			for i, f := range writtenForms(v) {
				re := flags + regexp.QuoteMeta(f)
				if i > 0 || flags != "" { // %C3 and %c3 are the same
					re = "(?i)" + anyI.Replace(regexp.QuoteMeta(dotlessI.Replace(f)))
				}
				out = append(out, privateValue{regexp.MustCompile(re), foldCase(f), mark(v)})
			}
		}
	}
	fixed := func(m string) func(string) string { return func(string) string { return m } }
	var people []string
	for _, p := range pv.People {
		if !roleWords[strings.ToLower(strings.TrimSpace(p))] {
			people = append(people, p)
		}
	}
	add(pv.Vouchers, "(?i)", logging.MaskVoucher)
	add(pv.Devices, "", fixed(logging.MaskedDevice))
	add(people, "(?i)", fixed(logging.MaskedName))
	// Exact case: "Main till" is a till's name, "the main till" is prose.
	add(pv.Tills, "", fixed(logging.MaskedTill))
	// Longest first, so "Anna Schmidt" goes before "Anna".
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].fold) > len(out[j].fold) })
	return out
}

// mask replaces v where it stands alone, not inside a longer word or number.
func (v privateValue) mask(s string) string {
	var b strings.Builder
	last := 0
	for _, m := range v.re.FindAllStringIndex(s, -1) {
		before, _ := utf8.DecodeLastRuneInString(s[:m[0]])
		after, _ := utf8.DecodeRuneInString(s[m[1]:])
		if isWordRune(before) && !escapeEndRe.MatchString(s[max(0, m[0]-3):m[0]]) || isWordRune(after) || before == '[' && after == ']' { // the last: a mark
			continue
		}
		b.WriteString(s[last:m[0]])
		b.WriteString(v.mark)
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// escapeEndRe: the letter before the value belongs to an escape ("%20Anna",
// "\nAnna"), not to a word.
var escapeEndRe = regexp.MustCompile(`(?:%[0-9A-Fa-f]{2}|\\[nrt])$`)

func isWordRune(r rune) bool {
	return r != utf8.RuneError && (r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r))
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
