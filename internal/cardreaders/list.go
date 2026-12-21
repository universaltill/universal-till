package cardreaders

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/universaltill/universal-till/internal/data"
)

// Listed is one reader from a `.readers` op:"list" answer: identity, a
// display-only label (never identity, contract) and its state.
type Listed struct {
	Ref   string
	Label string // cleaned, <= data.MaxCardReaderNameLen runes; "" = none
	State State
}

// ParseListAnswerTrunc reads a `.readers` op:"list" answer (ut-docs#8204, ADR-0260
// §5). Only reader_id, label and state are read. A row whose reader_id is not
// a string or fails data.ValidCardReaderRef is dropped (core does not filter
// by provider id format: that is the plugin's job); a duplicate keeps the
// first; at most MaxRefsPerCall rows in answer order. Oversize, empty, null
// or malformed input, or `readers` not an array, give nil. Never panics.
//
// truncated is true when more than
// MaxRefsPerCall valid, distinct rows existed (the list is then partial and
// must never drive an "exactly one online reader" decision).
func ParseListAnswerTrunc(raw json.RawMessage) (out []Listed, truncated bool) {
	if len(raw) == 0 || len(raw) > MaxAnswerBytes {
		return nil, false
	}
	var body struct {
		Readers []json.RawMessage `json:"readers"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return nil, false
	}
	seen := map[string]bool{}
	for _, rr := range body.Readers {
		var m map[string]any
		if json.Unmarshal(rr, &m) != nil {
			continue
		}
		ref, ok := m["reader_id"].(string)
		if !ok || !data.ValidCardReaderRef(ref) || seen[ref] {
			continue
		}
		if len(out) == MaxRefsPerCall {
			return out, true
		}
		seen[ref] = true
		l := Listed{Ref: ref, State: Unknown}
		if s, ok := m["label"].(string); ok {
			l.Label = cleanLabel(s)
		}
		if s, ok := m["state"].(string); ok {
			switch State(s) {
			case Ready, Busy, Offline, NeedsSetup, Unknown:
				l.State = State(s)
			}
		}
		out = append(out, l)
	}
	return out, false
}

// cleanLabel makes a plugin label safe as a display name: control, format (Cf, which
// includes bidi controls and zero-width runes) and line/paragraph separator
// (Zl, Zp) runes are dropped, then it is trimmed and cut to
// data.MaxCardReaderNameLen runes (never splitting a rune). The result always
// passes the repository's name rule.
func cleanLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if rs := []rune(s); len(rs) > data.MaxCardReaderNameLen {
		s = string(rs[:data.MaxCardReaderNameLen])
	}
	return strings.TrimSpace(s)
}
