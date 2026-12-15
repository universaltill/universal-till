//go:build tsecryptovision

package drivers

import (
	"context"
	"strconv"
	"strings"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
	"github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision" // core-neutral:allow ADR-0229 the one place core names the vendor driver, behind the tsecryptovision tag
)

// Till-local, non-secret driver settings (design 2.3).
const (
	SettingPath      = "fiscal.signing_device.path"
	SettingIOMode    = "fiscal.signing_device.io_mode"
	SettingMaxResult = "fiscal.signing_device.max_result"
)

func init() {
	signingdevice.Register("cryptovision", func(s signingdevice.Settings) (tse.Device, signingdevice.VolumeLocator, error) { // core-neutral:allow ADR-0229 vendor driver registration behind the tsecryptovision tag; moves with #7471
		cfg := cryptovision.PlatformDefaults()
		switch strings.TrimSpace(s.Get(SettingIOMode)) {
		case "direct":
			cfg.IOMode, cfg.IOSize = cryptovision.IODirect, 0
		case "create":
			cfg.IOMode, cfg.IOSize = cryptovision.IOCreate, 0
		case "create+7680": // Android 11/12 chunked profile (ioSize only valid in create mode)
			cfg.IOMode, cfg.IOSize = cryptovision.IOCreate, 7680
		}
		if n, err := strconv.Atoi(strings.TrimSpace(s.Get(SettingMaxResult))); err == nil && n > 0 && n <= 0xFFFF {
			cfg.MaxResult = uint16(n)
		}
		var loc signingdevice.VolumeLocator = cryptovision.Locator()
		if p := strings.TrimSpace(s.Get(SettingPath)); p != "" {
			// A manual override (headless Pi with a fixed mount point) skips discovery.
			loc = fixedPath(p)
		}
		return cryptovision.New(cfg), loc, nil
	})
}

type fixedPath string

func (p fixedPath) Locate(context.Context, string) (signingdevice.Volume, error) {
	return signingdevice.Volume{ID: "manual", Path: string(p)}, nil
}
