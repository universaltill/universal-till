package reportspec

import "time"

// Resolve is ResolveWeek for a Monday week, the only week the engine knew
// before ut-docs#8933. The tests written then keep calling it, so they still
// pin the Monday behaviour unchanged.
func Resolve(preset, from, to string, now time.Time, loc *time.Location, assumed bool) (Window, error) {
	return ResolveWeek(preset, from, to, now, loc, assumed, 0)
}
