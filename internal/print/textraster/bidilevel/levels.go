// Package bidilevel returns the Unicode bidirectional embedding level of every
// character of one line (UAX #9). core.go and bracket.go are golang.org/x/text's
// bidi core (BSD-3-Clause, see LICENSE); the character tables still come from
// the x/text dependency. ADR-0294.
package bidilevel

import "golang.org/x/text/unicode/bidi"

// Class is the bidirectional character type the copied core works on. It is a
// defined type, not an alias: the copied files declare methods on it.
type Class uint

// The values core.go and bracket.go name.
const (
	L   = Class(bidi.L)
	R   = Class(bidi.R)
	EN  = Class(bidi.EN)
	ES  = Class(bidi.ES)
	ET  = Class(bidi.ET)
	AN  = Class(bidi.AN)
	CS  = Class(bidi.CS)
	B   = Class(bidi.B)
	S   = Class(bidi.S)
	WS  = Class(bidi.WS)
	ON  = Class(bidi.ON)
	BN  = Class(bidi.BN)
	NSM = Class(bidi.NSM)
	AL  = Class(bidi.AL)
	LRO = Class(bidi.LRO)
	RLO = Class(bidi.RLO)
	LRE = Class(bidi.LRE)
	RLE = Class(bidi.RLE)
	PDF = Class(bidi.PDF)
	LRI = Class(bidi.LRI)
	RLI = Class(bidi.RLI)
	FSI = Class(bidi.FSI)
	PDI = Class(bidi.PDI)

	unknownClass = ^Class(0)
)

// Base directions for Resolve.
const (
	Auto        int8 = -1 // first strong character (rules P2, P3)
	LeftToRight int8 = 0
	RightToLeft int8 = 1
)

// Paragraph is one resolved paragraph. UAX #9 resolves the levels over the
// whole paragraph and only rule L1 looks at where its lines end, so a wrapped
// paragraph is resolved once and asked for its levels with the break points.
type Paragraph struct {
	p *paragraph
	n int
}

// Resolve resolves line with the given base direction. line must be a single
// paragraph (no paragraph separator except at its end).
func Resolve(line []rune, base int8) (*Paragraph, error) {
	if len(line) == 0 {
		return &Paragraph{}, nil
	}
	types, pairTypes, pairValues := prepare(line)
	p, err := newParagraph(types, pairTypes, pairValues, level(base))
	if err != nil {
		return nil, err
	}
	return &Paragraph{p: p, n: len(line)}, nil
}

// Levels returns one embedding level per rune, for lines ending at breaks
// (ascending rune indexes; the last is the paragraph length, and is what nil
// means). An even level reads left to right, an odd one right to left.
func (p *Paragraph) Levels(breaks []int) []int8 {
	if p.n == 0 {
		return nil
	}
	if len(breaks) == 0 {
		breaks = []int{p.n}
	}
	lv := p.p.getLevels(breaks)
	out := make([]int8, len(lv))
	for i, l := range lv {
		out[i] = int8(l)
	}
	return out
}

func prepare(line []rune) (types []Class, pairTypes []bracketType, pairValues []rune) {
	for _, r := range line {
		// Canonical equivalents for bracket pairing (rule BD16).
		switch r {
		case 0x2329:
			r = 0x3008
		case 0x232A:
			r = 0x3009
		}
		p, _ := bidi.LookupRune(r)
		types = append(types, Class(p.Class()))
		switch {
		case p.IsOpeningBracket():
			pairTypes, pairValues = append(pairTypes, bpOpen), append(pairValues, r)
		case p.IsBracket():
			// A closing bracket is matched by its opening partner (x/text's
			// own prepareInput passes the closing rune itself and misses
			// pairs).
			open := []rune(bidi.ReverseString(string(r)))[0]
			pairTypes, pairValues = append(pairTypes, bpClose), append(pairValues, open)
		default:
			pairTypes, pairValues = append(pairTypes, bpNone), append(pairValues, 0)
		}
	}
	return types, pairTypes, pairValues
}
