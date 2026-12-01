// Package pluginchangenotice keeps the till's list of "an important plugin
// setting was changed" notices (ADR-0214 Decision 3, ut-docs#7435).
//
// A plugin manifest may mark a setting `notify_on_change`. When such a setting
// changes (applied from the cloud, or edited on this till) the till records a
// notice here; the Plugins page and that plugin's settings page show it until
// the operator dismisses it. A notice holds the plugin id, the setting key,
// where the change came from and when. Never a value: not the new one, not the
// old one, not a mask of either.
//
// The list lives in one local settings row (SettingKey), like
// restoredsecrets: not a registry setting, so it is never reported to the
// cloud and never travels in LAN sync. It is capped at MaxItems (the oldest is
// dropped) so a noisy plugin cannot grow it without bound.
package pluginchangenotice

import (
	"context"
	"encoding/json"
	"sort"
	"sync"
	"time"
)

const (
	// SettingKey holds the JSON list of Item (oldest first).
	SettingKey = "plugins.change_notices"
	// MaxItems bounds the stored list; the oldest notice is dropped first.
	MaxItems = 20

	// OriginCloud and OriginTill say where a change came from.
	OriginCloud = "cloud"
	OriginTill  = "till"
)

// Item is one notice. No value, ever.
type Item struct {
	PluginID string `json:"plugin_id"`
	Key      string `json:"key"`
	Origin   string `json:"origin"`
	// At is the RFC 3339 UTC time the till recorded the change.
	At string `json:"at"`
}

// Store is the settings store (data.SettingsRepo satisfies it).
type Store interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string) error
}

// Service reads and maintains the list.
type Service struct {
	Store Store
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// mu serialises the read-modify-write of the one settings row. The till is a
// single process, so a package mutex is enough.
var mu sync.Mutex

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) load(ctx context.Context) ([]Item, error) {
	raw, ok, err := s.Store.Get(ctx, SettingKey)
	if err != nil || !ok || raw == "" {
		return nil, err
	}
	var items []Item
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, nil // unreadable list: show nothing rather than guess
	}
	return items, nil
}

func (s *Service) save(ctx context.Context, items []Item) error {
	if items == nil {
		items = []Item{}
	}
	b, err := json.Marshal(items)
	if err != nil {
		return err
	}
	return s.Store.Set(ctx, SettingKey, string(b))
}

// Add records that keys of pluginID changed from origin. A key already listed
// for the plugin is replaced by the newer notice (one line per setting).
func (s *Service) Add(ctx context.Context, pluginID string, keys []string, origin string) error {
	if pluginID == "" || len(keys) == 0 {
		return nil
	}
	if origin != OriginCloud {
		origin = OriginTill
	}
	mu.Lock()
	defer mu.Unlock()
	items, err := s.load(ctx)
	if err != nil {
		return err
	}
	at := s.now().Format(time.RFC3339)
	sorted := append([]string(nil), keys...)
	sort.Strings(sorted)
	for _, k := range sorted {
		kept := items[:0:0]
		for _, it := range items {
			if it.PluginID != pluginID || it.Key != k {
				kept = append(kept, it)
			}
		}
		items = append(kept, Item{PluginID: pluginID, Key: k, Origin: origin, At: at})
	}
	if len(items) > MaxItems {
		items = items[len(items)-MaxItems:]
	}
	return s.save(ctx, items)
}

// Current returns the notices, newest first. pluginID "" means every plugin.
func (s *Service) Current(ctx context.Context, pluginID string) ([]Item, error) {
	mu.Lock()
	defer mu.Unlock()
	items, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	var out []Item
	for i := len(items) - 1; i >= 0; i-- {
		if pluginID == "" || items[i].PluginID == pluginID {
			out = append(out, items[i])
		}
	}
	return out, nil
}

// Dismiss removes the notices of pluginID ("" removes every notice).
func (s *Service) Dismiss(ctx context.Context, pluginID string) error {
	mu.Lock()
	defer mu.Unlock()
	items, err := s.load(ctx)
	if err != nil {
		return err
	}
	var kept []Item
	if pluginID != "" {
		for _, it := range items {
			if it.PluginID != pluginID {
				kept = append(kept, it)
			}
		}
	}
	return s.save(ctx, kept)
}
