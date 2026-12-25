package logging

import (
	"net/url"
	"regexp"
	"strings"
)

// Personal values in log lines (ut-docs#8773). Redact removes secrets; this
// file removes what is not a secret but still tells who or which voucher: a
// gift voucher's number and balance, a staff login name, a till's name, a
// device id and the user name inside a home-folder path. A WARN or ERROR line
// leaves the till in a bug report, where our support staff and a shop's
// partner read it.
//
// Kept apart from redact.go on purpose: the cloud holds an exact copy of that
// file, and this rule belongs to the till, which knows what its lines mean.
//
// Three layers: the call site does not log the value (MaskVoucher, MaskPath;
// TestProblemLinesCarryNoPersonalValues), the Problems ring keeps only
// MaskLine'd text, and issuereport removes the shop's own known names and
// voucher numbers when a report is saved and again when it is sent.

// Marks MaskLine leaves in place of a value.
const (
	MaskedName   = "[name]"
	MaskedTill   = "[till]"
	MaskedDevice = "[device]"
	maskedAmount = "[amount]"
)

// MaskVoucher returns a gift voucher number as "…" and its last 4 characters,
// enough for the shop to find it in its own voucher list and too little to
// redeem it. A number of 4 characters or fewer is hidden whole.
func MaskVoucher(number string) string {
	if number == "" || strings.HasPrefix(number, "…") {
		return number
	}
	r := []rune(number)
	if len(r) <= 4 {
		return "…"
	}
	return "…" + string(r[len(r)-4:])
}

// voucherActions are the route words that can follow a number. The number's
// own slashes are decoded in URL.Path, so everything before them is number.
const voucherActions = `(/(?:adjust|print-slip|top-up|redeem|release))?`

var (
	voucherPathRe = regexp.MustCompile(`(/vouchers/)([^"?\r\n]+?)` + voucherActions + `(["?\r\n]|$)`)
	// A key=value in a URL or a line: ?voucher=X, voucher_id=X.
	voucherParamRe = regexp.MustCompile(`(?i)(voucher[a-z_]*=)([^\s&:"'\\;,]+)`)
)

// voucherPages are the fixed route words after /vouchers/, not numbers.
var voucherPages = map[string]bool{"import": true, "export": true, "list": true}

// MaskPath returns a request path with the voucher number in it masked.
func MaskPath(path string) string {
	return maskGroup2(voucherParamRe, maskPathNumbers(voucherPathRe, path))
}

func maskPathNumbers(re *regexp.Regexp, s string) string {
	return replaceGroups(re, s, func(g []string) string {
		if voucherPages[g[2]] {
			return g[0]
		}
		return g[1] + MaskVoucher(g[2]) + g[3] + g[4]
	})
}

// maskGroup2 masks the second group as a voucher number, unless it is a mere
// yes or no.
func maskGroup2(re *regexp.Regexp, s string) string {
	return replaceGroups(re, s, func(g []string) string {
		if v := strings.ToLower(g[2]); v == "true" || v == "false" || v == "null" {
			return g[0]
		}
		return g[1] + MaskVoucher(g[2])
	})
}

const quoted = `"((?:[^"\\]|\\.)*)"`

var (
	// In a whole line a path ends at a space: what follows is prose.
	voucherURLRe = regexp.MustCompile(`(/vouchers/)([^"?\s:]+?)` + voucherActions + `(["?\s:]|$)`)
	// voucher "X" with up to 60 characters between, such as
	// `voucher overdrawn: "X"` or `voucher redemption "X"`.
	voucherQuotedRe = regexp.MustCompile(`(?i)(voucher[^"/\r\n]{0,60}?)` + quoted)
	// Older tills write some numbers without quotes: `voucher slip X: ...`.
	voucherBareRe = regexp.MustCompile(`(?i)(\bvoucher (?:lookup|redeem|adjust|release|correction|slip|top-up) )([^\s":(]+)`)
	voucherWordRe = regexp.MustCompile(`(?i)voucher`)
	amountRe      = regexp.MustCompile(`(?i)\b((?:balance(?: is| now| went to| of)?|tendered|expected|top-up|recorded|retried at) )[^\s\d,;:()]{0,4}\d(?:[\d.,]*\d)?`)

	userNameRe = regexp.MustCompile(`(?i)(\b(?:create user|username) )` + quoted)
	tillNameRe = regexp.MustCompile(`(?i)(\btill name )` + quoted)
	deviceRe   = regexp.MustCompile(`(\b(?:for device|this till is) )` + quoted)
	bareDevRe  = regexp.MustCompile(`(\breplica device )(\S+)`)
	// "/Users/Jane Doe/x" first: up to 3 more words, and a "/" or quote must
	// follow, else the words are the sentence's.
	unixHomeSpaceRe = regexp.MustCompile(`((?:^|[\s"'(=:,/])(?:/var)?/home/|/Users/)[^/\\\s"':;,()]+(?: [^/\\\s"':;,()]+){1,3}([/"])`)
	unixHomeRe      = regexp.MustCompile(`((?:^|[\s"'(=:,/])(?:/var)?/home/|/Users/)[^/\\\s"':;,()]+`)
	windowsHome     = regexp.MustCompile(`(?i)(\\users\\+)[^\\/\r\n"':;,()]+`)
)

// bareStop are the words that follow `voucher top-up` and the like in a
// sentence, where no number stands.
var bareStop = map[string]bool{
	"a": true, "failed": true, "for": true, "of": true, "on": true, "over": true, "refused": true, "to": true,
}

// MaskLine masks the personal values it can recognise by how our lines and
// wrapped errors write them. It cannot know a bare name; the report build
// does that from the shop's own records. A second pass changes nothing.
func MaskLine(line string) string {
	line = maskPathNumbers(voucherURLRe, line)
	if voucherWordRe.MatchString(line) {
		line = maskGroup2(voucherParamRe, line)
		line = maskEncodedJSON(line)
		line = maskJSONVouchers(line)
		line = replaceGroups(voucherQuotedRe, line, func(g []string) string {
			if isPathOrURL(g[2]) || isJSONPunctuation(g[2]) {
				return g[0]
			}
			return g[1] + `"` + MaskVoucher(g[2]) + `"`
		})
		line = replaceGroups(voucherBareRe, line, func(g []string) string {
			if bareStop[strings.ToLower(g[2])] {
				return g[0]
			}
			return g[1] + MaskVoucher(g[2])
		})
		line = amountRe.ReplaceAllString(line, "${1}"+maskedAmount)
	}
	line = userNameRe.ReplaceAllString(line, `${1}"`+MaskedName+`"`)
	line = tillNameRe.ReplaceAllString(line, `${1}"`+MaskedTill+`"`)
	line = deviceRe.ReplaceAllString(line, `${1}"`+MaskedDevice+`"`)
	line = bareDevRe.ReplaceAllString(line, "${1}"+MaskedDevice)
	line = unixHomeSpaceRe.ReplaceAllString(line, "${1}"+MaskedName+"${2}")
	line = unixHomeRe.ReplaceAllString(line, "${1}"+MaskedName)
	return windowsHome.ReplaceAllString(line, "${1}"+MaskedName)
}

var (
	// "voucher_id": or "vouchers": in JSON, its quotes plain or escaped by a
	// surrounding %q.
	voucherKeyRe = regexp.MustCompile(`(?i)voucher[a-z_]*\\*"\s*:\s*`)
	numberKeyRe  = regexp.MustCompile(`(?i)^(?:id|code|number|voucher.*)$`)
	// JSON inside a URL starts with an encoded {, [ or ".
	encodedJSONRe = regexp.MustCompile(`(?i)%(?:7B|5B|22)[^\s"'&]*`)
	percentRe     = regexp.MustCompile(`(?:%[0-9A-Fa-f]{2})+|\+`)
)

// maskEncodedJSON masks JSON that stands URL-encoded in a line. A part
// without a voucher number is left as it was written.
func maskEncodedJSON(line string) string {
	return encodedJSONRe.ReplaceAllStringFunc(line, func(enc string) string {
		plain := percentRe.ReplaceAllStringFunc(enc, func(p string) string {
			if u, err := url.QueryUnescape(p); err == nil {
				return u
			}
			return p
		})
		if masked := maskJSONVouchers(plain); masked != plain {
			return url.QueryEscape(masked)
		}
		return enc
	})
}

// maskJSONVouchers masks the numbers under every voucher key: a single
// string, each string of a list, and the id, code or number of each object,
// at any depth. The line may be cut off in the middle.
func maskJSONVouchers(line string) string {
	var b strings.Builder
	for {
		m := voucherKeyRe.FindStringIndex(line)
		if m == nil {
			b.WriteString(line)
			return b.String()
		}
		b.WriteString(line[:m[1]])
		line = line[m[1]:]
		n := maskJSONValue(&b, line)
		line = line[n:]
	}
}

// maskJSONValue writes the JSON value line starts with, masked, and returns
// how much of line it read.
func maskJSONValue(b *strings.Builder, line string) int {
	var open []byte // the brackets we are in
	key := "voucher"
	for i := 0; i < len(line); {
		start := i
		for i < len(line) && line[i] == '\\' {
			i++
		}
		if i < len(line) && line[i] == '"' {
			quote := line[start : i+1]
			i++
			text, closed, rest := jsonString(line[i:], quote)
			next := strings.TrimLeft(rest, " \t")
			inObject := len(open) > 0 && open[len(open)-1] == '{'
			switch {
			case inObject && strings.HasPrefix(next, ":"):
				key = text
			case !inObject || numberKeyRe.MatchString(key):
				text = MaskVoucher(text)
			}
			b.WriteString(quote + text + closed)
			i = len(line) - len(rest)
		} else {
			i = max(i, start+1)
			b.WriteString(line[start:i])
			switch c := line[start]; c {
			case '{', '[':
				open = append(open, c)
			case '}', ']':
				if len(open) > 0 {
					open = open[:len(open)-1]
				}
			}
		}
		if len(open) == 0 {
			return i
		}
	}
	return len(line)
}

// jsonString reads a string up to its closing quote, which is written like
// the opening one: a quote with more backslashes belongs to the text. rest is
// what follows, and closed is empty when the line was cut inside the string.
func jsonString(s, quote string) (text, closed, rest string) {
	for i := 0; i < len(s); i++ {
		start := i
		for i < len(s) && s[i] == '\\' {
			i++
		}
		if i == len(s) || s[i] != '"' {
			continue
		}
		if s[start:i+1] == quote {
			return s[:start], quote, s[i+1:]
		}
		if quote == `"` && (i-start)%2 == 0 { // a text that ends in backslashes
			return s[:i], quote, s[i+1:]
		}
	}
	return s, "", ""
}

// isPathOrURL tells an address in quotes from a number that has slashes.
func isPathOrURL(s string) bool {
	return strings.HasPrefix(s, "/") || strings.Contains(s, "://")
}

// isJSONPunctuation: the "quoted" text is what stands between two JSON
// strings, as in "voucher_id":"X", where the first quote closes the key.
func isJSONPunctuation(s string) bool {
	return strings.Trim(s, `\:,{}[] `) == "" || strings.HasPrefix(strings.TrimLeft(s, `\ `), ":")
}

// replaceGroups is ReplaceAllStringFunc with the submatches.
func replaceGroups(re *regexp.Regexp, s string, f func(groups []string) string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string { return f(re.FindStringSubmatch(m)) })
}
