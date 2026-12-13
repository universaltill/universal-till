package shoptemplate

import (
	"sort"

	"github.com/universaltill/universal-till/internal/uislot"
)

// PreviewItem names one menu tile or settings card a type change shows or
// tucks away. Key is the slot key (a route for the menu, a card id for
// settings); the page maps it to its label.
type PreviewItem struct {
	Kind Kind
	Key  string
}

// ValueChange is one opt-in value the new template would seed: the shop's
// current value (empty = never set) and the suggested one.
type ValueChange struct {
	Key       string
	Now       string
	Suggested string
}

// Preview is what changing shop type would do, computed with no writes
// (ADR-0190, ut-docs#6332 S7): visibility now, values only as an opt-in,
// plus the values the shop set itself and that therefore stay.
type Preview struct {
	Shown  []PreviewItem // tiles/cards that leave More settings / come back
	Hidden []PreviewItem // tiles/cards that move to More settings
	Values []ValueChange // owner-untouched seeds the new type suggests
	Kept   []string      // seed keys the shop set itself (never offered)
}

// LabelOnly reports a change with nothing to review beyond the label.
func (p Preview) LabelOnly() bool {
	return len(p.Shown) == 0 && len(p.Hidden) == 0 && len(p.Values) == 0
}

// BaseClass is the row's class before any template (the core table's
// class). nil means "common" for every row.
type BaseClass func(kind Kind, key string) uislot.Class

// ItemsDiff switches the Items rows into a preview (ADR-0190 amendment 6,
// ut-docs#7429). InUse names the Items rows the shop already uses (key = the
// row key): such a row stays in the main list whatever the template says, so
// it is not listed as moving. The caller reads the facts; Diff stays pure.
type ItemsDiff struct {
	InUse map[string]bool
}

// Diff is pure: old and new are the templates in effect before and after
// (nil = none), ledger is what the old template recorded as seeded and
// current the shop's present value for each seed key. Only the menu and the
// settings cards change visibility (advanced = tucked into More settings);
// essential vs common is ordering only and is not a change. items nil (the
// Items demotion switch is off) leaves the Items rows out entirely, which is
// the output this function always had; non-nil appends the Items rows that
// move, after the menu and settings ones.
func Diff(oldT, newT *Resolved, ledger Ledger, current map[string]string, base BaseClass, items *ItemsDiff) Preview {
	return DiffDefaults(oldT, newT, ledger, current, base, items, nil)
}

// TypeDefaults is the new shop type's column of the full template (every
// template key with an explicit value, cloud rows over the code matrix) and
// the keys the shop owns (its own override document): a type change moves
// every key the shop does NOT own to the new type's value. nil = the seeds of
// the new template only (the older behaviour).
type TypeDefaults struct {
	Values     map[string]string
	Overridden map[string]bool
}

// DiffDefaults is Diff with the full template: the new type's value for every
// template key is suggested unless the shop owns the key. A key the shop never
// wrote whose new value equals the code default is not a change.
func DiffDefaults(oldT, newT *Resolved, ledger Ledger, current map[string]string, base BaseClass, items *ItemsDiff, td *TypeDefaults) Preview {
	var p Preview
	kinds := []Kind{KindMenu, KindSettings}
	if items != nil {
		kinds = append(kinds, KindItems)
	}
	for _, kind := range kinds {
		for _, key := range classKeys(oldT, newT, kind) {
			if kind == KindItems && items.InUse[key] {
				continue // in use: it stays in the main list, nothing to announce
			}
			b := uislot.ClassCommon
			if base != nil {
				if c := base(kind, key); c != "" {
					b = c
				}
			}
			was := oldT.ClassFor(kind, key, b) == uislot.ClassAdvanced
			now := newT.ClassFor(kind, key, b) == uislot.ClassAdvanced
			switch {
			case !was && now:
				p.Hidden = append(p.Hidden, PreviewItem{kind, key})
			case was && !now:
				p.Shown = append(p.Shown, PreviewItem{kind, key})
			}
		}
	}

	suggested := map[string]string{}
	for _, s := range newT.Seeds() {
		if SeedValueValid(s.Key, s.Value) {
			suggested[s.Key] = s.Value
		}
	}
	if td != nil {
		for k, v := range td.Values {
			if _, seeded := suggested[k]; seeded || IsPerTillSeedKey(k) || !SeedValueValid(k, v) {
				continue
			}
			if r, _ := SeedRuleFor(k); current[k] == "" && v == r.Default {
				continue // never written and already the code default: not a change
			}
			suggested[k] = v
		}
		for k, v := range td.Values { // the type's own explicit value wins over a stale seed
			if _, seeded := suggested[k]; seeded && !IsPerTillSeedKey(k) && SeedValueValid(k, v) {
				suggested[k] = v
			}
		}
	}
	keys := map[string]bool{}
	for k := range suggested {
		keys[k] = true
	}
	for k := range ledger.Seeded {
		if IsSeedable(k) {
			keys[k] = true
		}
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		cur := current[k]
		seeded, wasSeeded := ledger.Seeded[k]
		ownerSet := cur != "" && !(wasSeeded && cur == seeded)
		if td != nil && td.Overridden[k] {
			ownerSet = true
		}
		want, wanted := suggested[k]
		switch {
		case wanted && cur == want:
			// already there
		case wanted && !ownerSet:
			p.Values = append(p.Values, ValueChange{Key: k, Now: cur, Suggested: want})
		case ownerSet:
			p.Kept = append(p.Kept, k)
		}
	}
	return p
}

// WithOwnerValues is the "Re-apply shop type" view of a preview (ut-docs#8121):
// every value the template suggests that differs from what the shop has now,
// including values the shop set itself, becomes a ValueChange the manager may
// tick. Nothing is overwritten unless ticked. Pure; p is not modified.
func (p Preview) WithOwnerValues(t *Resolved, current map[string]string) Preview {
	out := p
	out.Values = append([]ValueChange(nil), p.Values...)
	out.Kept = nil
	have := map[string]bool{}
	for _, v := range out.Values {
		have[v.Key] = true
	}
	suggested := map[string]string{}
	for _, s := range t.Seeds() {
		if SeedValueValid(s.Key, s.Value) {
			suggested[s.Key] = s.Value
		}
	}
	for _, k := range p.Kept {
		want, ok := suggested[k]
		if !ok || have[k] || current[k] == want {
			out.Kept = append(out.Kept, k)
			continue
		}
		out.Values = append(out.Values, ValueChange{Key: k, Now: current[k], Suggested: want})
	}
	sort.Slice(out.Values, func(a, b int) bool { return out.Values[a].Key < out.Values[b].Key })
	return out
}

// classKeys is the sorted union of the keys either template classes for a kind.
func classKeys(a, b *Resolved, kind Kind) []string {
	set := map[string]bool{}
	for _, r := range []*Resolved{a, b} {
		if r == nil {
			continue
		}
		for k := range r.classes[kind] {
			set[k] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
