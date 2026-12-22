package reportspec

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"sort"
)

// CatalogueVersion is the version of the report catalogue a saved spec was
// validated against (ADR-0175 section 13.8, ut-docs#5308). It is stored with
// each saved template so a later catalogue change can tell old specs apart.
//
// Version 2 (ut-docs#7947): sales_items gained sales_minor. Every addition
// carries Since, and testdata/catalogue_vN.json freezes each version.
const CatalogueVersion = 2

// DecodeSpec decodes the JSON of one Spec strictly: it refuses more than
// MaxSpecJSONBytes before decoding anything, unknown keys, and trailing data.
// It does not validate against the catalogue; callers run Template.Validate.
// The refusals are fixed text (ErrInvalidSpec), never a value.
func DecodeSpec(raw []byte) (Spec, error) {
	if len(raw) > MaxSpecJSONBytes {
		return Spec{}, bad("spec: must be at most %d bytes", MaxSpecJSONBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var s Spec
	if err := dec.Decode(&s); err != nil {
		return Spec{}, bad("spec: not a valid report specification")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Spec{}, bad("spec: trailing data")
	}
	return s, nil
}

// Canonical is the one stored and displayed encoding of a Spec: compact,
// struct field order, HTML characters not escaped. DecodeSpec(Canonical(s))
// round-trips.
func Canonical(s Spec) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// CheckCanonicalSize refuses a Spec whose Canonical encoding (the one stored,
// and the one DecodeSpec re-reads at confirm) is over MaxSpecJSONBytes, with
// the same text as DecodeSpec's input cap.
func CheckCanonicalSize(s Spec) error {
	c, err := Canonical(s)
	if err != nil {
		return err
	}
	if len(c) > MaxSpecJSONBytes {
		return bad("spec: must be at most %d bytes", MaxSpecJSONBytes)
	}
	return nil
}

// Parts are the plain values a proposal's diff shows for a spec, derived by
// core from the validated Spec (never echoed from the model's input).
type Parts struct {
	Dataset      string
	Measures     []string
	GroupBy      []string
	Filters      []string // "dim=value", one per value
	Window       string   // the preset; "" for a dataset without a date window
	Chart        string
	NeedsClasses []string // sorted
}

// DerivedParts computes the Parts of a spec. The slices are never nil.
func DerivedParts(s Spec) (Parts, error) {
	need, err := s.RequiredClasses()
	if err != nil {
		return Parts{}, err
	}
	p := Parts{Dataset: s.Dataset, Measures: append([]string{}, s.Measures...), GroupBy: append([]string{}, s.GroupBy...),
		Filters: []string{}, Window: s.Window.Preset, Chart: s.Chart, NeedsClasses: []string{}}
	for _, f := range s.Filters {
		for _, v := range f.Values {
			p.Filters = append(p.Filters, f.Dim+"="+v)
		}
	}
	for _, c := range need.Sorted() {
		p.NeedsClasses = append(p.NeedsClasses, string(c))
	}
	sort.Strings(p.NeedsClasses)
	return p, nil
}
