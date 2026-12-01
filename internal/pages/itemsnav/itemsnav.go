// Package itemsnav holds the /items left-rail section list (ut-docs#1950),
// shared by every one of that rail's five destinations' own handlers:
// /catalog, /modifiers and /catalog/option-sets (internal/pages/catalog)
// plus /categories and /inventory (internal/pages). It exists as its own
// leaf package — rather than living only on internal/pages/items_page.go's
// itemsSections, as it did before this card — because internal/pages
// already imports internal/pages/catalog (catalog.Register), so the reverse
// import that package would need to reach a rail definition living in
// internal/pages is a cycle. Neither internal/ui nor internal/httpx import
// this package, so both internal/pages and internal/pages/catalog can.
//
// Since ut-docs#1911 the section list is DATA resolved through
// internal/uislot's ADR-0088 registry (uislot.CoreItems + any active
// `layout` plugin's Items-slot amendments), the same mechanism
// internal/pages/menu_page.go already uses for the Menu launcher — not the
// fixed slice this package declared before that card (ut-docs#1897's
// original shape). Resolve below is that conversion's one entry point.
package itemsnav

import (
	"strconv"
	"strings"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/uislot"
)

// Section is one RESOLVED row of the /items rail — the render-time shape
// items_rail.html consumes. Href empty means the section has no screen yet
// and renders as a disabled "coming soon" row instead of a dead link (see
// items_rail.html) — no row is currently disabled, but the mechanism stays
// for the next section that lands before its own screen does, same as
// before ut-docs#1911 (originally ut-docs#1897).
type Section struct {
	Key                  string // the uislot row key (what a template classes)
	NameKey, SubtitleKey string
	Href                 string // empty = not yet available
	// Tucked: the row sits in the "More item tools" fold-out for this
	// render (ADR-0190 amendment 6). Its route works exactly as before.
	Tucked bool
}

// Rail is the /items rail for one render, split by the shop-type template's
// class (ADR-0190 amendment 6, ut-docs#7429): the main rows, and the rows
// the template tucked into the fold-out at the end of the list. Nothing is
// stored: the split is derived on every render.
type Rail struct {
	Sections []Section // main rows, resolved order
	More     []Section // tucked rows, resolved order
}

// ResolveRail is Resolve plus the split. demoted says which row keys are
// tucked away for this render (common.Deps.ItemsDemoted); nil means none,
// and the result is then exactly Resolve's rows with no More.
func ResolveRail(locale string, amendments []uislot.Amendment, demoted func(key string) bool) Rail {
	all := Resolve(locale, amendments)
	if demoted == nil {
		return Rail{Sections: all}
	}
	var r Rail
	for _, s := range all {
		if s.Href != "" && demoted(s.Key) {
			s.Tucked = true
			r.More = append(r.More, s)
			continue
		}
		r.Sections = append(r.Sections, s)
	}
	// Three rows are fixed, so the main list cannot empty; if it ever did,
	// list every row rather than render a rail with nothing in it.
	if len(r.Sections) == 0 {
		return Rail{Sections: all}
	}
	return r
}

// All is every row: the main ones, then the tucked ones.
func (r Rail) All() []Section {
	if len(r.More) == 0 {
		return r.Sections
	}
	return append(append(make([]Section, 0, len(r.Sections)+len(r.More)), r.Sections...), r.More...)
}

// HasMore reports whether any row is tucked away.
func (r Rail) HasMore() bool { return len(r.More) > 0 }

// MoreOpen reports whether the fold-out renders open: only when the current
// row is one of the tucked rows, so the operator sees where they are. No
// open/closed state is kept anywhere.
func (r Rail) MoreOpen(currentHref string) bool {
	if currentHref == "" {
		return false
	}
	for _, s := range r.More {
		if s.Href == currentHref {
			return true
		}
	}
	return false
}

// MoreLabel is the fold-out's label with the number of rows inside, the
// same words open and closed. Empty when nothing is tucked away.
func (r Rail) MoreLabel(locale string) string {
	if !r.HasMore() {
		return ""
	}
	return strings.ReplaceAll(httpx.T(locale, "items.more.label"), "{count}", strconv.Itoa(len(r.More)))
}

// Fill puts the rail into a template data map under the names
// items_rail.html reads. With nothing tucked away the three More* values
// are empty and the partial renders exactly the rows it always did.
func (r Rail) Fill(data map[string]any, locale, currentHref string) {
	data["Sections"] = r.Sections
	data["CurrentHref"] = currentHref
	data["More"] = r.More
	data["MoreOpen"] = r.MoreOpen(currentHref)
	data["MoreLabel"] = r.MoreLabel(locale)
}

// Resolve returns the /items rail's rows for one render: uislot.CoreItems
// amended by amendments (ADR-0088 Decision C) — the same
// menuSlotEntries+uislot.Resolve+menuLabel pattern menu_page.go uses for the
// Menu slot, generalized to the Items slot by ut-docs#1911. With no
// amendments (the till's normal, zero-plugin state) uislot.Resolve hands
// CoreItems straight back (Decision I's zero-allocation fast path), so this
// is a length-checked no-op mapping over the SAME five rows
// items_page.go's old hardcoded Sections slice always declared.
func Resolve(locale string, amendments []uislot.Amendment) []Section {
	resolved := uislot.Resolve(uislot.CoreItems, amendments)
	out := make([]Section, len(resolved))
	for i, e := range resolved {
		out[i] = Section{
			Key:         e.Key,
			NameKey:     sectionLabel(locale, e),
			SubtitleKey: e.SubtitleKey,
			Href:        e.Href,
		}
	}
	return out
}

// sectionLabel is menu_page.go's menuLabel, restated here for the Items
// slot (ADR-0088 Decision G): an amended entry's LabelKey resolves through
// the normal translator; if it does not resolve for this locale (T hands
// the key back unchanged), the CORE label key renders instead — a missing
// translation degrades to English, never to a raw, untranslated plugin key
// on a merchant's screen.
func sectionLabel(locale string, e uislot.Entry) string {
	if e.LabelFallback != "" && httpx.T(locale, e.LabelKey) == e.LabelKey {
		return e.LabelFallback
	}
	return e.LabelKey
}
