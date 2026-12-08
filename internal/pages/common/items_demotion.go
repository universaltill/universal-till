package common

import (
	"context"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/shoptemplate"
	"github.com/universaltill/universal-till/internal/uislot"
)

// Items row demotion (ADR-0190 amendment 6, ut-docs#7429). A shop-type
// template may class an /items row advanced; the Items page then lists it in
// the "More item tools" fold-out instead of the main list. It is a class
// read at render, never a hide and never stored: the route, its permission
// check and the Sell screen do not read any of this, and nothing here
// writes, so an additional till derives the same rows from the settings and
// catalogue it already synced. Ships dark behind
// shoptemplate.ItemsDemotionKey.

// itemsUsageProbes maps each demotable /items row to its in-use fact. A row
// with no probe here is never tucked away (the safe default), and
// TestItemsDemoted_EveryDemotableRowHasAProbe fails when a new non-fixed
// Items row has none.
var itemsUsageProbes = map[string]func(data.ItemToolsUsage) bool{
	"/modifiers":           func(u data.ItemToolsUsage) bool { return u.ModifierGroups },
	"/catalog/option-sets": func(u data.ItemToolsUsage) bool { return u.OptionSets },
}

// ItemsDemoted returns which /items rows are tucked away for this render, or
// nil when none is: the switch is off, no template is Active, or the type
// classes no Items row (the usual case, and then no catalogue query runs).
// A row is tucked away only when the Active template classes it advanced,
// the row is not fixed, no layout plugin amends it (plugin layout wins) and
// the shop does not use it. Called by the Items handlers only.
func (d *Deps) ItemsDemoted(ctx context.Context) func(key string) bool {
	if d == nil || d.Settings == nil {
		return nil
	}
	if v, _, err := d.Settings.Get(ctx, shoptemplate.ItemsDemotionKey); err != nil || !shoptemplate.ItemsDemotionOn(v) {
		return nil
	}
	eff := d.TemplateState(ctx).Effective()
	if eff == nil {
		return nil
	}
	var candidates []string
	for _, e := range uislot.CoreItems {
		if e.Class == uislot.ClassAdvanced || uislot.FixedClassFor(uislot.KindItems, e.Key) {
			continue
		}
		if eff.ClassFor(shoptemplate.KindItems, e.Key, e.Class) != uislot.ClassAdvanced {
			continue
		}
		if _, ok := itemsUsageProbes[e.Key]; !ok {
			continue
		}
		candidates = append(candidates, e.Key)
	}
	if len(candidates) == 0 {
		return nil
	}
	for _, a := range d.ItemsAmendmentsSnapshot() {
		if a.PluginID == shoptemplate.PluginID {
			continue
		}
		for i, k := range candidates {
			if k == a.Key {
				candidates = append(candidates[:i], candidates[i+1:]...)
				break
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	inUse := d.ItemsInUse(ctx)
	demoted := make(map[string]bool, len(candidates))
	for _, k := range candidates {
		if !inUse[k] {
			demoted[k] = true
		}
	}
	if len(demoted) == 0 {
		return nil
	}
	return func(key string) bool { return demoted[key] }
}

// ItemsStayInMain is ItemsInUse plus the rows a layout plugin amends (plugin
// layout wins): every demotable row the Items page keeps in its main list
// whatever the template says. The shop-type preview reads it so it never
// announces a move the Items page will not make.
func (d *Deps) ItemsStayInMain(ctx context.Context) map[string]bool {
	out := d.ItemsInUse(ctx)
	if d == nil {
		return out
	}
	for _, a := range d.ItemsAmendmentsSnapshot() {
		if a.PluginID == shoptemplate.PluginID {
			continue
		}
		if _, ok := out[a.Key]; ok {
			out[a.Key] = true
		}
	}
	return out
}

// ItemsInUse is the in-use fact per demotable /items row (key = row key),
// read with one query and never cached. On any doubt (no database, a failed
// read) every row counts as in use: a row is shown rather than hidden.
func (d *Deps) ItemsInUse(ctx context.Context) map[string]bool {
	out := make(map[string]bool, len(itemsUsageProbes))
	var (
		u   data.ItemToolsUsage
		err error
		ok  bool
	)
	if d != nil && d.Db != nil {
		u, err = data.NewItemsUsageRepo(d.Db).InUse(ctx)
		ok = err == nil
		if err != nil {
			logging.L().Debugf("items rows: usage read failed, showing every row: %v", err)
		}
	}
	for key, probe := range itemsUsageProbes {
		out[key] = !ok || probe(u)
	}
	return out
}
