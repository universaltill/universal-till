// Package allergens is the neutral allergen declaration of a catalogue
// record (an item, a variant, a modifier option) and the reference list per
// jurisdiction it is picked from (ut-docs#8365, ADR-0269 §9).
//
// This is food safety. A declaration has three states and they never
// collapse into each other:
//
//   - nil: NOT DECLARED. Nobody said anything. The default, and what every
//     lost, damaged, stale or conflicting value falls back to.
//   - Allergens empty: a person declared that it contains none of the list.
//   - Allergens set: a person declared what it contains.
//
// Allergens, MayContain and Dietary are one unit: stored, compared, synced
// and cleared together, so one part can never survive without the others.
// Nothing here ever means "allergen free".
//
// A leaf package: the lists are data (reference.json, byte-identical in
// ut-cloud), so a jurisdiction is added there and never in code.
package allergens

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

//go:embed reference.json
var referenceJSON []byte

// maxCodes bounds each list of a declaration.
const maxCodes = 40

var codeRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// List is one jurisdiction's reference list, in the order of its source.
type List struct {
	ID        string   `json:"-"`
	Source    string   `json:"source"`
	Allergens []string `json:"allergens"`
	// Verified is false when the country has no list of its own here and
	// the default one is offered instead.
	Verified bool `json:"-"`
}

var reference = func() (r struct {
	Lists           map[string]List     `json:"lists"`
	DefaultList     string              `json:"default_list"`
	Jurisdictions   map[string]string   `json:"jurisdictions"`
	Dietary         []string            `json:"dietary"`
	DietaryExcludes map[string][]string `json:"dietary_excludes"`
}) {
	if err := json.Unmarshal(referenceJSON, &r); err != nil {
		panic("allergens: reference.json: " + err.Error())
	}
	return r
}()

// ListFor returns the reference list of a country (ISO 3166-1 alpha-2).
func ListFor(country string) List {
	id, ok := reference.Jurisdictions[strings.ToUpper(strings.TrimSpace(country))]
	if !ok {
		id = reference.DefaultList
	}
	l := reference.Lists[id]
	l.ID, l.Verified = id, ok
	return l
}

// Dietary returns the dietary claims a record may carry.
func Dietary() []string { return slices.Clone(reference.Dietary) }

// Declaration is a made declaration; a nil *Declaration is "not declared".
// The lists are sorted, without repeats and never nil.
type Declaration struct {
	Allergens  []string `json:"allergens"`
	MayContain []string `json:"may_contain"`
	Dietary    []string `json:"dietary"`
}

// New checks and normalises a declaration. A code this build does not know
// is accepted when well formed (a newer peer may know it) and never dropped.
// A code in both lists is contained. A dietary claim the declared allergens
// contradict is refused.
func New(contains, mayContain, dietary []string) (*Declaration, error) {
	c, err := normalize(contains)
	if err != nil {
		return nil, err
	}
	m, err := normalize(mayContain)
	if err != nil {
		return nil, err
	}
	d, err := normalize(dietary)
	if err != nil {
		return nil, err
	}
	m = slices.DeleteFunc(m, func(s string) bool { return slices.Contains(c, s) })
	for _, claim := range d {
		if !slices.Contains(reference.Dietary, claim) {
			return nil, fmt.Errorf("unknown dietary claim %q", claim)
		}
		for _, x := range reference.DietaryExcludes[claim] {
			if slices.Contains(c, x) {
				return nil, fmt.Errorf("%w: %s and %s", ErrContradiction, claim, x)
			}
		}
	}
	return &Declaration{Allergens: c, MayContain: m, Dietary: d}, nil
}

// ErrContradiction: a dietary claim the declared allergens rule out.
var ErrContradiction = errors.New("the dietary claim contradicts a declared allergen")

func normalize(in []string) ([]string, error) {
	if len(in) > maxCodes {
		return nil, fmt.Errorf("at most %d codes", maxCodes)
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !codeRE.MatchString(s) {
			return nil, fmt.Errorf("invalid code %q", s)
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// Encode is the stored form: "" for not declared (stored as NULL).
func (d *Declaration) Encode() string {
	if d == nil {
		return ""
	}
	b, err := json.Marshal(d)
	if err != nil {
		return ""
	}
	return string(b)
}

// Parse reads the stored or received form. Anything but a complete, valid
// declaration is nil: not declared, never "none".
func Parse(raw string) *Declaration {
	var in *Declaration
	if raw == "" || json.Unmarshal([]byte(raw), &in) != nil || in == nil ||
		in.Allergens == nil || in.MayContain == nil || in.Dietary == nil {
		return nil
	}
	d, err := New(in.Allergens, in.MayContain, in.Dietary)
	if err != nil {
		return nil
	}
	return d
}

// Equal compares two declarations; not declared equals only not declared.
func (d *Declaration) Equal(o *Declaration) bool { return d.Encode() == o.Encode() }

// Resolve decides an edit: seen is the declaration the editing person saw,
// next the one they want, cur the stored one. If cur changed since, the two
// edits are not merged and neither wins: the result is not declared and
// conflict is true, so a person declares again. A replay is no conflict.
func Resolve(cur, seen, next *Declaration) (result *Declaration, conflict bool) {
	if cur.Equal(seen) || cur.Equal(next) {
		return next, false
	}
	return nil, true
}
