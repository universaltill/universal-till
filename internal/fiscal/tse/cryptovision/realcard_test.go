//go:build tsecryptovision

package cryptovision_test

import (
	"os"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/tse/conformance"
	cv "github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision"
)

// TestConformance_RealDeveloperTSE runs the device conformance suite against a
// real cryptovision developer/engineering-sample TSE. It is skipped unless
// TSE_CONFORMANCE_PATH names the mounted card (directory or TSE-IO.bin).
//
// NEVER point it at a production TSE: initialisation tests are single-use and
// a production card cannot be reset (ADR-0229 Decision 6).
//
// Optional env: TSE_CONFORMANCE_FRESH=1 (card in transport state),
// TSE_CONFORMANCE_ADMIN_PIN / _TIMEADMIN_PIN (8 chars) for a card that is
// already set up, TSE_CONFORMANCE_IOMODE=create|create+7680 for the Android workaround.
func TestConformance_RealDeveloperTSE(t *testing.T) {
	path := os.Getenv("TSE_CONFORMANCE_PATH")
	if path == "" {
		t.Skip("TSE_CONFORMANCE_PATH not set: no real developer TSE")
	}
	cfg := cv.Config{}
	// TSE_CONFORMANCE_IOMODE: direct (default) | create | create+7680.
	switch m := os.Getenv("TSE_CONFORMANCE_IOMODE"); m {
	case "", "direct":
	case "create":
		cfg.IOMode = cv.IOCreate
	case "create+7680":
		cfg.IOMode, cfg.IOSize = cv.IOCreate, 7680
	default:
		t.Fatalf("TSE_CONFORMANCE_IOMODE=%q: want direct, create or create+7680", m)
	}
	drv := cv.New(cfg)
	conformance.RunDevice(t, func(t *testing.T) *conformance.Subject {
		return &conformance.Subject{
			Device: drv, Path: path, Fresh: os.Getenv("TSE_CONFORMANCE_FRESH") == "1",
			Reopen: func(t *testing.T) {
				t.Helper()
				if err := drv.Open(t.Context(), path); err != nil {
					t.Fatalf("reopen: %v", err)
				}
				t.Cleanup(func() { _ = drv.Close() })
			},
			AdminPIN:     conformance.NewPIN(envOr("TSE_CONFORMANCE_ADMIN_PIN", "12345678")),
			TimeAdminPIN: conformance.NewPIN(envOr("TSE_CONFORMANCE_TIMEADMIN_PIN", "87654321")),
			AdminPUK:     conformance.NewPIN(envOr("TSE_CONFORMANCE_ADMIN_PUK", "1234567890")),
			TimeAdminPUK: conformance.NewPIN(envOr("TSE_CONFORMANCE_TIMEADMIN_PUK", "0987654321")),
		}
	})
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
