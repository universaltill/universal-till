package reportspec

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

// A Definition is a report delivered as data (ut-docs#7947 D-B): a Template
// plus what a till needs to decide whether it may run it. The same envelope
// is seeded into a till release, served by the cloud's report feed and kept in
// the till's report_definitions table.
type Definition struct {
	ID          string `json:"id"`
	Version     int    `json:"version"`
	Title       string `json:"title"`
	Description string `json:"description"`
	// Plans is "all" (every plan, the free local one included) or the lowest
	// plan that may run it: local | local_plus | shop | pro | chain.
	Plans string `json:"plans"`
	// ShopTypes lists the shop types (ADR-0026/ADR-0254 keys, e.g. "barber",
	// "service") the report is offered to; ["all"] or none = every shop.
	ShopTypes []string `json:"shop_types,omitempty"`
	// CatalogueVersion is the catalogue the spec was written against. Above
	// this build's CatalogueVersion the definition is listed as needing a till
	// update and never run partly.
	CatalogueVersion int `json:"catalogue_version"`
	// Print lists how the report may be printed: "receipt" (the till's
	// receipt printer) and/or "a4". Absent or empty = not printable.
	Print []string `json:"print,omitempty"`
	Spec  Spec     `json:"spec"`
}

// PlansAll marks a definition every plan may run.
const PlansAll = "all"

// MaxDefinitionJSONBytes caps one encoded definition (spec plus header).
const MaxDefinitionJSONBytes = MaxSpecJSONBytes + 1024

var validPlans = map[string]bool{PlansAll: true, "local": true, "local_plus": true, "shop": true, "pro": true, "chain": true}

// ErrNeedsNewerCatalogue: the definition was written for a newer catalogue
// than this build has. Its header is decoded; its spec is not.
var ErrNeedsNewerCatalogue = errors.New("report needs a newer catalogue")

// NeedsNewerCatalogue reports whether d was written for a newer catalogue.
func (d Definition) NeedsNewerCatalogue() bool { return d.CatalogueVersion > CatalogueVersion }

// Template is the definition as a built-in-shaped template.
func (d Definition) Template() Template {
	return Template{ID: d.ID, Title: d.Title, Description: d.Description, Print: d.Print, Spec: d.Spec}
}

// Validate checks the header, the plans value and (for this catalogue) the
// spec. A newer-catalogue definition never validates.
func (d Definition) Validate() error {
	if d.Version < 1 {
		return bad("version: at least 1")
	}
	if !validPlans[d.Plans] {
		return bad("plans: all, local, local_plus, shop, pro or chain")
	}
	if err := validShopTypes(d.ShopTypes); err != nil {
		return err
	}
	if d.CatalogueVersion < 1 {
		return bad("catalogue_version: at least 1")
	}
	if d.NeedsNewerCatalogue() {
		return ErrNeedsNewerCatalogue
	}
	if err := CleanText(d.Title); err != nil {
		return bad("title: %v", err)
	}
	if err := CleanText(d.Description); err != nil {
		return bad("description: %v", err)
	}
	if err := d.Template().Validate(); err != nil {
		return err
	}
	if n := d.Spec.MinCatalogueVersion(); n > d.CatalogueVersion {
		return bad("catalogue_version: the spec needs catalogue %d", n)
	}
	return CheckCanonicalSize(d.Spec)
}

// DecodeDefinition decodes one definition strictly (unknown keys and
// trailing data refused). A definition for a newer catalogue returns its
// header with ErrNeedsNewerCatalogue: its spec may use names this build does
// not know, so it is not decoded.
func DecodeDefinition(raw []byte) (Definition, error) {
	if len(raw) > MaxDefinitionJSONBytes {
		return Definition{}, bad("definition: must be at most %d bytes", MaxDefinitionJSONBytes)
	}
	var env struct {
		ID               string          `json:"id"`
		Version          int             `json:"version"`
		Title            string          `json:"title"`
		Description      string          `json:"description"`
		Plans            string          `json:"plans"`
		ShopTypes        []string        `json:"shop_types"`
		CatalogueVersion int             `json:"catalogue_version"`
		Print            []string        `json:"print"`
		Spec             json.RawMessage `json:"spec"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		return Definition{}, bad("definition: not a valid report definition")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Definition{}, bad("definition: trailing data")
	}
	if !utf8.ValidString(env.Title) || !utf8.ValidString(env.Description) {
		return Definition{}, bad("definition: text is not UTF-8")
	}
	d := Definition{ID: env.ID, Version: env.Version, Title: env.Title, Description: env.Description,
		Plans: env.Plans, ShopTypes: env.ShopTypes, CatalogueVersion: env.CatalogueVersion, Print: env.Print}
	if d.NeedsNewerCatalogue() {
		return d, ErrNeedsNewerCatalogue
	}
	s, err := DecodeSpec(env.Spec)
	if err != nil {
		return Definition{}, err
	}
	d.Spec = s
	return d, nil
}

// CanonicalDefinition is the one signed and stored encoding of d: compact,
// struct field order, HTML characters not escaped.
func CanonicalDefinition(d Definition) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// ShopTypeAll in ShopTypes offers a report to every shop type.
const ShopTypeAll = "all"

func validShopTypes(ts []string) error {
	seen := map[string]bool{}
	for _, t := range ts {
		if t == ShopTypeAll && len(ts) > 1 {
			return bad("shop_types: \"all\" stands alone")
		}
		if seen[t] || !validShopTypeKey(t) {
			return bad("shop_types: lower-case keys (a-z, 0-9, _ or -), each once")
		}
		seen[t] = true
	}
	return nil
}

func validShopTypeKey(t string) bool {
	if t == "" || len(t) > MaxIDRunes {
		return false
	}
	for _, r := range t {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// ForShopType reports whether d is offered to a shop of type t ("" = not set).
func (d Definition) ForShopType(t string) bool {
	if len(d.ShopTypes) == 0 {
		return true
	}
	for _, x := range d.ShopTypes {
		if x == ShopTypeAll || (t != "" && x == t) {
			return true
		}
	}
	return false
}
