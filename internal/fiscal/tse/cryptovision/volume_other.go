//go:build tsecryptovision && !linux && !darwin && !windows

package cryptovision

import (
	"context"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

type emptySource struct{}

func (emptySource) Volumes(context.Context) ([]Volume, error) { return nil, nil }

func platformSource() VolumeSource { return emptySource{} }

// PlatformDefaults returns the per-OS Config defaults.
func PlatformDefaults() Config { return Config{} }

func osClassify(error) (tse.Kind, bool) { return "", false }
