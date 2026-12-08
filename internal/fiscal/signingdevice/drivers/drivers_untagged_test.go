//go:build !tsecryptovision && !tsesim

package drivers_test

import (
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	_ "github.com/universaltill/universal-till/internal/fiscal/signingdevice/drivers"
)

// Test 8 (tag leg): with no tag the registry is empty, so hardware_tse is
// not selectable.
func TestRegistry_EmptyWithoutTags(t *testing.T) {
	if d := signingdevice.Drivers(); len(d) != 0 {
		t.Fatalf("drivers = %v, want none", d)
	}
}
