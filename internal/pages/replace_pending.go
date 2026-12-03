package pages

import (
	"sync"
	"time"
)

// replacePending is the main till's short memory of "this device just replaced
// that till row" (ut-docs#7087). It lets the same device's approved retry be
// accepted after a failed join, and lets that device undo the replace
// (POST /api/sync/enroll/withdraw) without deleting the row. In memory and
// bounded on purpose: lost on a restart the till behaves as it did before
// (the name frees after replaceLiveWindow, or a manager revokes) — the fail
// closed direction, so no migration.
const (
	replacePendingMax = 64
	replacePendingTTL = 24 * time.Hour
)

type replacePendingEntry struct {
	deviceID     string
	at           time.Time
	prevLastSeen string // tills.last_seen_at before the first replace; "" = none
	prevDeviceID string // tills.device_id before the first replace; "" = none
}

type replacePendingStore struct {
	mu sync.Mutex
	m  map[string]replacePendingEntry
}

var replacePending = &replacePendingStore{}

// dropExpired removes entries older than the TTL. Caller holds mu.
func (s *replacePendingStore) dropExpired(now time.Time) {
	for id, e := range s.m {
		if now.Sub(e.at) > replacePendingTTL {
			delete(s.m, id)
		}
	}
}

// put records (or refreshes) the marker for a till. At most replacePendingMax
// entries: the oldest is evicted when full.
func (s *replacePendingStore) put(tillID, deviceID, prevLastSeen, prevDeviceID string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]replacePendingEntry{}
	}
	s.dropExpired(time.Now())
	if _, exists := s.m[tillID]; !exists {
		for len(s.m) >= replacePendingMax {
			oldest, oldestAt := "", time.Time{}
			for id, e := range s.m {
				if oldest == "" || e.at.Before(oldestAt) {
					oldest, oldestAt = id, e.at
				}
			}
			delete(s.m, oldest)
		}
	}
	s.m[tillID] = replacePendingEntry{deviceID: deviceID, at: at, prevLastSeen: prevLastSeen, prevDeviceID: prevDeviceID}
}

// get returns the marker younger than the TTL.
func (s *replacePendingStore) get(tillID string, now time.Time) (replacePendingEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropExpired(now)
	e, ok := s.m[tillID]
	return e, ok
}

func (s *replacePendingStore) del(tillID string) {
	s.mu.Lock()
	delete(s.m, tillID)
	s.mu.Unlock()
}
