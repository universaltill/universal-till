package logging

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Email addresses, phone numbers and IBANs, found by their shape (ut-docs#8773).
// What a shape cannot tell, the report build knows from the shop's records.

// Marks of the contact rules.
const (
	MaskedEmail = "[email]"
	MaskedPhone = "[phone]"
	maskedIBAN  = "[iban]"
)

var (
	emailRe = regexp.MustCompile(`(?:"[^"@\r\n]{1,64}"|[\p{L}\p{N}_+][\p{L}\p{M}\p{N}._%+'\-]*)@[\p{L}\p{M}\p{N}\-]+(?:\.[\p{L}\p{M}\p{N}\-]+)*\.\p{L}[\p{L}\p{M}\p{N}\-]+`)
	ibanRe  = regexp.MustCompile(`(?i)\b[A-Z]{2}\d{2}(?:[ \-]?[A-Z0-9]{4}){2,7}(?:[ \-]?[A-Z0-9]{1,3})?\b`)

	// A phone number: digits with at most three signs between two of them.
	phoneRe = regexp.MustCompile(`\+?\(?\d(?:[ ()./+\-]{0,3}\d){6,24}`)
	// What stands before a number says what it is.
	phoneKeyRe   = regexp.MustCompile(`(?i)(?:phone|telefon|\btel|mobile|mobil|msisdn|whatsapp|\bfax|\bsms(?: to)?)(?:[_ ]?(?:number|no|nr|e164))?["'\\\]]*(?:\s*[:=]\s*|\s+)["'\\]*$`)
	barcodeKeyRe = regexp.MustCompile(`(?i)(?:barcode|\bean|\bupc|gtin|\bsku|\bplu|scan(?:ned)?)[^\d]{0,16}$`)
	// The number of a record, when it directly follows and is written in one piece.
	recordKeyRe = regexp.MustCompile(`(?i)\b(?:order|receipt|table|item)s?(?:[_ ]?(?:number|no|nr|id)\.?)?["'\\\]]*[ :=#]{1,3}["'\\]*$`)
	// 03-04-2019, 01.02.2026, 05/06/2026: a day, not an area code.
	dayRe = regexp.MustCompile(`^0\d[-./ ]\d{2}[-./ ]\d{4}(?:\D|$)`)
)

func maskContacts(line string) string {
	v := ReadPlain(line)
	var hits []Hit
	if strings.Contains(v.Text, "@") {
		for _, m := range emailRe.FindAllStringIndex(v.Text, -1) {
			hits = append(hits, Hit{m[0], m[1], MaskedEmail})
		}
	}
	// An id in the full UUID form can pass for an IBAN (about 1 in 200 does):
	// look with the ids blanked out, so that an IBAN beside one is still found.
	noIDs := uuidRe.ReplaceAllStringFunc(v.Text, func(id string) string { return strings.Repeat(" ", len(id)) })
	for _, m := range ibanRe.FindAllStringIndex(noIDs, -1) {
		if end := ibanEnd(noIDs[m[0]:m[1]]); end > 0 {
			hits = append(hits, Hit{m[0], m[0] + end, maskedIBAN})
		}
	}
	uuids := uuidRe.FindAllStringIndex(v.Text, -1)
	for at := 0; at < len(v.Text); {
		m := phoneRe.FindStringIndex(v.Text[at:])
		if m == nil {
			break
		}
		from, to := at+m[0], at+m[1]
		next, inUUID := nextNumber(v.Text, from), false
		for _, u := range uuids {
			if from < u[1] && u[0] < to {
				next, inUUID = max(next, u[1]), from >= u[0]
				to = max(from, min(to, u[0]))
				break
			}
		}
		// Cut back to where a UUID starts, only a bracket or a plus can be left.
		if !inUUID && strings.ContainsAny(v.Text[from:to], "0123456789") {
			if end := phoneEnd(v.Text, from, to); end > 0 {
				hits = append(hits, Hit{from, end, MaskedPhone})
				next = end
			}
		}
		at = next
	}
	return v.Replace(line, hits)
}

// nextNumber is where the search goes on after the number at from was none:
// at its next group of digits.
func nextNumber(text string, from int) int {
	i := from
	for i < len(text) && !isDigitByte(text[i]) {
		i++
	}
	for i < len(text) && isDigitByte(text[i]) {
		i++
	}
	for i < len(text) && !isDigitByte(text[i]) && text[i] != '+' && text[i] != '(' {
		i++
	}
	return i
}

func isDigitByte(c byte) bool { return c >= '0' && c <= '9' }

// phoneEnd returns where the phone number that starts at from ends, 0 when
// there is none. text[from:to] is digits and the signs between them; what
// follows the number in it (a count, an hour) is left out where it can be told.
func phoneEnd(text string, from, to int) int {
	before := text[max(0, from-32):from]
	// The key patterns are slow, and this runs at every group of digits: look
	// for a key only where one can end, and behind letters.
	letters := strings.ContainsFunc(before, unicode.IsLetter)
	r, _ := utf8.DecodeLastRuneInString(before)
	named := letters && (unicode.IsSpace(r) || strings.ContainsRune(`:="'\`, r)) && phoneKeyRe.MatchString(before)
	if before != "" && !named {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_.-/+", r) {
			return 0 // the middle of a longer word or number
		}
		if r == ':' && len(before) > 1 && isDigitByte(before[len(before)-2]) {
			return 0 // the minutes of a time
		}
	}
	if !named && !canStartPhone(text[from:to]) || letters && !named && barcodeKeyRe.MatchString(before) {
		return 0
	}
	// A number written in one piece ends there: what follows is a status code
	// or a count. After a spaced one that cannot be told; then all of it goes.
	first := from
	for first < to && !isDigitByte(text[first]) {
		first++
	}
	one := first
	for one < to && isDigitByte(text[one]) {
		one++
	}
	if letters && !named && one == to && first == from && recordKeyRe.MatchString(before) {
		return 0
	}
	if one-first >= 10 && one < to && text[one] == ' ' && isPhone(text[from:one], named) {
		return one
	}
	for end := to; end > from; {
		// End at a whole group of digits only.
		for end > from && !isDigitByte(text[end-1]) {
			end--
		}
		if end == from {
			return 0
		}
		r, _ := utf8.DecodeRuneInString(text[end:])
		whole := end == len(text) || !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
		if whole && isPhone(text[from:end], named) {
			return end
		}
		for end > from && isDigitByte(text[end-1]) {
			end--
		}
	}
	return 0
}

// canStartPhone: without a key only a number that starts with a plus sign or
// with a 0 that has more digits written to it can be a phone number (isPhone).
func canStartPhone(s string) bool {
	if strings.HasPrefix(s, "+") {
		return true
	}
	s = strings.TrimLeft(s, "(")
	return len(s) > 1 && s[0] == '0' && s[1] != ' '
}

// isPhone judges a number from its first to its last digit.
func isPhone(s string, named bool) bool {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
	n := len(digits)
	if named {
		return n >= 7 && n <= 17
	}
	if dayRe.MatchString(s) {
		return false
	}
	bare := strings.TrimLeft(s, "+(")
	signs := strings.ContainsAny(bare, " ()./+-")
	switch {
	case s[0] == '+' && digits[0] != '0':
		return n <= 16 && (n >= 10 || n >= 8 && signs)
	case strings.HasPrefix(digits, "00"):
		// The prefix stands alone: "0044 ...", "00 44 ...".
		return n >= 10 && n <= 17 && digits[2] != '0' && !strings.HasPrefix(bare, "0 ")
	case digits[0] == '0':
		if len(bare) > 1 && bare[1] == ' ' || n > 15 {
			return false
		}
		return n >= 10 || n == 9 && strings.ContainsAny(s, "/(")
	}
	return false
}

// ibanEnd returns the length of the valid IBAN s starts with, 0 for none:
// words after it can look like more groups.
func ibanEnd(s string) int {
	for end := len(s); end > 0; {
		if validIBAN(strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(s[:end]))) {
			return end
		}
		end = strings.LastIndexAny(s[:end], " -")
	}
	return 0
}

// validIBAN checks the ISO 13616 check digits, so that a code that only looks
// like one stays.
func validIBAN(s string) bool {
	if len(s) < 15 || len(s) > 34 {
		return false
	}
	s = s[4:] + s[:4]
	rest := 0
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			rest = (rest*10 + int(c-'0')) % 97
		case c >= 'A' && c <= 'Z':
			rest = (rest*100 + int(c-'A'+10)) % 97
		default:
			return false
		}
	}
	return rest == 1
}

// PhoneNumbers are phone numbers the shop has stored, as the digits to look
// for: with the country code, without it, and without the leading 0.
type PhoneNumbers map[string]bool

const (
	minStoredPhone = 7
	maxStoredPhone = 15
)

// Add takes one stored value; it can hold several numbers.
func (p PhoneNumbers) Add(stored string) {
	text := ReadPlain(stored).Text
	p.addOne(text)
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == '/' || r == ',' || r == ';' || unicode.IsLetter(r) }) {
		p.addOne(part)
	}
}

func (p PhoneNumbers) addOne(s string) {
	s = strings.TrimSpace(s)
	international := strings.HasPrefix(s, "+")
	s = strings.ReplaceAll(s, "(0)", "")
	d := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
	international = international || strings.HasPrefix(d, "00")
	d = strings.TrimLeft(d, "0")
	put := func(d string) {
		if len(d) >= minStoredPhone && len(d) <= maxStoredPhone {
			p[d] = true
		}
	}
	put(d)
	if international {
		// A country code has one to three digits; a line can leave it out.
		for cc := 1; cc <= 3 && len(d)-cc >= 9; cc++ {
			put(strings.TrimLeft(d[cc:], "0"))
		}
	}
}

// storedPhoneRe: digits with any signs a person writes between them.
var storedPhoneRe = regexp.MustCompile(`\+?\(?\d(?:[ ()./+\-]{0,3}\d)*`)

// Mask replaces every stored number in line, however it is written there.
func (p PhoneNumbers) Mask(line string) string {
	if len(p) == 0 {
		return line
	}
	v := ReadPlain(line)
	var hits []Hit
	for _, m := range storedPhoneRe.FindAllStringIndex(v.Text, -1) {
		var pos []int // where in the text each digit stands
		var digits []byte
		for i := m[0]; i < m[1]; i++ {
			if isDigitByte(v.Text[i]) {
				pos, digits = append(pos, i), append(digits, v.Text[i])
			}
		}
		for i := 0; i+minStoredPhone <= len(digits); i++ {
			// A number starts with a group of digits, or behind the 0 or the
			// country code that is written together with it.
			start := i
			for start > 0 && pos[start-1] == pos[start]-1 {
				start--
			}
			if lead := string(digits[start:i]); i > start && lead[0] != '0' && (pos[start] == m[0] || v.Text[pos[start]-1] != '+') || i-start > 5 {
				continue
			}
			for n := min(maxStoredPhone, len(digits)-i); n >= minStoredPhone; n-- {
				end := i + n
				if end < len(digits) && pos[end] == pos[end-1]+1 || !p[string(digits[i:end])] {
					continue
				}
				from := pos[start]
				for from > m[0] && (v.Text[from-1] == '+' || v.Text[from-1] == '(') {
					from--
				}
				hits = append(hits, Hit{from, pos[end-1] + 1, MaskedPhone})
				i = end - 1
				break
			}
		}
	}
	return v.Replace(line, hits)
}

func sortHits(h []Hit) { sort.Slice(h, func(i, j int) bool { return h[i].From < h[j].From }) }
