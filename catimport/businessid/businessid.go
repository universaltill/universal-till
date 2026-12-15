// Package businessid validates a shop's business profile (legal form, legal
// name, VAT and company numbers) against a data-driven rule table
// (ADR-0240 D4/D5, ut-docs#7794). It is pure: stdlib plus catalogrules, no
// database, no network, no internal/ import. Validation is offline and
// deterministic; it checks format and check digits only and never says a
// registry confirmed a number (ADR-0240 D6). The same package serves the till
// and ut-cloud through the pinned catimport tag.
package businessid

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/universaltill/universal-till/catimport/catalogrules"
)

// FieldError codes.
const (
	CodeFormat            = "format"
	CodeChecksum          = "checksum"
	CodeAllZero           = "all_zero"
	CodeUnknownType       = "unknown_type"
	CodeUnknownKind       = "unknown_kind"
	CodeUnknownScheme     = "unknown_scheme"
	CodeNotAllowedForType = "not_allowed_for_type"
	CodeTooLong           = "too_long"
	CodeInvalidChars      = "invalid_characters"
)

// Places of registration returned by PlaceOfRegistration.
const (
	PlaceEnglandWales    = "england_and_wales"
	PlaceScotland        = "scotland"
	PlaceNorthernIreland = "northern_ireland"
)

// Limits (ADR-0240 D3).
const (
	MaxLegalName  = 160
	MaxIdentifier = 32
)

// Profile is the validated part of the business profile. The registered
// office is not checked here (it is the ShopProfile address shape).
type Profile struct {
	BusinessType  string            `json:"business_type"`
	LegalName     string            `json:"legal_name"`
	Identifiers   map[string]string `json:"identifiers,omitempty"`
	VATRegistered bool              `json:"vat_registered"`
	VATScheme     string            `json:"vat_scheme"`
}

// FieldError names the field (an identifier kind for identifiers) and a Code.
type FieldError struct {
	Field string `json:"field"`
	Code  string `json:"code"`
}

// RuleSet is the parsed rules.json.
type RuleSet struct {
	Version   string             `json:"version"`
	Default   Country            `json:"default"`
	Countries map[string]Country `json:"countries"`
}

// Country is one country row.
type Country struct {
	BusinessTypes []BusinessType        `json:"business_types"`
	Identifiers   map[string]Identifier `json:"identifiers"`
	VATSchemes    []string              `json:"vat_schemes,omitempty"`
	Disclosures   map[string][]string   `json:"disclosures,omitempty"`
}

// BusinessType is one legal form of a country row.
type BusinessType struct {
	ID               string   `json:"id"`
	LabelKey         string   `json:"label_key"`
	Required         []string `json:"required"`
	RequiredIfVAT    []string `json:"required_if_vat,omitempty"`
	AllowedIDs       []string `json:"allowed_ids"`
	RegisteredOffice string   `json:"registered_office"`
}

// Identifier is one identifier kind of a country row.
type Identifier struct {
	LabelKey        string            `json:"label_key"`
	Normalise       Normalise         `json:"normalise"`
	Forms           []Form            `json:"forms,omitempty"`
	PlaceByPrefix   map[string]string `json:"place_by_prefix,omitempty"`
	NoPlacePrefixes []string          `json:"no_place_prefixes,omitempty"`
	Source          string            `json:"source,omitempty"`
	Print           []string          `json:"print,omitempty"`
	FreeText        bool              `json:"free_text,omitempty"`
	Max             int               `json:"max,omitempty"`
}

// Normalise is the normaliser of an identifier kind.
type Normalise struct {
	Upper               bool   `json:"upper,omitempty"`
	Strip               string `json:"strip,omitempty"`
	DefaultPrefix       string `json:"default_prefix,omitempty"`
	PadDigitsTo         int    `json:"pad_digits_to,omitempty"`
	PadPrefixedDigitsTo int    `json:"pad_prefixed_digits_to,omitempty"`
}

// Form is one accepted shape: a regex, a named check, and the group holding
// the digits to check.
type Form struct {
	Pattern    string `json:"pattern"`
	Check      string `json:"check"`
	CheckGroup int    `json:"check_group,omitempty"`
}

//go:embed rules.json
var rulesJSON []byte

type compiledIdentifier struct {
	Identifier
	res []*regexp.Regexp
}

type compiledCountry struct {
	Country
	ids map[string]compiledIdentifier
}

var (
	loaded   RuleSet
	table    = map[string]compiledCountry{}
	defRow   compiledCountry
	prefixRe = regexp.MustCompile(`^([A-Z][A-Z0-9])([0-9]+)$`)
)

func compile(c Country) compiledCountry {
	cc := compiledCountry{Country: c, ids: map[string]compiledIdentifier{}}
	for kind, id := range c.Identifiers {
		ci := compiledIdentifier{Identifier: id}
		for _, f := range id.Forms {
			ci.res = append(ci.res, regexp.MustCompile(f.Pattern))
		}
		cc.ids[kind] = ci
	}
	return cc
}

func init() {
	if err := json.Unmarshal(rulesJSON, &loaded); err != nil {
		panic("businessid: rules.json: " + err.Error())
	}
	defRow = compile(loaded.Default)
	for iso, c := range loaded.Countries {
		table[iso] = compile(c)
	}
}

// Rules returns a copy of the rule table; callers may modify it freely.
func Rules() RuleSet {
	var r RuleSet
	if err := json.Unmarshal(rulesJSON, &r); err != nil {
		panic("businessid: rules.json: " + err.Error())
	}
	return r
}

func row(country string) compiledCountry {
	if c, ok := table[strings.ToUpper(strings.TrimSpace(country))]; ok {
		return c
	}
	return defRow
}

func findType(c compiledCountry, id string) (BusinessType, bool) {
	for _, bt := range c.BusinessTypes {
		if bt.ID == id {
			return bt, true
		}
	}
	return BusinessType{}, false
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// badRune: control, invisible format (incl. every bidi control) and line
// separators. Identifiers allow none of them.
func badRune(r rune) bool {
	return unicode.IsControl(r) || r == ' ' || r == ' ' || unicode.Is(unicode.Cf, r)
}

func hasBad(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	return strings.IndexFunc(s, badRune) >= 0
}

func normalise(n Normalise, v string) string {
	if n.Upper {
		v = strings.ToUpper(v)
	}
	if n.Strip != "" {
		v = strings.Map(func(r rune) rune {
			if strings.ContainsRune(n.Strip, r) {
				return -1
			}
			return r
		}, v)
	}
	if n.DefaultPrefix != "" && v != "" && v[0] >= '0' && v[0] <= '9' {
		v = n.DefaultPrefix + v
	}
	if n.PadDigitsTo > 0 && v != "" && len(v) < n.PadDigitsTo && strings.Trim(v, "0123456789") == "" {
		v = strings.Repeat("0", n.PadDigitsTo-len(v)) + v
	}
	if n.PadPrefixedDigitsTo > 0 {
		if m := prefixRe.FindStringSubmatch(v); m != nil && len(m[2]) < n.PadPrefixedDigitsTo {
			v = m[1] + strings.Repeat("0", n.PadPrefixedDigitsTo-len(m[2])) + m[2]
		}
	}
	return v
}

// checkIdentifier returns the normalised value or a FieldError code.
func checkIdentifier(id compiledIdentifier, raw string) (string, string) {
	raw = strings.TrimSpace(raw)
	if hasBad(raw) {
		return "", CodeInvalidChars
	}
	if utf8.RuneCountInString(raw) > MaxIdentifier {
		return "", CodeTooLong
	}
	if id.FreeText {
		return raw, ""
	}
	v := normalise(id.Normalise, raw)
	for i, f := range id.Forms {
		m := id.res[i].FindStringSubmatch(v)
		if m == nil {
			continue
		}
		if f.Check != "" && f.Check != "none" {
			fn, ok := algorithms[f.Check]
			if !ok || f.CheckGroup <= 0 || f.CheckGroup >= len(m) {
				return "", CodeFormat
			}
			if code := fn(m[f.CheckGroup]); code != "" {
				return "", code
			}
		}
		return v, ""
	}
	return "", CodeFormat
}

// Validate normalises p for the country and reports every refused field, in a
// fixed order (type, legal_name, scheme, then identifier kinds sorted). The
// returned profile carries only accepted values; p is not modified. A missing
// required field is not an error here (see Complete). No network, ever.
func Validate(country string, p Profile) (Profile, []FieldError) {
	c := row(country)
	out := Profile{VATRegistered: p.VATRegistered}
	var errs []FieldError

	var bt BusinessType
	typeKnown := false
	if p.BusinessType != "" {
		var ok bool
		if bt, ok = findType(c, p.BusinessType); ok {
			typeKnown = true
			out.BusinessType = p.BusinessType
		} else {
			errs = append(errs, FieldError{"business_type", CodeUnknownType})
		}
	}

	if name, err := catalogrules.CheckSingleLineName(p.LegalName); err != nil {
		errs = append(errs, FieldError{"legal_name", CodeInvalidChars})
	} else if utf8.RuneCountInString(name) > MaxLegalName {
		errs = append(errs, FieldError{"legal_name", CodeTooLong})
	} else {
		out.LegalName = name
	}

	if p.VATScheme != "" {
		if contains(c.VATSchemes, p.VATScheme) {
			out.VATScheme = p.VATScheme
		} else {
			errs = append(errs, FieldError{"vat_scheme", CodeUnknownScheme})
		}
	}

	kinds := make([]string, 0, len(p.Identifiers))
	for k := range p.Identifiers {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		raw := p.Identifiers[kind]
		id, ok := c.ids[kind]
		if !ok {
			errs = append(errs, FieldError{kind, CodeUnknownKind})
			continue
		}
		if typeKnown && !contains(bt.AllowedIDs, kind) {
			errs = append(errs, FieldError{kind, CodeNotAllowedForType})
			continue
		}
		if strings.TrimSpace(raw) == "" {
			continue
		}
		v, code := checkIdentifier(id, raw)
		if code != "" {
			errs = append(errs, FieldError{kind, code})
			continue
		}
		if out.Identifiers == nil {
			out.Identifiers = map[string]string{}
		}
		out.Identifiers[kind] = v
	}
	return out, errs
}

// Complete lists what the chosen type still needs, as "legal_name" or
// "id:<kind>", in the row's order. It is a completeness signal only and never
// blocks a save (ADR-0240 D6). An unset or unknown type needs nothing.
func Complete(country string, p Profile) []string {
	c := row(country)
	bt, ok := findType(c, p.BusinessType)
	if !ok {
		return nil
	}
	need := append([]string(nil), bt.Required...)
	if p.VATRegistered {
		need = append(need, bt.RequiredIfVAT...)
	}
	var missing []string
	for _, f := range need {
		if f == "legal_name" {
			if strings.TrimSpace(p.LegalName) == "" {
				missing = append(missing, f)
			}
		} else if kind, isID := strings.CutPrefix(f, "id:"); isID {
			if strings.TrimSpace(p.Identifiers[kind]) == "" {
				missing = append(missing, f)
			}
		}
	}
	return missing
}

// PlaceOfRegistration derives the UK jurisdiction from a company number via
// the row's place_by_prefix, or "" when the number is invalid, the country has
// no row, or the prefix has no derivation: FC, SF and NF are overseas
// companies, whose prefix is not their place of registration.
func PlaceOfRegistration(country, companyNo string) string {
	c, ok := table[strings.ToUpper(strings.TrimSpace(country))]
	if !ok {
		return ""
	}
	id, ok := c.ids["company"]
	if !ok || len(id.PlaceByPrefix) == 0 {
		return ""
	}
	v, code := checkIdentifier(id, companyNo)
	if code != "" {
		return ""
	}
	prefix := ""
	if m := prefixRe.FindStringSubmatch(v); m != nil && len(v) == 8 && strings.Trim(v, "0123456789") != "" {
		prefix = v[:2]
	}
	return id.PlaceByPrefix[prefix]
}
