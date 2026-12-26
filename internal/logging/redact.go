package logging

import (
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	secretsMu sync.RWMutex
	secrets   []string
)

// RegisterSecret makes Redact remove this exact value from every log line,
// whatever it looks like (ADR-0235: the per-process shell cookie must never be
// logged, even in a shape the heuristics below would not recognise). Values
// shorter than 16 characters are ignored (too short to be a random secret and
// too likely to blank ordinary words). The set is bounded.
func RegisterSecret(v string) {
	if len(v) < 16 {
		return
	}
	secretsMu.Lock()
	defer secretsMu.Unlock()
	for _, s := range secrets {
		if s == v {
			return
		}
	}
	if len(secrets) < 8 {
		secrets = append(secrets, v)
	}
}

// redactedMark replaces every secret Redact removes.
const redactedMark = "[REDACTED]"

// Free-text log redaction for every log sink (ut-docs#2720): the log file,
// stdout/stderr and the Problems ring that bug-report bundles and the cloud
// heartbeat carry off the till (ut-docs#3145). The diagnostics
// stream (internal/diagnostics, ADR-0092) never carries free text at all —
// its events are closed enums plus ids validated against an id charset —
// so there is no string redactor there to reuse; this applies the same
// rule ("no credential, cookie or token ever leaves as data") to prose log
// lines, which can't be schema-checked. It errs on the side of removing
// too much: a false positive costs a log detail, a false negative leaks a
// credential onto disk or off the till.
var (
	// "Bearer <tok>" / "Basic <b64>" wherever they appear.
	authSchemeRe = regexp.MustCompile(`(?i)\b(bearer|basic)(\s+)[A-Za-z0-9._~+/=-]+`)

	// key=value / key: value / "key":"value" where the key names a secret.
	// Each alternative below is boundary-tolerant in its own way (ut-docs#2728):
	//   - "pin": bare \bpin, OR any prefix ending in "_"/"-" then "pin"
	//     ("admin_pin", "manager-pin"), plus an optional "_"/"-" suffix
	//     ("pin_code"). This is what makes "admin_pin"/"user_pin" match
	//     while "shipping"/"pinned"/"spin"/"pinning" (pin glued directly to
	//     other letters, no separator) do not.
	//   - "otp"/"totp"/"hotp": \b-bounded literal words only, so "photpx"
	//     (hotp mid-word, no boundary) survives; optional "_"/"-" suffix
	//     for "otp_code".
	//   - "session": optional "ut_"/"ut-" prefix, optional "_id"/"id"
	//     suffix — enumerated rather than suffix-tolerant so "sessions"
	//     and "session_count" (diagnostic counts) are NOT secrets.
	//   - "[?&]code": an OAuth authorization code in a query string
	//     (?code=/&code=) — bare "code" elsewhere (status/exit/error code,
	//     country_code, currency_code) is not a secret.
	//   - "cookie": prefix- and suffix-tolerant ("cookies", "cookie_value",
	//     "session_cookie"); a bare count ("cookie_count=3", "cookies=3") is
	//     kept by redactSecretKV via cookieCountKeyRe (ut-docs#7533). A
	//     Cookie/Set-Cookie header line is redacted whole by cookieHeaderRe
	//     before this runs.
	//   - the enumerated *_code keys: one-time/pairing/device/... codes.
	//   - a glued "PIN"/"OTP" is a key only with its capitals ("UserPIN",
	//     "AdminPin", "PINHash" from a printed struct), so "Shipping" and
	//     "PINNED" are not.
	// Quotes and the separator may be escaped (\", \\\", %22, %3A, %3D), as
	// in JSON inside JSON or a URL. A quoted value may hold escaped quotes,
	// and one cut off before its closing quote ends with its line.
	secretKVRe = regexp.MustCompile(`(?i)((?:\\*["']|%2[27])?(?:[A-Za-z0-9_.-]*(?:token|secret|password|passwd|passphrase|api[_-]?key|authorization|credential|private[_-]?key)[A-Za-z0-9_.-]*|[A-Za-z0-9_.-]*cookie[A-Za-z0-9_.-]*|(?:\bpin|%[0-9A-F]{2}pin|[A-Za-z0-9.-]*[_-]pin)(?:[_-][A-Za-z0-9_.-]*)?|(?-i:[A-Za-z0-9_.-]*[a-z0-9](?:PIN|Pin|OTP|Otp)(?:Hash|Code|Value|Salt)?)|(?-i:\b(?:PIN|Pin|pin|OTP|Otp|otp)(?:Hash|Code|Value|Salt))|\bpwd|\b(?:otp|totp|hotp)(?:[_-][A-Za-z0-9_.-]*)?|\b(?:ut[_-])?session(?:[_-]?id)?|[?&]code|\b(?:auth|authorization|pairing|redeem|device|user|verification|recovery|reset)_code\b)(?:\\*["']|%2[27])?\s*(?:[:=]|%3[AD])\s*)(\\"(?:[^"\\]|\\\\(?:\\")?)*\\"|\\+"[^"]*"|\\+'[^']*'|\\+["'][^"'\r\n]*|"(?:[^"\\]|\\.)*"|"[^"]*"|"[^"\r\n]*|'[^']*'|'[^'\r\n]*|[^\s,;&"'}\]]+)`)

	// scheme://[user]:password@host (ut-docs#7533): the user may be empty
	// ("redis://:pw@host") and the password runs to the LAST '@' of the
	// authority, so "p@ssw0rd" is not cut at its own '@'. The ':' is still
	// required, so a bare "user@host" is untouched.
	urlUserinfoRe = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^/\s:@]*:[^/\s]*@`)

	// Authorization / Proxy-Authorization header (ut-docs#7533): the whole
	// "<scheme> <credential>" goes — Token, Digest, ApiKey, Bot, not just
	// Bearer/Basic — plus Digest-style trailing k=v parameters, whose quoted
	// values may hold spaces. Go's http.Header %v shape
	// ("map[Authorization:[Token x]]") is covered too; redactHeaderValues
	// leaves an already-redacted value alone, so a second pass is a no-op.
	authHeaderRe = regexp.MustCompile(`(?i)((?:"|')?(?:proxy-)?authorization(?:"|')?\s*[:=]\s*)(?:"[^"]*"|'[^']*'|\S+(?:[ \t]+[^\s=](?:"[^"]*"|[^\s"])*)?(?:[ \t]+[A-Za-z0-9_.-]+=(?:"[^"]*"|[^\s"])*)*)`)

	// Cookie / Set-Cookie header (ut-docs#7533): everything after the key to
	// end of line, so every cookie goes, not only the first — also a JSON or
	// http.Header array ("Set-Cookie":["a=1","b=2"]). A quoted JSON string
	// value is left to secretKVRe; "cookie_count=3" is not this key.
	cookieHeaderRe = regexp.MustCompile(`(?i)((?:"|')?\b(?:set[_-])?cookie(?:"|')?\s*[:=]\s*)[^\s"'][^\r\n]*`)

	// cookieCountKeyRe: a cookie-named key whose all-digit value is a count,
	// not a cookie ("cookie_count=3", "cookies=3"; ut-docs#7533).
	cookieCountKeyRe = regexp.MustCompile(`(?i)^(?:"|')?cookies?(?:[_.-]?(?:count|len|length|size|bytes|num|total))?(?:"|')?\s*[:=]\s*$`)
	allDigitsRe      = regexp.MustCompile(`^[0-9]+$`)

	// passwordKeyRe: keys whose unquoted value may be a multi-word
	// passphrase (ut-docs#7533). nextKeyWordRe ends such a value.
	passwordKeyRe = regexp.MustCompile(`(?i)password|passwd|passphrase|pwd`)
	nextKeyWordRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+[=:]`)

	// JWTs.
	jwtRe = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}`)

	// Unlabelled high-entropy runs (hex/base64 tokens, 32+ chars). '/' and
	// '=' are deliberately NOT in the run so file paths and "KEY=value"
	// labels split into separate words and are judged on their own.
	longTokenRe = regexp.MustCompile(`[A-Za-z0-9_+-]{32,}`)
	uuidRe      = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

	// panRunRe finds maximal runs of digit groups joined by a single space,
	// dash, dot, plus or underscore, plain or as a percent escape
	// (ut-docs#2728), of any length. A card number is contiguous
	// ("4111111111111111") or grouped ("4111 1111 1111 1111" /
	// "4111-1111-1111-1111" / Amex "3782 822463 10005"), but in a log line
	// it is often glued to a neighbouring number with the same separator
	// ("qty 2 4111111111111111", "table 12 4111 1111 1111 1111",
	// "4111111111111111 5"), so redactPANs checks every group-aligned
	// sub-span of the run, not just the run as a whole. RE2 has no
	// backreference to require the SAME separator throughout, so each span
	// is re-checked in Go by looksLikePAN — which is also where the Luhn
	// and IIN checks live, since neither is expressible as a regexp either.
	panRunRe = regexp.MustCompile(`\d+(?:(?:[ .+_-]|%2[0BDEbde])\d+)*`)

	// pinWordRe: a PIN written after the word alone ("pin 1234", "PIN is
	// 1234"). Four digits or more, so "pin 17" stays readable. It runs after
	// redactPANs, which must see a card number whole.
	pinWordRe = regexp.MustCompile(`((?:(?i:\bpin|[_-]pin)|[a-z0-9](?:PIN|Pin))(?i:[ \t]+(?:is|was|code|number|entered))*[ \t]+["']?)\d{4,12}\b`)
)

// Redact returns line with credentials, tokens and token-looking strings
// replaced by [REDACTED]. UUIDs (till/store/order ids), versions, paths,
// hosts and prose are kept — they are what makes a log diagnosable.
func Redact(line string) string {
	secretsMu.RLock()
	for _, sec := range secrets {
		if strings.Contains(line, sec) {
			line = strings.ReplaceAll(line, sec, redactedMark)
		}
	}
	secretsMu.RUnlock()
	line = jwtRe.ReplaceAllString(line, redactedMark)
	line = redactHeaderValues(authHeaderRe, line)
	line = redactHeaderValues(cookieHeaderRe, line)
	line = authSchemeRe.ReplaceAllString(line, "${1}${2}"+redactedMark)
	line = urlUserinfoRe.ReplaceAllString(line, "${1}"+redactedMark+"@")
	line = redactSecretKV(line)
	line = longTokenRe.ReplaceAllStringFunc(line, func(m string) string {
		if !looksLikeToken(m) {
			return m
		}
		return redactedMark
	})
	line = redactPANs(line)
	return pinWordRe.ReplaceAllString(line, "${1}"+redactedMark)
}

// redactSecretKV replaces the value of every secretKVRe match. An unquoted
// password-class value also swallows the following space-separated words up
// to the next key=/key: word or a ',' ';' '&' (ut-docs#7533): RE2 has no
// lookahead, so the extent is found here.
func redactSecretKV(line string) string {
	idx := secretKVRe.FindAllStringSubmatchIndex(line, -1)
	if idx == nil {
		return line
	}
	var b strings.Builder
	last := 0
	for _, m := range idx {
		if m[0] < last {
			// A passphrase swallowed the start of this match (its key):
			// the rest of it goes too, so its value can't survive.
			if m[1] > last {
				last = m[1]
			}
			continue
		}
		val := line[m[4]:m[5]]
		// The unquoted value stops before ']', so an already-redacted value
		// reads as "[REDACTED" — leave it be, so a second pass is a no-op
		// (the ring, bundles and uploads each redact; ut-docs#3145).
		if val == redactedMark || val == strings.TrimSuffix(redactedMark, "]") {
			continue
		}
		if allDigitsRe.MatchString(val) && cookieCountKeyRe.MatchString(line[m[2]:m[3]]) {
			continue
		}
		end := m[1]
		if q := strings.TrimLeft(val, `\`); (q == "" || q[0] != '"' && q[0] != '\'') && passwordKeyRe.MatchString(line[m[2]:m[3]]) {
			end = extendPasswordValue(line, end)
		}
		b.WriteString(line[last:m[4]])
		b.WriteString(redactedMark)
		last = end
	}
	b.WriteString(line[last:])
	return b.String()
}

// redactHeaderValues replaces the value (everything after group 1) of every
// re match, except a value already starting with the redaction mark, so a
// second pass is a no-op (ut-docs#7533, ut-docs#3145).
func redactHeaderValues(re *regexp.Regexp, line string) string {
	idx := re.FindAllStringSubmatchIndex(line, -1)
	if idx == nil {
		return line
	}
	var b strings.Builder
	last := 0
	for _, m := range idx {
		if strings.HasPrefix(line[m[3]:m[1]], strings.TrimSuffix(redactedMark, "]")) {
			continue
		}
		b.WriteString(line[last:m[3]])
		b.WriteString(redactedMark)
		last = m[1]
	}
	b.WriteString(line[last:])
	return b.String()
}

// extendPasswordValue returns the end of a multi-word password value that
// began before line[end:] (ut-docs#7533).
func extendPasswordValue(line string, end int) int {
	for {
		i := end
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i == end || i >= len(line) {
			return end
		}
		j := i
		for j < len(line) && !strings.ContainsRune(" \t\r\n,;&\"'}]", rune(line[j])) {
			j++
		}
		if j == i || nextKeyWordRe.MatchString(line[i:j]) {
			return end
		}
		end = j
	}
}

// redactPANs replaces card numbers (ut-docs#2728): within each panRunRe
// run, a span of whole digit groups holding 13-19 digits is redacted only
// when looksLikePAN confirms it — a Luhn-invalid run, a 13-digit unix-ms
// timestamp (leads with 1, not a card IIN), a short order number and a
// UUID all fail that check and survive untouched. Spans always start and
// end on a group boundary, so part of a longer contiguous digit run is
// never cut out. Scanning left to right, the longest confirmed span from
// the earliest group start wins and scanning resumes after it. Work is
// linear in the run length: a span holds at most 19 digits, hence at most
// 19 groups, so each start position tries at most 19 spans.
func redactPANs(line string) string {
	runs := panRunRe.FindAllStringIndex(line, -1)
	if runs == nil {
		return line
	}
	var b strings.Builder
	last := 0
	for _, run := range runs {
		for _, span := range panSpans(line, run[0], run[1]) {
			b.WriteString(line[last:span[0]])
			b.WriteString(redactedMark)
			last = span[1]
		}
	}
	if last == 0 {
		return line
	}
	b.WriteString(line[last:])
	return b.String()
}

// panSpans returns the [start,end) offsets, in order and non-overlapping,
// of the confirmed card numbers inside the digit-group run line[rs:re].
func panSpans(line string, rs, re int) [][2]int {
	// Split the run into its digit groups; a separator is one byte or a
	// percent escape of one.
	var groups [][2]int
	for i := rs; i < re; {
		j := i
		for j < re && line[j] >= '0' && line[j] <= '9' {
			j++
		}
		groups = append(groups, [2]int{i, j})
		i = j + 1
		if j < re && line[j] == '%' {
			i = j + 3
		}
	}
	// "%204111..." may begin inside a percent escape, "100%4111..." does not:
	// the first group is tried whole, then without two digits. A group glued
	// to a letter ("0f8f", "12abc") is part of a word, not a number of its own.
	escaped := rs > 0 && line[rs-1] == '%' && groups[0][1]-rs > 2
	if rs > 0 && isASCIILetter(line[rs-1]) && (rs < 3 || line[rs-3] != '%') {
		groups = groups[1:]
	}
	if n := len(groups); n > 0 && re < len(line) && isASCIILetter(line[re]) {
		groups = groups[:n-1]
	}
	var out [][2]int
	for i := 0; i < len(groups); {
		best := -1
		start := groups[i][0]
		digits := 0
		for j := i; j < len(groups); j++ {
			digits += groups[j][1] - groups[j][0]
			if digits > 19 {
				break
			}
			if digits >= 13 && looksLikePAN(line[start:groups[j][1]]) {
				best = j
			}
		}
		if best < 0 && i == 0 && escaped {
			escaped = false
			groups[0][0] += 2
			continue
		}
		if best < 0 {
			i++
			continue
		}
		out = append(out, [2]int{start, groups[best][1]})
		i = best + 1
	}
	return out
}

// looksLikePAN validates one group-aligned digit span from panSpans: a single consistent
// separator (space, dash, or none) throughout, a real card IIN (first
// digit 2-6 — a Unix-ms timestamp leads with 1), a valid Luhn
// checksum, and not a YYYYMMDD-HHMMSS date-time stamp.
func looksLikePAN(candidate string) bool {
	if isDateTimeStamp(candidate) {
		return false
	}
	var sep byte
	haveSep := false
	var sizes [5]int
	group := 0
	digits := make([]byte, 0, len(candidate))
	for i := 0; i < len(candidate); i++ {
		c := candidate[i]
		if c == '%' {
			switch candidate[i+2] {
			case '0':
				c = ' '
			case 'B', 'b':
				c = '+'
			case 'D', 'd':
				c = '-'
			default:
				c = '.'
			}
			i += 2
		}
		if c < '0' || c > '9' {
			if !haveSep {
				sep, haveSep = c, true
			} else if c != sep {
				return false
			}
			group++
			continue
		}
		if group < len(sizes) {
			sizes[group]++
		}
		digits = append(digits, c)
	}
	if len(digits) < 13 || len(digits) > 19 {
		return false
	}
	if digits[0] < '2' || digits[0] > '6' {
		return false
	}
	// Dots, pluses and underscores also join versions, floats and names, so
	// there the groups must be a card's own.
	if haveSep && sep != ' ' && sep != '-' && !isCardGrouping(sizes, group+1) {
		return false
	}
	return luhnValid(digits)
}

// isCardGrouping reports whether the digit groups are the ones printed on a
// card: 4-4-4-4 with an optional short rest, 4-6-5 or 4-6-4.
func isCardGrouping(sizes [5]int, groups int) bool {
	if sizes[0] != 4 {
		return false
	}
	switch groups {
	case 3:
		return sizes[1] == 6 && (sizes[2] == 5 || sizes[2] == 4)
	case 4:
		return sizes[1] == 4 && sizes[2] == 4 && sizes[3] == 4
	case 5:
		return sizes[1] == 4 && sizes[2] == 4 && sizes[3] == 4 && sizes[4] <= 3
	}
	return false
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// isDateTimeStamp reports whether candidate is exactly a real
// "YYYYMMDD-HHMMSS" calendar date and clock time (ut-docs#3999). The daily
// backup names its snapshots unitill-pos-20261009-075545.db; about one
// stamp in ten passes Luhn with a 2-series IIN, so the snapshot name in a
// problem message was redacted at random. No card scheme groups its
// digits 8-6, so exempting this exact dash-joined shape costs no card
// coverage; the same digits without the dash are still checked as a PAN.
// The year is pinned to 20xx (all the backup emits), which also keeps
// time.Parse — and its allocating error path — off every other 15-char
// span. layout mirrors the POS's internal/db backupTimeLayout.
func isDateTimeStamp(candidate string) bool {
	const layout = "20060102-150405"
	if len(candidate) != len(layout) || candidate[0] != '2' || candidate[1] != '0' {
		return false
	}
	_, err := time.Parse(layout, candidate)
	return err == nil
}

// luhnValid implements the standard Luhn checksum (mod 10, doubling every
// second digit counted from the rightmost).
func luhnValid(digits []byte) bool {
	sum := 0
	double := false
	for i := len(digits) - 1; i >= 0; i-- {
		d := int(digits[i] - '0')
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}

// looksLikeToken: a 32+ char run is a token when letters and digits
// alternate the way random hex/base64 does (≥ minClassSwitches switches
// between a letter and a digit) and it isn't just UUIDs with short labels
// ("till-<uuid>"). Readable identifiers — "ut-plugin-fiscal-de-tse2",
// "TestSomething123456" — cluster their digits and survive; a random
// 32-char hex or base64 string has ~10–15 switches.
func looksLikeToken(run string) bool {
	const minClassSwitches = 4
	if len(uuidRe.ReplaceAllString(run, "")) < 32 {
		return false
	}
	switches, prev := 0, byte(0)
	for i := 0; i < len(run); i++ {
		c := run[i]
		var class byte
		switch {
		case c >= '0' && c <= '9':
			class = 'd'
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			class = 'a'
		default:
			continue
		}
		if prev != 0 && class != prev {
			switches++
		}
		prev = class
	}
	return switches >= minClassSwitches
}

// redactingWriter redacts each Write (one log line per Write from both
// log.Logger and this package) before passing it on.
type redactingWriter struct {
	w interface{ Write([]byte) (int, error) }
}

func (r redactingWriter) Write(p []byte) (int, error) {
	if _, err := r.w.Write([]byte(Redact(string(p)))); err != nil {
		return 0, err
	}
	return len(p), nil
}
