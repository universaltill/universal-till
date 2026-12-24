package issuereport

import (
	"regexp"
	"sort"
	"strings"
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

// MaskLogs returns a copy of logs with secrets and personal values removed:
// the shop's own values first, by exact match, then whatever logging.MaskLine
// recognises by its shape. The report is made even when the shop's records
// cannot be read, because a broken database is itself worth reporting; the
// upload calls MaskLogs again, so the names get a second chance.
func MaskLogs(logs []logging.Problem) []logging.Problem {
	if len(logs) == 0 {
		return logs
	}
	out := append([]logging.Problem(nil), logs...)
	var text strings.Builder
	for i := range out {
		out[i].Msg = logging.Redact(out[i].Msg)
		text.WriteString(out[i].Msg)
		text.WriteByte('\n')
	}
	var values []privateValue
	if PrivateValuesLookup != nil {
		pv, err := PrivateValuesLookup(text.String())
		if err != nil {
			logging.L().Warnf("issue report: the shop's names could not be read, log lines are masked by shape only: %v", err)
		}
		values = pv.compile() // on an error, what could be read is still used
	}
	for i := range out {
		for _, v := range values {
			out[i].Msg = v.mask(out[i].Msg)
		}
		out[i].Msg = logging.MaskLine(out[i].Msg)
	}
	return out
}

type privateValue struct {
	re   *regexp.Regexp
	mark string
	len  int
}

func (pv PrivateValues) compile() []privateValue {
	var out []privateValue
	add := func(values []string, flags string, mark func(string) string) {
		for _, v := range values {
			v = strings.TrimSpace(v)
			if utf8.RuneCountInString(v) < minPrivateLen {
				continue
			}
			out = append(out, privateValue{regexp.MustCompile(flags + regexp.QuoteMeta(v)), mark(v), len(v)})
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
	sort.SliceStable(out, func(i, j int) bool { return out[i].len > out[j].len })
	return out
}

// mask replaces v where it stands alone, not inside a longer word or number.
func (v privateValue) mask(s string) string {
	var b strings.Builder
	last := 0
	for _, m := range v.re.FindAllStringIndex(s, -1) {
		before, _ := utf8.DecodeLastRuneInString(s[:m[0]])
		after, _ := utf8.DecodeRuneInString(s[m[1]:])
		if isWordRune(before) || isWordRune(after) || before == '[' && after == ']' { // the last: a mark
			continue
		}
		b.WriteString(s[last:m[0]])
		b.WriteString(v.mark)
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func isWordRune(r rune) bool {
	return r != utf8.RuneError && (r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r))
}
