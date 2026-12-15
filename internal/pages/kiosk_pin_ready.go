package pages

import (
	"context"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/kiosk"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// kioskPinReadyFrom: true only when setup finished AND an active
// manager/admin/super_admin has a PIN. Any read error means false, so the
// Android shell fails safe to "unpinned" (ut-docs#8000).
func kioskPinReadyFrom(setupDone string, setupErr error, users []data.UserRow, usersErr error) bool {
	if setupErr != nil || usersErr != nil || setupDone != "true" {
		return false
	}
	for _, u := range users {
		if u.IsActive && u.PinHash != "" && (auth.User{Role: u.Role}).IsManager() {
			return true
		}
	}
	return false
}

// kioskPinReadyNow reads the live state, never cached. A nil Deps, Settings
// or Db means false.
func kioskPinReadyNow(ctx context.Context, d *common.Deps) bool {
	if d == nil || d.Settings == nil || d.Db == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	done, _, err := d.Settings.Get(ctx, "setup.completed")
	users, uerr := data.NewAuthRepo(d.Db).ListActiveUsersWithPIN(ctx)
	return kioskPinReadyFrom(done, err, users, uerr)
}

// wireKioskPinReady registers the reader the Android shell calls through
// mobile.KioskPinReady.
func wireKioskPinReady(d *common.Deps) {
	f := func() bool { return kioskPinReadyNow(context.Background(), d) }
	kiosk.PinReadyProvider.Store(&f)
}
