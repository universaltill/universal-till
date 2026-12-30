package app

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

func TestReleaseSeededKiosk(t *testing.T) {
	for _, tt := range []struct {
		name, mode, want string
		seeded, chosen   bool
	}{
		{"installer's kiosk is released", "kiosk", "maximized", true, false},
		{"a person's kiosk stays", "kiosk", "kiosk", true, true},
		{"kiosk without the installer's mark stays", "kiosk", "kiosk", false, false},
		{"another mode stays", "fullscreen", "fullscreen", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, database := context.Background(), openProvisionTestDB(t)
			repo := data.NewSettingsRepo(database.DB)
			if err := repo.Set(ctx, common.KeyWindowMode, tt.mode); err != nil {
				t.Fatal(err)
			}
			if tt.seeded {
				if err := repo.Set(ctx, desktopWindowDefaultsProvisionedKey, "2026-12-01T00:00:00Z"); err != nil {
					t.Fatal(err)
				}
			}
			if tt.chosen {
				if err := data.NewPOSRepo(database.DB).InsertAudit(ctx, nil, "system", "settings", common.KeyWindowMode,
					"window_mode_changed", map[string]any{"mode": "kiosk"}, "2026-12-02T00:00:00Z", ""); err != nil {
					t.Fatal(err)
				}
			}
			if err := releaseSeededKiosk(ctx, database.DB); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := repo.Get(ctx, common.KeyWindowMode); got != tt.want {
				t.Errorf("mode = %q, want %q", got, tt.want)
			}
		})
	}
}
