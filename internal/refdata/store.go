package refdata

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// MaxCountryPacks: country packs kept besides the base pack and the pinned
// shop-country pack (least recently used go first). Contract: a pack is at
// most 10 MiB, so the worst case is 8 x 10 MiB + shop country + base = ~100 MiB;
// real packs are far smaller.
const MaxCountryPacks = 8

// MissingTTL: how long a country with no pack (404, not in the manifest) stays
// free text without asking the cloud again.
const MissingTTL = 24 * time.Hour

// Installed is one pack on disk.
type Installed struct {
	SHA256      string    `json:"sha256"`
	Version     string    `json:"version"`
	Size        int64     `json:"size"`
	InstalledAt time.Time `json:"installed_at"`
	UsedAt      time.Time `json:"used_at"`
}

// State is what the till remembers between runs (a small JSON file next to the
// packs; no secrets).
type State struct {
	ManifestETag string               `json:"manifest_etag,omitempty"`
	ManifestAt   time.Time            `json:"manifest_at,omitempty"`
	Manifest     *Manifest            `json:"manifest,omitempty"`
	Installed    map[string]Installed `json:"installed"`
	// Missing remembers a country the cloud has no pack for (until the time).
	Missing map[string]time.Time `json:"missing,omitempty"`
}

// Store is the bounded pack cache under one directory (paths.Data("refdata")).
type Store struct {
	Dir string
	mu  sync.Mutex
}

func (s *Store) statePath() string { return filepath.Join(s.Dir, "state.json") }

// FileName is a pack's file name: base.db, GB.db.
func FileName(id string) string { return strings.ToUpper(strings.ReplaceAll(id, "/", "_")) + ".db" }

// PackPath is where an installed pack lives (it may not exist).
func (s *Store) PackPath(id string) string {
	if strings.EqualFold(id, "base") {
		return filepath.Join(s.Dir, "base.db")
	}
	return filepath.Join(s.Dir, FileName(id))
}

// DownloadPath is the partial file of a pack download.
func (s *Store) DownloadPath(id string) string {
	return filepath.Join(s.Dir, "dl", FileName(id)+".gz.part")
}

func key(id string) string {
	if strings.EqualFold(id, "base") {
		return "base"
	}
	return strings.ToUpper(id)
}

// Load reads the state (an empty one when there is none or it is unreadable).
func (s *Store) Load() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

func (s *Store) load() State {
	var st State
	if b, err := os.ReadFile(s.statePath()); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	if st.Installed == nil {
		st.Installed = map[string]Installed{}
	}
	return st
}

func (s *Store) save(st State) error {
	if err := os.MkdirAll(filepath.Join(s.Dir, "dl"), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp := s.statePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.statePath())
}

// Update applies fn to the state and saves it.
func (s *Store) Update(fn func(*State)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.load()
	fn(&st)
	return s.save(st)
}

// Available reports whether a pack is installed and its file exists.
func (s *Store) Available(id string) bool {
	st := s.Load()
	if _, ok := st.Installed[key(id)]; !ok {
		return false
	}
	_, err := os.Stat(s.PackPath(id))
	return err == nil
}

// Touch records a use of a pack (the LRU clock). Cheap; called when a form reads it.
func (s *Store) Touch(id string, now time.Time) {
	_ = s.Update(func(st *State) {
		if in, ok := st.Installed[key(id)]; ok && now.Sub(in.UsedAt) > time.Hour {
			in.UsedAt = now
			st.Installed[key(id)] = in
		}
	})
}

// IsMissing reports whether the cloud is known to have no pack for cc right now.
func (s *Store) IsMissing(cc string, now time.Time) bool {
	until, ok := s.Load().Missing[key(cc)]
	return ok && now.Before(until)
}

// MarkMissing remembers for MissingTTL that cc has no pack.
func (s *Store) MarkMissing(cc string, now time.Time) {
	_ = s.Update(func(st *State) {
		if st.Missing == nil {
			st.Missing = map[string]time.Time{}
		}
		for k, until := range st.Missing {
			if !now.Before(until) {
				delete(st.Missing, k)
			}
		}
		st.Missing[key(cc)] = now.Add(MissingTTL)
	})
}

// Install moves a verified file into place atomically and records it, then
// evicts the least recently used country packs beyond MaxCountryPacks. Never
// evicted: base, the pinned country (the shop's, not counted in the cap), the
// countries in keep and the pack just installed.
func (s *Store) Install(id, tmpFile string, p Pack, version string, now time.Time, pinned string, keep ...string) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	reader.Release(s.PackPath(id)) // an open handle blocks the replace on Windows
	if err := os.Rename(tmpFile, s.PackPath(id)); err != nil {
		return err
	}
	return s.Update(func(st *State) {
		st.Installed[key(id)] = Installed{SHA256: p.SHA256, Version: version, Size: p.Size, InstalledAt: now, UsedAt: now}
		delete(st.Missing, key(id))
		protected := map[string]bool{key(id): true}
		if pinned != "" {
			protected[key(pinned)] = true
		}
		for _, k := range keep {
			protected[key(k)] = true
		}
		var countries []string
		for k := range st.Installed {
			if k != "base" && !(pinned != "" && k == key(pinned)) {
				countries = append(countries, k)
			}
		}
		sort.Slice(countries, func(i, j int) bool {
			return st.Installed[countries[i]].UsedAt.Before(st.Installed[countries[j]].UsedAt)
		})
		for len(countries) > MaxCountryPacks {
			victim := ""
			for _, k := range countries {
				if !protected[k] {
					victim = k
					break
				}
			}
			if victim == "" {
				break
			}
			reader.Release(s.PackPath(victim))
			_ = os.Remove(s.PackPath(victim))
			delete(st.Installed, victim)
			next := countries[:0]
			for _, k := range countries {
				if k != victim {
					next = append(next, k)
				}
			}
			countries = next
		}
	})
}
