// Package shopoverrides is the shop's own deviations from its shop type
// (ADR-0254 decision 1, ut-docs#8123). Only deviations are stored, in one
// shop-wide setting (Key, shop. prefix: written on the main till and synced
// to additional tills with the admin bundle). Effective = override, else the
// baseline the shop type gave (the ledger's seeded map), else the registry
// default. It is a leaf package (no internal imports) so the settings
// repository, the pages and the shop-type code share one definition.
package shopoverrides

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// Key is the shop-wide setting holding the overrides document.
	Key = "shop.overrides"
	// MigratedKey marks the one-time migration from the ledger and the old
	// Menu keys (ADR-0254 decision 9).
	MigratedKey = "shop.overrides_migrated"
	// LedgerKey is the ledger setting (the baseline); the same name as
	// shoptemplate.LedgerKey, kept here so this package stays a leaf.
	LedgerKey = "shop.template_applied"

	// Kinds.
	KindSetting = "setting"
	KindMenu    = "menu"

	// Menu tile states.
	TileHidden = "hidden" // the shop hid a tile that is shown by default
	TileShown  = "shown"  // the shop brought back a tile a type or plugin hides

	MaxEntries  = 300
	MaxValueLen = 256
	docVersion  = 1
)

// The keys a shop type may default, and the shop may therefore override
// (ADR-0254 decision 3), are the registry's `template_default` keys
// (internal/data registers them at start-up; this package is a leaf and cannot
// import the registry). Never a payments, tax, staff, PIN or token key.
var (
	tdMu            sync.RWMutex
	templateDefault = map[string]bool{}
)

// RegisterTemplateDefaultKeys replaces the set of overridable keys.
func RegisterTemplateDefaultKeys(keys []string) {
	tdMu.Lock()
	defer tdMu.Unlock()
	templateDefault = make(map[string]bool, len(keys))
	for _, k := range keys {
		templateDefault[k] = true
	}
}

// IsTemplateDefault reports whether key can carry an override.
func IsTemplateDefault(key string) bool {
	tdMu.RLock()
	defer tdMu.RUnlock()
	return templateDefault[key]
}

// TemplateDefaultKeys lists the flagged keys, sorted.
func TemplateDefaultKeys() []string {
	tdMu.RLock()
	defer tdMu.RUnlock()
	out := make([]string, 0, len(templateDefault))
	for k := range templateDefault {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Entry is one override.
type Entry struct {
	V  string `json:"v"`
	At string `json:"at,omitempty"`
}

// Doc is the stored document: {"v":1,"o":{"<kind>:<key>":{"v":..,"at":..}}}.
type Doc struct {
	V int              `json:"v"`
	O map[string]Entry `json:"o"`
}

// ErrTooMany is returned when a new entry would pass MaxEntries.
var ErrTooMany = errors.New("shopoverrides: too many overrides")

// Parse reads the stored value; garbage or empty is an empty document (a
// malformed value overrides nothing rather than failing the Menu).
func Parse(raw string) Doc {
	d := Doc{V: docVersion, O: map[string]Entry{}}
	if strings.TrimSpace(raw) == "" {
		return d
	}
	var in Doc
	if err := json.Unmarshal([]byte(raw), &in); err != nil || in.V != docVersion {
		return d
	}
	for k, e := range in.O {
		if validID(k) && len(e.V) <= MaxValueLen {
			d.O[k] = e
		}
	}
	return d
}

func validID(id string) bool {
	kind, key, ok := strings.Cut(id, ":")
	return ok && key != "" && (kind == KindSetting || kind == KindMenu)
}

// ID is the document key of an override.
func ID(kind, key string) string { return kind + ":" + key }

// Encode is the stored JSON; an empty document encodes to "" so a shop with
// no deviation stores nothing. Keys are sorted by encoding/json.
func (d Doc) Encode() string {
	if len(d.O) == 0 {
		return ""
	}
	d.V = docVersion
	b, _ := json.Marshal(d)
	return string(b)
}

// Len is the number of overrides.
func (d Doc) Len() int { return len(d.O) }

// Get returns the override of kind/key.
func (d Doc) Get(kind, key string) (string, bool) {
	e, ok := d.O[ID(kind, key)]
	return e.V, ok
}

// Set stores an override (replacing one for the same row). A value over
// MaxValueLen is refused by truncation-free rejection.
func (d *Doc) Set(kind, key, value string, now time.Time) error {
	if key == "" || len(value) > MaxValueLen || (kind != KindSetting && kind != KindMenu) {
		return errors.New("shopoverrides: invalid override")
	}
	if d.O == nil {
		d.O = map[string]Entry{}
	}
	id := ID(kind, key)
	if _, exists := d.O[id]; !exists && len(d.O) >= MaxEntries {
		return ErrTooMany
	}
	d.O[id] = Entry{V: value, At: now.UTC().Format(time.RFC3339)}
	return nil
}

// Clear removes the override of kind/key; reports whether one existed.
func (d *Doc) Clear(kind, key string) bool {
	id := ID(kind, key)
	_, ok := d.O[id]
	delete(d.O, id)
	return ok
}

// Tiles returns the Menu tile keys carrying the given state (TileHidden or
// TileShown).
func (d Doc) Tiles(state string) map[string]bool {
	out := map[string]bool{}
	for id, e := range d.O {
		if kind, key, _ := strings.Cut(id, ":"); kind == KindMenu && e.V == state {
			out[key] = true
		}
	}
	return out
}

// Keys returns the ids of one kind, sorted.
func (d Doc) Keys(kind string) []string {
	var out []string
	for id := range d.O {
		if k, key, _ := strings.Cut(id, ":"); k == kind {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// Effective is the value a shop runs with: its override, else the baseline
// the shop type gave it, else the registry default.
func Effective(d Doc, baseline map[string]string, key, registryDefault string) string {
	if v, ok := d.Get(KindSetting, key); ok {
		return v
	}
	if v, ok := baseline[key]; ok && v != "" {
		return v
	}
	return registryDefault
}

// LedgerSeeded reads the baseline (the ledger's seeded map) from the stored
// ledger JSON; empty for no or an unreadable ledger.
func LedgerSeeded(rawLedger string) (map[string]string, bool) {
	if strings.TrimSpace(rawLedger) == "" {
		return nil, false
	}
	var l struct {
		Seeded map[string]string `json:"seeded"`
	}
	if err := json.Unmarshal([]byte(rawLedger), &l); err != nil {
		return nil, false
	}
	if l.Seeded == nil {
		l.Seeded = map[string]string{}
	}
	return l.Seeded, true
}

// ApplyValueChanges updates the document for changed flagged settings: a
// new value that differs from the baseline becomes (or stays) an override; a
// value equal to the baseline (or empty: back to the default) removes it. A
// shop with no ledger (legacy, ADR-0190 decision 9) gets no value overrides.
// Reports whether the document changed.
func ApplyValueChanges(d *Doc, haveLedger bool, baseline, newValues map[string]string, now time.Time) bool {
	if !haveLedger {
		return false
	}
	changed := false
	for k, v := range newValues {
		if !IsTemplateDefault(k) {
			continue
		}
		if v == "" || v == baseline[k] {
			if d.Clear(KindSetting, k) {
				changed = true
			}
			continue
		}
		if cur, ok := d.Get(KindSetting, k); ok && cur == v {
			continue
		}
		if err := d.Set(KindSetting, k, v, now); err == nil {
			changed = true
		}
	}
	return changed
}
