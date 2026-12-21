package pluginview

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/plugins"
)

// suggestions (ADR-0121 §7, ut-docs#3873; format: ut-docs
// reference/plugin-views.md): the one component that reaches a core
// screen. A list of candidates, each with a label, an optional detail and
// exactly one core-defined effect — add_to_basket {sku, qty} (core posts
// the SKU through the normal /api/pos/scan path) or apply_fields {field:
// value} onto a core form whose field names are a fixed allow-list — and
// an optional thumbnail, the name of a blob in the answering plugin's own
// store (blob:own, ut-docs#3957; core serves it, see
// internal/pages/plugin_identify.go). It
// only renders inside a core seam (Context.Seam); a plugin page or slot
// refuses it. A plugin never writes core data this way: it proposes, the
// operator commits.

// Seam names the core-owned screen a document is validated for. "" is a
// plugin page or content slot (no suggestions).
type Seam string

const (
	// SeamSellIdentify: the sell screen's camera identify overlay
	// (catalog.identify) — add_to_basket effects only.
	SeamSellIdentify Seam = "sell.identify"
	// SeamItemForm: the item form's "suggest details" (follow-up
	// ut-docs#3956) — apply_fields effects only.
	SeamItemForm Seam = "item.form"
	// SeamSellOverlay: a page view opened over the sell screen by a button
	// with opens_view (ADR-0121 amendment 2026-11-28, ut-docs#7206). A full
	// page, plus suggestions with add_to_basket (and an opaque per-line ref)
	// only; the answering plugin must hold view:sales.
	SeamSellOverlay Seam = "sell.overlay"
)

// MaxSuggestionRefBytes caps a basket line's opaque ref.
const MaxSuggestionRefBytes = 64

// suggestionRefRe: a ref is an id, never prose: no space, no @, so a name or
// an email address cannot ride in it by accident.
var suggestionRefRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

// restricted reports whether s limits a document to text, notice and
// suggestions (the overlay is a full page, so it is not).
func (s Seam) restricted() bool { return s != "" && s != SeamSellOverlay }

// Caps on a suggestions component.
const (
	MaxSuggestions        = 20
	MaxSuggestionSKUBytes = 128
	MaxSuggestionQty      = 999
)

// itemFormFields is the item-form v1 apply_fields allow-list
// (reference/plugin-views.md): price is minor units, the rest strings.
var itemFormFields = []string{"name", "sku", "barcode", "category", "price"}

// itemFormMoneyFields are the allow-list's minor-unit fields.
var itemFormMoneyFields = map[string]bool{"price": true}

func isItemFormField(name string) bool {
	for _, f := range itemFormFields {
		if f == name {
			return true
		}
	}
	return false
}

// seamComponents: what a document may hold in a seam — a form, button or
// table would post to a route the seam doesn't have.
var seamComponents = map[string]bool{"text": true, "notice": true, "suggestions": true}

// knownSeam reports whether s is a seam this till has.
func knownSeam(s Seam) bool {
	switch s {
	case "", SeamSellIdentify, SeamItemForm, SeamSellOverlay:
		return true
	}
	return false
}

type Suggestions struct {
	Type  string       `json:"type"`
	Items []Suggestion `json:"items"`
}

type Suggestion struct {
	Label  Text  `json:"label"`
	Detail *Text `json:"detail,omitempty"`
	// Thumbnail names a blob in the answering plugin's own store; a
	// pointer so an explicit "" is refused rather than read as absent.
	Thumbnail *string `json:"thumbnail,omitempty"`
	Effect    Effect  `json:"effect"`
}

// Effect is exactly one of AddToBasket or ApplyFields.
type Effect struct {
	AddToBasket *AddToBasket               `json:"add_to_basket,omitempty"`
	ApplyFields map[string]json.RawMessage `json:"apply_fields,omitempty"`
	// SetCustomer (owner 2026-12-16, design S4; overlay seam only, needs
	// customers:pick): put the customer the plugin's record is linked to on
	// the current sale. Core signs the button; the operator commits.
	SetCustomer *SetCustomer `json:"set_customer,omitempty"`
}

// SetCustomer names the customer to put on the sale (an id from core's
// customer field, never a name).
type SetCustomer struct {
	Customer string `json:"customer"`
}

type AddToBasket struct {
	SKU string          `json:"sku"`
	Qty json.RawMessage `json:"qty,omitempty"`
	// Ref (ut-docs#7206): opaque per-line id, overlay seam only. A pointer
	// so an explicit "" is refused rather than read as absent.
	Ref *string `json:"ref,omitempty"`
	// Customer (owner 2026-12-16, overlay seam only, needs customers:pick):
	// the customer the line's record is linked to. Core puts that customer
	// on the sale with the line when the sale has none yet.
	Customer *string `json:"customer,omitempty"`
}

// ViewSuggestion is one prepared candidate: SKU/Qty for add_to_basket,
// Fields (strings, price as int64 minor units) for apply_fields, and the
// plugin's own blob name for a thumbnail ("" = none). The thumbnail is
// only a name: the seam resolves it against the answering plugin's store.
type ViewSuggestion struct {
	Label, Detail string
	Thumbnail     string
	SKU           string
	Qty           int
	Ref           string // add_to_basket per-line ref (overlay seam); "" = none
	// InBasket is filled by core for the overlay seam: a line with this
	// plugin's Ref is already in the basket, so no pick button is drawn.
	InBasket bool
	// Plugin and Sig are filled by core for the overlay seam: the answering
	// plugin and core's signature over (plugin, sku, qty, ref).
	Plugin, Sig string
	Fields      map[string]any
	// Customer: the add_to_basket line's linked customer (overlay seam).
	// SetCustomer: a set_customer candidate's customer id. CustomerOnSale
	// is filled by core: that customer is already on the sale, so no button.
	Customer, SetCustomer string
	CustomerOnSale        bool
}

// checkSeamAnswer refuses a redirect or job answer in a seam: the seam has
// no plugin route to go to.
func checkSeamAnswer(c Context, a answer) error {
	switch {
	case !knownSeam(c.Seam):
		return fmt.Errorf("unknown seam %q", c.Seam)
	case !c.Seam.restricted():
		return nil
	case a.Redirect != nil:
		return fmt.Errorf("a redirect is not allowed in the %s seam", c.Seam)
	case a.Job != nil:
		return fmt.Errorf("a job is not allowed in the %s seam", c.Seam)
	}
	return nil
}

// seamComponent checks that a component may appear in v.c's seam.
func (v *validator) seamComponent(where, typ string) {
	if !knownSeam(v.c.Seam) {
		v.fail("%s: unknown seam %q", where, v.c.Seam)
		return
	}
	if v.c.Seam.restricted() && !seamComponents[typ] {
		v.fail("%s: a %s component is not allowed in the %s seam (text, notice and suggestions only)", where, typ, v.c.Seam)
	}
}

func (v *validator) suggestions(where string, s *Suggestions) {
	if v.c.Seam == "" {
		v.fail("%s: suggestions only render in a core seam, not on a plugin page or slot", where)
		return
	}
	if len(s.Items) == 0 || len(s.Items) > MaxSuggestions {
		v.fail("%s has %d items (1..%d)", where, len(s.Items), MaxSuggestions)
	}
	for i, it := range s.Items {
		w := fmt.Sprintf("%s.items[%d]", where, i)
		v.text(w+".label", it.Label)
		if it.Detail != nil {
			v.text(w+".detail", *it.Detail)
		}
		if it.Thumbnail != nil && !plugins.ValidBlobName(*it.Thumbnail) {
			v.fail("%s.thumbnail must be the name of one of your blobs ([a-z0-9._-], 1–128 characters)", w)
		}
		e := it.Effect
		n := 0
		for _, set := range []bool{e.AddToBasket != nil, e.ApplyFields != nil, e.SetCustomer != nil} {
			if set {
				n++
			}
		}
		if n != 1 {
			v.fail("%s.effect must have exactly one of add_to_basket, apply_fields or set_customer", w)
			continue
		}
		if e.SetCustomer != nil {
			v.customerRef(w+".effect.set_customer.customer", e.SetCustomer.Customer)
			continue
		}
		if e.AddToBasket != nil {
			if v.c.Seam != SeamSellIdentify && v.c.Seam != SeamSellOverlay {
				v.fail("%s.effect add_to_basket is not allowed in the %s seam", w, v.c.Seam)
			}
			if v.c.Seam == SeamSellOverlay && !v.c.ViewSales {
				v.fail("%s.effect add_to_basket from the overlay needs the view:sales permission", w)
			}
			v.addToBasket(w+".effect.add_to_basket", e.AddToBasket)
			continue
		}
		if v.c.Seam != SeamItemForm {
			v.fail("%s.effect apply_fields is not allowed in the %s seam", w, v.c.Seam)
		}
		v.applyFields(w+".effect.apply_fields", e.ApplyFields)
	}
}

// hasControl reports invalid UTF-8 or a control character.
func hasControl(s string) bool {
	return !utf8.ValidString(s) || strings.IndexFunc(s, unicode.IsControl) >= 0
}

func (v *validator) addToBasket(where string, a *AddToBasket) {
	switch {
	case a.SKU == "":
		v.fail("%s sku must not be empty", where)
	case len(a.SKU) > MaxSuggestionSKUBytes:
		v.fail("%s sku exceeds %d bytes", where, MaxSuggestionSKUBytes)
	case hasControl(a.SKU):
		v.fail("%s sku must not contain control characters", where)
	case strings.TrimSpace(a.SKU) != a.SKU:
		v.fail("%s sku must not have leading or trailing space", where)
	}
	if _, ok := suggestionQty(a.Qty); !ok {
		v.fail("%s qty must be an integer 1..%d", where, MaxSuggestionQty)
	}
	if a.Customer != nil {
		v.customerRef(where+".customer", *a.Customer)
	}
	if a.Ref != nil {
		switch {
		case v.c.Seam != SeamSellOverlay:
			v.fail("%s ref is only allowed in the sell.overlay seam", where)
		case !suggestionRefRe.MatchString(*a.Ref):
			v.fail("%s ref must be 1..%d characters of A-Z a-z 0-9 . _ : -", where, MaxSuggestionRefBytes)
		}
	}
}

// customerRef checks a customer id an overlay candidate carries: overlay
// seam, customers:pick, an id shape (never a name).
func (v *validator) customerRef(where, id string) {
	switch {
	case v.c.Seam != SeamSellOverlay:
		v.fail("%s is only allowed in the sell.overlay seam", where)
	case !v.c.CustomersPick:
		v.fail("%s needs the customers:pick permission", where)
	case !plugins.ValidCustomerID(id):
		v.fail("%s must be a customer id (1..64 of A-Z a-z 0-9 -)", where)
	}
}

// suggestionQty reads an add_to_basket qty: absent (or null) is 1.
func suggestionQty(raw json.RawMessage) (int, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 1, true
	}
	var n int
	if !numberRe.Match(raw) || bytes.ContainsRune(raw, '.') || json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	return n, n >= 1 && n <= MaxSuggestionQty
}

func (v *validator) applyFields(where string, f map[string]json.RawMessage) {
	if len(f) == 0 {
		v.fail("%s must set at least one field", where)
		return
	}
	names := make([]string, 0, len(f))
	for k := range f {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		raw := f[k]
		if !isItemFormField(k) {
			v.fail("%s field %q is not on the item form's allow-list (%s)", where, k, strings.Join(itemFormFields, ", "))
			continue
		}
		if itemFormMoneyFields[k] {
			if _, ok := minorUnits(raw); !ok {
				v.fail("%s.%s must be a non-negative integer amount in minor units", where, k)
			}
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			v.fail("%s.%s must be a string", where, k)
			continue
		}
		v.str(where+"."+k, s)
		if hasControl(s) {
			v.fail("%s.%s must not contain control characters", where, k)
		}
	}
}

// minorUnits reads a non-negative integer amount in minor units (the
// money form field's grammar: no fraction, no exponent).
func minorUnits(raw json.RawMessage) (int64, bool) {
	var n int64
	if !numberRe.Match(raw) || bytes.ContainsRune(raw, '.') || json.Unmarshal(raw, &n) != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// prepareSuggestions resolves a suggestions component's candidates.
func prepareSuggestions(s *Suggestions, t func(Text) string) []ViewSuggestion {
	out := make([]ViewSuggestion, 0, len(s.Items))
	for _, it := range s.Items {
		vs := ViewSuggestion{Label: t(it.Label)}
		if it.Detail != nil {
			vs.Detail = t(*it.Detail)
		}
		if it.Thumbnail != nil {
			vs.Thumbnail = *it.Thumbnail
		}
		if a := it.Effect.AddToBasket; a != nil {
			vs.SKU = a.SKU
			vs.Qty, _ = suggestionQty(a.Qty)
			if a.Ref != nil {
				vs.Ref = *a.Ref
			}
			if a.Customer != nil {
				vs.Customer = *a.Customer
			}
		}
		if sc := it.Effect.SetCustomer; sc != nil {
			vs.SetCustomer = sc.Customer
		}
		if f := it.Effect.ApplyFields; f != nil {
			vs.Fields = make(map[string]any, len(f))
			for k, raw := range f {
				if itemFormMoneyFields[k] {
					vs.Fields[k], _ = minorUnits(raw)
					continue
				}
				var str string
				_ = json.Unmarshal(raw, &str)
				vs.Fields[k] = str
			}
		}
		out = append(out, vs)
	}
	return out
}
