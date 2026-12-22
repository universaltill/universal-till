package reportspec

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

//go:embed builtin.json
var builtinJSON []byte

// Template is a named Spec. Built-in templates are data (builtin.json); an
// authored template (a later slice) has the same shape.
type Template struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	// Print: how it may be printed ("receipt", "a4"); none = not printable.
	Print []string `json:"print,omitempty"`
	Spec  Spec     `json:"spec"`
}

// Validate checks the template header and its Spec.
func (t Template) Validate() error {
	if !ValidID(t.ID) {
		return bad("id: lower-case letters, digits and _, at most %d", MaxIDRunes)
	}
	if n := utf8.RuneCountInString(t.Title); n < 1 || n > MaxTitleRunes {
		return bad("title: 1 to %d characters", MaxTitleRunes)
	}
	if utf8.RuneCountInString(t.Description) > MaxDescRunes {
		return bad("description: at most %d characters", MaxDescRunes)
	}
	if err := t.Spec.Validate(); err != nil {
		return err
	}
	return ValidPrint(t.Print, t.Spec)
}

// Builtin returns the validated built-in templates in file order.
func Builtin() []Template { return builtin }

// BuiltinFor returns the built-ins a caller holding have may see: a built-in
// that needs a class the caller lacks (staff, an owner-only class on the
// cloud, ADR-0249 §4 as amended by ADR-0280) is left out.
func BuiltinFor(have ClassSet) []Template {
	out := make([]Template, 0, len(builtin))
	for _, t := range builtin {
		need, err := t.Spec.RequiredClasses()
		if err != nil {
			continue
		}
		ok := true
		for _, c := range need.Sorted() {
			ok = ok && have.Has(c)
		}
		if ok {
			out = append(out, t)
		}
	}
	return out
}

// BuiltinByID returns the built-in template or false.
func BuiltinByID(id string) (Template, bool) {
	for _, t := range builtin {
		if t.ID == id {
			return t, true
		}
	}
	return Template{}, false
}

var builtin = mustLoad(builtinJSON)

func mustLoad(b []byte) []Template {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var ts []Template
	if err := dec.Decode(&ts); err != nil {
		panic(fmt.Errorf("report: builtin.json: %w", err))
	}
	seen := map[string]bool{}
	for _, t := range ts {
		if seen[t.ID] {
			panic("report: duplicate built-in template " + t.ID)
		}
		seen[t.ID] = true
		if err := t.Validate(); err != nil {
			panic(fmt.Errorf("report: built-in %s: %w", t.ID, err))
		}
	}
	return ts
}
