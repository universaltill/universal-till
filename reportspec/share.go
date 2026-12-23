package reportspec

import (
	"errors"
	"fmt"
)

// ErrNotShareable: a spec filters on a value that belongs to one shop.
var ErrNotShareable = errors.New("report cannot be shared")

// shareableFilterDims is the fixed vocabulary a definition that leaves one
// shop (a report plugin, the public library) may filter on (ADR-0175 §13.10,
// ADR-0280). Every other filterable dimension holds a shop's own ids or
// names (items, categories, tills, staff, locations, payment methods).
var shareableFilterDims = map[string]bool{"weekday": true}

// Shareable reports whether s may leave the shop that made it: every filter
// must be on the fixed vocabulary. The error names the first offending
// dimension.
func (s Spec) Shareable() error {
	for _, f := range s.Filters {
		if !shareableFilterDims[f.Dim] {
			return fmt.Errorf("%w: filter on %s", ErrNotShareable, short(f.Dim))
		}
	}
	return nil
}
