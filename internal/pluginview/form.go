package pluginview

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/numtext"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Caps on a submitted plugin view form (the handler also bounds the body).
const (
	MaxFormBytes  = 64 << 10
	MaxFormValues = 100
)

// Submission is a decoded plugin view form post: the action and the values
// core forwards to ui.action.ask.
type Submission struct {
	Action string
	// Values: text/select/secret/number fields as strings (number
	// normalised to a '.' decimal), money as Money in the till's currency,
	// toggle as bool.
	Values map[string]any
	// Invalid names fields whose typed value core could not read (a money
	// or number field outside its grammar); they are left out of Values.
	Invalid []string
	// Posted is the raw post as read, kept only to refill the form when
	// the action fails (View.Refill, ut-docs#3879); never sent anywhere.
	Posted map[string][]string
	// Turns is a chat's history (ut-docs#4132), read by DecodePost from
	// core's _turns field: validated and bounded, empty when malformed.
	// TurnsPosted: the post carried _turns (it came from a chat).
	Turns       []HistoryTurn
	TurnsPosted bool
	// Row is core's _row field (ut-docs#7468): the key of the table row
	// whose button was pressed, validated against the row-key grammar; it
	// is never in Values. RowPosted: the post carried _row. The plugin
	// must re-validate and re-authorise it: core does not sign row keys.
	Row       string
	RowPosted bool
	// Customers are the posted customer fields (owner 2026-12-16): a picked
	// id (not yet checked: the page layer verifies it names a live customer
	// before the plugin sees it) or a new customer's typed details (the page
	// layer matches or creates, data.ResolveCustomer). Never in Values until
	// the page layer resolved it.
	Customers []CustomerPost
}

// CustomerPost is one posted customer field.
type CustomerPost struct {
	Field string
	ID    string
	New   *NewCustomer
}

// NewCustomer is what the picker's "New customer" part posts.
type NewCustomer struct {
	Name, Phone, Email string
	Consent            bool
}

// MaxCustomerQueryBytes bounds a customer field's opening search.
const MaxCustomerQueryBytes = 100

// cnewParts are the "_cnew.<field>.<part>" fields core's customer picker posts.
var cnewParts = map[string]bool{"name": true, "phone": true, "email": true, "consent": true}

// DecodeForm reads a posted plugin view form. Core's own fields: _action
// (required) and _kind.<name> (money|number|toggle|date), which core's partials
// emit beside a typed field so the post can be read without the original
// document. They come from the operator's page, so they are hints: the
// plugin still validates every value it receives.
// A money field is read by locale, the request's: the one its prefill and
// its pattern were drawn in (httpx.ParseMoneyMajorIn).
func DecodeForm(vals map[string][]string, decimals int, currency, locale string) (Submission, error) {
	s := Submission{Values: map[string]any{}, Posted: vals}
	if len(vals) > MaxFormValues {
		return s, fmt.Errorf("form has %d fields (max %d)", len(vals), MaxFormValues)
	}
	first := func(k string) string {
		if v := vals[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	s.Action = first("_action")
	if !nameRe.MatchString(s.Action) {
		return s, fmt.Errorf("form _action %q is not an action name", s.Action)
	}
	kinds := map[string]string{}
	cnew := map[string]*NewCustomer{}
	for k := range vals {
		if !strings.HasPrefix(k, "_") {
			continue
		}
		if k == "_action" {
			continue
		}
		if k == "_row" {
			row := first(k)
			if !itemIDRe.MatchString(row) {
				return s, fmt.Errorf("form _row %q is not a row key", row)
			}
			s.Row, s.RowPosted = row, true
			continue
		}
		if rest, ok := strings.CutPrefix(k, "_cnew."); ok {
			field, part, ok := strings.Cut(rest, ".")
			if !ok || !nameRe.MatchString(field) || !cnewParts[part] {
				return s, fmt.Errorf("form field %q is not a customer picker field", k)
			}
			v := first(k)
			if len(v) > MaxStringBytes {
				return s, fmt.Errorf("form field %q exceeds %d bytes", k, MaxStringBytes)
			}
			nc := cnew[field]
			if nc == nil {
				nc = &NewCustomer{}
				cnew[field] = nc
			}
			switch part {
			case "name":
				nc.Name = strings.TrimSpace(v)
			case "phone":
				nc.Phone = strings.TrimSpace(v)
			case "email":
				nc.Email = strings.TrimSpace(v)
			case "consent":
				nc.Consent = v == "true"
			}
			continue
		}
		name, ok := strings.CutPrefix(k, "_kind.")
		if !ok {
			return s, fmt.Errorf("form field %q is not a core field", k)
		}
		if !nameRe.MatchString(name) {
			return s, fmt.Errorf("form field %q names an invalid field", k)
		}
		switch kind := first(k); kind {
		case "money", "number", "toggle", "date", "customer":
			kinds[name] = kind
		default:
			return s, fmt.Errorf("form field %q has unknown kind %q", k, kind)
		}
	}
	for field := range cnew {
		if kinds[field] != "customer" {
			return s, fmt.Errorf("form field _cnew.%s names no customer field", field)
		}
	}
	names := make([]string, 0, len(vals))
	for k := range vals {
		if !strings.HasPrefix(k, "_") {
			if !nameRe.MatchString(k) {
				return s, fmt.Errorf("form field %q is not a field name", k)
			}
			names = append(names, k)
		}
	}
	for name, kind := range kinds {
		if kind == "toggle" {
			s.Values[name] = false
		}
	}
	sort.Strings(names)
	for _, name := range names {
		raw := first(name)
		if len(raw) > MaxStringBytes {
			return s, fmt.Errorf("form field %q exceeds %d bytes", name, MaxStringBytes)
		}
		switch kinds[name] {
		case "money":
			if strings.TrimSpace(raw) == "" {
				continue
			}
			minor, err := httpx.ParseMoneyMajorIn(raw, decimals, locale)
			if err != nil {
				s.Invalid = append(s.Invalid, name)
				continue
			}
			s.Values[name] = Money{Minor: minor, Currency: currency}
		case "number":
			// ut-docs#9013: the plugin gets 0-9 whatever was typed.
			n := strings.Replace(numtext.Latin(strings.TrimSpace(raw), '.'), ",", ".", 1)
			if n == "" {
				continue
			}
			if !numberRe.MatchString(n) {
				s.Invalid = append(s.Invalid, name)
				continue
			}
			s.Values[name] = n
		case "date":
			if raw == "" {
				continue
			}
			if !ValidDate(raw) {
				s.Invalid = append(s.Invalid, name)
				continue
			}
			s.Values[name] = raw
		case "toggle":
			s.Values[name] = raw == "true"
		case "customer":
			switch id := strings.TrimSpace(raw); {
			case id != "" && !plugins.ValidCustomerID(id):
				s.Invalid = append(s.Invalid, name)
			case id != "":
				s.Customers = append(s.Customers, CustomerPost{Field: name, ID: id})
			case cnew[name] != nil && cnew[name].Name != "":
				s.Customers = append(s.Customers, CustomerPost{Field: name, New: cnew[name]})
			}
		default:
			s.Values[name] = raw
		}
	}
	return s, nil
}

// Stepper limits (Field.Step, Presets).
const (
	MaxStepperStep    = 100000
	MaxStepperPresets = 8
)

var wholeRe = regexp.MustCompile(`^-?[0-9]+$`)

// stepper validates a number field's step, min, max and presets: only on a
// number field, a positive step, min <= max, presets distinct and inside
// min..max, and a pre-filled value a whole number (the buttons add whole
// steps).
func (v *validator) stepper(w string, fl Field, hasValue bool) {
	if fl.Step == 0 && fl.Min == nil && fl.Max == nil && len(fl.Presets) == 0 {
		return
	}
	if fl.Kind != "number" {
		v.fail("%s step, min, max and presets are only for a number field", w)
		return
	}
	if fl.Step < 0 || fl.Step > MaxStepperStep {
		v.fail("%s step %d must be 1..%d", w, fl.Step, MaxStepperStep)
	}
	if fl.Min != nil && fl.Max != nil && *fl.Min > *fl.Max {
		v.fail("%s min %d is over max %d", w, *fl.Min, *fl.Max)
	}
	if len(fl.Presets) > MaxStepperPresets {
		v.fail("%s has %d presets (max %d)", w, len(fl.Presets), MaxStepperPresets)
	}
	seen := map[int]bool{}
	for _, p := range fl.Presets {
		if (fl.Min != nil && p < *fl.Min) || (fl.Max != nil && p > *fl.Max) {
			v.fail("%s preset %d is outside min..max", w, p)
		}
		if seen[p] {
			v.fail("%s preset %d is listed twice", w, p)
		}
		seen[p] = true
	}
	if hasValue {
		var s string
		if json.Unmarshal(fl.Value, &s) == nil && s != "" && !wholeRe.MatchString(s) {
			v.fail("%s value %q must be a whole number (it has a stepper)", w, s)
		}
	}
}
