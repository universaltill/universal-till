package catalogrules

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Item tags (ADR-0245, ut-docs#7870): an item keeps its one category and
// carries a set of free-text labels besides. The till, the cloud importer
// and every plugin-facing reader use the rules below, so the numbers and
// the spelling rule are the same on every side.
const (
	// MaxTagsPerItem is how many tags one item may carry.
	MaxTagsPerItem = 20
	// MaxTagRunes is the longest tag, in runes, after normalising.
	MaxTagRunes = 40
	// MaxTagsPerShop is how many different tags (by key) one shop may hold.
	MaxTagsPerShop = 500
	// TagSeparator joins and splits tags in one CSV cell. A tag never holds
	// it (ErrTagBadChar), so a cell always splits back into the same tags.
	TagSeparator = "|"
	// tagReservedPrefix marks the sales-channel adapters' identity tags
	// ("ut:<uuid>" on a Shopify product). No item tag may start with it, in
	// any letter case, so an owner cannot forge or collide with one.
	tagReservedPrefix = "ut:"
)

// The refusals of NormalizeTagLabel and NormalizeTagSet. Callers word them
// for their own surface (a screen message, a CSV row issue, an API code).
var (
	ErrTagEmpty    = errors.New("tag is empty")
	ErrTagTooLong  = errors.New("tag is longer than 40 characters")
	ErrTagBadChar  = errors.New("tag contains a comma, a vertical bar, a line break, or a control or invisible formatting character")
	ErrTagReserved = errors.New(`tag starts with the reserved prefix "ut:"`)
	ErrTagsTooMany = errors.New("an item can have at most 20 tags")
)

// NormalizeTagLabel returns a tag as it is stored and shown: NFC, trimmed,
// every run of white space collapsed to one space. It refuses an empty
// label, one over MaxTagRunes, invalid UTF-8, a control or invisible format
// character (ZWNJ and ZWJ excepted: Persian spelling and emoji sequences
// need them), the CSV separators "," and "|", and the reserved "ut:" prefix.
func NormalizeTagLabel(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", ErrTagBadChar
	}
	// Line breaks and tabs are white space to strings.Fields; refuse them
	// before the collapse instead of quietly joining two lines.
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			(unicode.Is(unicode.Cf, r) && r != '\u200c' && r != '\u200d') {
			return "", ErrTagBadChar
		}
	}
	s = strings.Join(strings.Fields(norm.NFC.String(s)), " ")
	if s == "" {
		return "", ErrTagEmpty
	}
	if strings.ContainsAny(s, ",|") {
		return "", ErrTagBadChar
	}
	if len(s) >= len(tagReservedPrefix) && strings.EqualFold(s[:len(tagReservedPrefix)], tagReservedPrefix) {
		return "", ErrTagReserved
	}
	if utf8.RuneCountInString(s) > MaxTagRunes {
		return "", ErrTagTooLong
	}
	return s, nil
}

// TagKey is the identity of a tag: the Unicode default case fold of its
// normalised label, so "Kinder", "KINDER" and "kinder" are one tag. The
// fold is locale-independent on purpose: a shop's tags must compare the
// same on a till, in the cloud and in a plugin whatever language each runs
// in, so the Turkish dotless i is not folded onto "i". label is expected to
// have passed NormalizeTagLabel; a label that has not gets the same fold.
func TagKey(label string) string {
	return norm.NFC.String(cases.Fold().String(label))
}

// TagIssue is one label NormalizeTagSet left out, and why.
type TagIssue struct {
	Label string
	Err   error
}

// NormalizeTagSet normalises labels into a set: each through
// NormalizeTagLabel, repeats (by TagKey) dropped keeping the first
// spelling, order kept, at most MaxTagsPerItem. A refused label and every
// label past the limit is reported in issues and left out; the rest still
// come back, so one bad tag never costs a whole row. The result is never
// nil.
func NormalizeTagSet(labels []string) (out []string, issues []TagIssue) {
	out = make([]string, 0, len(labels))
	seen := make(map[string]bool, len(labels))
	for _, raw := range labels {
		label, err := NormalizeTagLabel(raw)
		if err != nil {
			issues = append(issues, TagIssue{Label: raw, Err: err})
			continue
		}
		key := TagKey(label)
		if seen[key] {
			continue
		}
		if len(out) >= MaxTagsPerItem {
			issues = append(issues, TagIssue{Label: label, Err: ErrTagsTooMany})
			continue
		}
		seen[key] = true
		out = append(out, label)
	}
	return out, issues
}

// MergeTagSets is the three-way set merge every catalogue sync path uses
// for tags (ADR-0245 decision 5). base is the set both sides last agreed
// on, incoming the writer's set now, mine the set held here. The writer's
// changes since base are applied onto mine:
//
//	result = (mine - (base - incoming)) + (incoming - base)
//
// compared by TagKey. A set has no "both changed" conflict, and it needs no
// clock. A tag one side added and the other removed stays (the add wins),
// which also follows from the formula. mine's order and spellings are kept;
// the writer's new tags follow in the writer's order. The result is never
// nil and is not bounded here: the caller applies its own limit.
func MergeTagSets(base, incoming, mine []string) []string {
	keys := func(list []string) map[string]bool {
		m := make(map[string]bool, len(list))
		for _, l := range list {
			m[TagKey(l)] = true
		}
		return m
	}
	inBase, inIncoming := keys(base), keys(incoming)
	out := make([]string, 0, len(mine)+len(incoming))
	have := map[string]bool{}
	for _, l := range mine {
		k := TagKey(l)
		if have[k] || (inBase[k] && !inIncoming[k]) {
			continue // a repeat, or removed by the writer
		}
		have[k] = true
		out = append(out, l)
	}
	for _, l := range incoming {
		k := TagKey(l)
		if have[k] || inBase[k] {
			continue // already here, or known before and removed here
		}
		have[k] = true
		out = append(out, l)
	}
	return out
}

// SameTagSet reports whether a and b hold the same tags by TagKey, in any
// order and any spelling.
func SameTagSet(a, b []string) bool {
	ka := map[string]bool{}
	for _, l := range a {
		ka[TagKey(l)] = true
	}
	kb := map[string]bool{}
	for _, l := range b {
		k := TagKey(l)
		if !ka[k] {
			return false
		}
		kb[k] = true
	}
	return len(ka) == len(kb)
}

// TagLabelForDisplay makes a REFUSED label safe to show in a message (a row
// issue, a warning): trimmed, at most MaxTagRunes runes (then "..."), and
// every control or invisible format character, the very thing some labels
// are refused for, replaced by "?". So a message never carries a line
// break or a bidi override onto an operator's screen.
func TagLabelForDisplay(label string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.ToValidUTF8(strings.TrimSpace(label), "?") {
		if n == MaxTagRunes {
			b.WriteString("...")
			break
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			r = '?'
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}
