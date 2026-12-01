package itemsnav

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/uislot"
)

func initRealI18n(t *testing.T) {
	t.Helper()
	i18n, err := config.NewI18n(filepath.Join("..", "..", "..", "web", "locales"), "en")
	if err != nil {
		t.Fatalf("load i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")
}

// The zero-plugin path (ut-docs#1911 AC "zero-plugin till renders an
// identical section list"): with no amendments, Resolve returns exactly
// uislot.CoreItems' five rows, in its declared order, untouched — the same
// content items_page.go's old hardcoded Sections slice always declared.
func TestResolve_ZeroAmendmentsMatchesCoreItemsExactly(t *testing.T) {
	initRealI18n(t)
	got := Resolve("en", nil)
	if len(got) != len(uislot.CoreItems) {
		t.Fatalf("want %d sections, got %d: %+v", len(uislot.CoreItems), len(got), got)
	}
	for i, e := range uislot.CoreItems {
		want := Section{Key: e.Key, NameKey: e.LabelKey, SubtitleKey: e.SubtitleKey, Href: e.Href}
		if got[i] != want {
			t.Errorf("section %d: want %+v, got %+v", i, want, got[i])
		}
	}
}

// A `layout` plugin's Items-slot amendment (the mechanism plugins/layout-
// salon demonstrates) re-labels and reorders a row — Resolve must apply it
// exactly as menu_page.go's Menu-slot path does.
func TestResolve_RelabelAndReorderAmendment(t *testing.T) {
	initRealI18n(t)
	one := 1
	got := Resolve("en", []uislot.Amendment{
		{PluginID: "com.example.layout", Slot: uislot.ItemsSlot, Key: "/catalog", LabelKey: "plugin.example.services", Order: &one},
	})
	if len(got) != len(uislot.CoreItems) {
		t.Fatalf("a relabel/reorder must not drop or add rows, got %d", len(got))
	}
	if got[0].Href != "/catalog" {
		t.Fatalf("the reordered row must now be first, got %+v", got[0])
	}
	// "plugin.example.services" has no English translation in core's own
	// locales (it would ship only in a plugin's locales) — Decision G's
	// fallback must degrade to the CORE label key, not the raw plugin key.
	if got[0].NameKey != "nav.catalog" {
		t.Fatalf("missing translation must fall back to the core label key, got %q", got[0].NameKey)
	}
	// Subtitle is never amendable — always the core declaration's value.
	if got[0].SubtitleKey != "items.library.subtitle" {
		t.Fatalf("subtitle must be untouched by a label amendment, got %q", got[0].SubtitleKey)
	}
}

// A Menu-slot amendment sharing a key string with an Items-slot core entry
// must never leak into the Items rail — the caller (items_page.go /
// itemsnav.WriteRailOOB's callers) is responsible for filtering
// pm.LayoutAmendments to ItemsAmendmentsSnapshot before calling Resolve,
// but Resolve itself is also safe: uislot.Resolve matches by Key against
// the entries passed in, and CoreItems' keys are its own distinct set.
func TestResolve_UnrelatedAmendmentKeyIsANoOp(t *testing.T) {
	initRealI18n(t)
	got := Resolve("en", []uislot.Amendment{
		{PluginID: "p", Slot: uislot.MenuSlot, Key: "/tables", Hide: true},
	})
	if len(got) != len(uislot.CoreItems) {
		t.Fatalf("an amendment naming no Items-slot key must change nothing, got %d rows", len(got))
	}
}

// ADR-0190 amendment 6 (ut-docs#7429): ResolveRail splits the resolved rows
// into the main list and the "More item tools" fold-out.

// allRows is every row: the main ones, then the tucked ones.
func allRows(r Rail) []Section {
	return append(append([]Section{}, r.Sections...), r.More...)
}

func hrefs(ss []Section) []string {
	out := []string{}
	for _, s := range ss {
		out = append(out, s.Href)
	}
	return out
}

func TestResolveRail_NilPredicateEqualsResolve(t *testing.T) {
	initRealI18n(t)
	rail := ResolveRail("en", nil, nil)
	if !reflect.DeepEqual(rail.Sections, Resolve("en", nil)) {
		t.Fatalf("nil predicate: Sections = %+v, want exactly Resolve's rows", rail.Sections)
	}
	if rail.More != nil || rail.HasMore() || rail.MoreOpen("/modifiers") {
		t.Fatalf("nil predicate: More = %+v, want none and never open", rail.More)
	}
	if got := len(allRows(rail)); got != 5 {
		t.Fatalf("All() = %d rows, want 5", got)
	}
}

func TestResolveRail_SplitsInResolvedOrder(t *testing.T) {
	initRealI18n(t)
	demoted := map[string]bool{"/modifiers": true, "/catalog/option-sets": true}
	rail := ResolveRail("en", nil, func(k string) bool { return demoted[k] })
	if got, want := hrefs(rail.Sections), []string{"/catalog", "/categories", "/inventory"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("main rows = %v, want %v", got, want)
	}
	if got, want := hrefs(rail.More), []string{"/modifiers", "/catalog/option-sets"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("More rows = %v, want %v", got, want)
	}
	for _, s := range rail.More {
		if !s.Tucked {
			t.Errorf("More row %s: Tucked = false, want true", s.Href)
		}
	}
	for _, s := range rail.Sections {
		if s.Tucked {
			t.Errorf("main row %s: Tucked = true, want false", s.Href)
		}
	}
	if !rail.HasMore() {
		t.Fatal("HasMore() = false, want true")
	}
	if !rail.MoreOpen("/modifiers") || !rail.MoreOpen("/catalog/option-sets") {
		t.Error("MoreOpen must be true when the current row is a tucked one")
	}
	if rail.MoreOpen("/catalog") || rail.MoreOpen("") {
		t.Error("MoreOpen must be false on a main row and on no row")
	}
	if got, want := hrefs(allRows(rail)), []string{"/catalog", "/categories", "/inventory", "/modifiers", "/catalog/option-sets"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("All() = %v, want %v", got, want)
	}
	if got, want := rail.MoreLabel("en"), "More item tools (2)"; got != want {
		t.Fatalf("MoreLabel = %q, want %q", got, want)
	}
}

func TestResolveRail_OneRowDemotedCountsOne(t *testing.T) {
	initRealI18n(t)
	rail := ResolveRail("en", nil, func(k string) bool { return k == "/modifiers" })
	if got, want := hrefs(rail.Sections), []string{"/catalog", "/categories", "/inventory", "/catalog/option-sets"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("main rows = %v, want %v", got, want)
	}
	if got, want := rail.MoreLabel("en"), "More item tools (1)"; got != want {
		t.Fatalf("MoreLabel = %q, want %q", got, want)
	}
}

// Three rows are fixed, so this cannot happen; if it ever did the page must
// still list every row rather than an empty rail.
func TestResolveRail_NeverZeroPrimaryRows(t *testing.T) {
	initRealI18n(t)
	rail := ResolveRail("en", nil, func(string) bool { return true })
	if len(rail.Sections) != 5 || rail.HasMore() {
		t.Fatalf("all rows demoted: main = %d rows, More = %d; want 5 and none", len(rail.Sections), len(rail.More))
	}
}
