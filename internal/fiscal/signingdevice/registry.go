// Package signingdevice owns the hardware signing device. This file is the
// vendor-neutral registry; an empty registry (every release build) means no
// driver is selectable.
package signingdevice

import (
	"context"
	"sort"
	"sync"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// Settings reads till-local driver settings.
type Settings interface {
	Get(key string) string
}

// Volume is a located card volume.
type Volume struct{ ID, Path string }

// VolumeLocator finds the card volume; want is a persisted volume ID ("" =
// none chosen).
type VolumeLocator interface {
	Locate(ctx context.Context, want string) (Volume, error)
}

// Factory builds a driver and its locator from settings.
type Factory func(Settings) (tse.Device, VolumeLocator, error)

var (
	mu      sync.RWMutex
	drivers = map[string]Factory{}
)

// Drivers lists the registered driver names, sorted.
func Drivers() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(drivers))
	for n := range drivers {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Lookup returns the factory registered under name.
func Lookup(name string) (Factory, bool) {
	mu.RLock()
	defer mu.RUnlock()
	f, ok := drivers[name]
	return f, ok
}
