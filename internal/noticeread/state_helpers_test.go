package noticeread

import "strconv"

// Test helpers: the state as settings values, and settings laid over a state.

// KV renders the state as settings values.
func (s State) KV() map[string]string {
	return map[string]string{
		KeyReadCheckinVersion: s.ReadCheckinVersion, KeyReadDetailsVersion: s.ReadDetailsVersion,
		KeyReadScreenVersion: s.ReadScreenVersion, KeyReadLocale: s.Locale, KeyReadAt: s.ReadAt,
		KeyReadSurface: s.Surface, KeyReadBy: s.ReadBy, KeyReadAppVersion: s.AppVersion,
		KeyReadDeviceID: s.DeviceID, KeyPromptFor: s.PromptFor, KeyFirstShownAt: s.FirstShownAt,
		KeyShownCount: strconv.Itoa(s.ShownCount), KeyPostponedCount: strconv.Itoa(s.PostponedCount),
		KeyLastPostponedAt: fmtTime(s.LastPostponedAt), KeyLastPromptAt: fmtTime(s.LastPromptAt),
		KeyPostponedUntil: fmtTime(s.PostponedUntil),
	}
}

// Apply returns s with the given settings values laid over it.
func (s State) Apply(kv map[string]string) State {
	base := s.KV()
	return fromGetter(func(k string) string {
		if v, ok := kv[k]; ok {
			return v
		}
		return base[k]
	})
}
