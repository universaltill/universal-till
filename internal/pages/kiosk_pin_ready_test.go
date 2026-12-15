package pages

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/kiosk"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8000: the Android shell pins the self-order screen only when a
// manager can unpin it again.

func TestKioskPinReadyFrom(t *testing.T) {
	mgr := data.UserRow{Role: "manager", PinHash: "h", IsActive: true}
	with := func(u data.UserRow, mut func(*data.UserRow)) data.UserRow { mut(&u); return u }
	boom := errors.New("boom")
	cases := []struct {
		name     string
		setup    string
		setupErr error
		users    []data.UserRow
		usersErr error
		want     bool
	}{
		{"setup unset", "", nil, []data.UserRow{mgr}, nil, false},
		{"setup false", "false", nil, []data.UserRow{mgr}, nil, false},
		{"setup read error", "true", boom, []data.UserRow{mgr}, nil, false},
		{"users read error", "true", nil, []data.UserRow{mgr}, boom, false},
		{"no users", "true", nil, nil, nil, false},
		{"cashier only", "true", nil, []data.UserRow{{Role: "cashier", PinHash: "h", IsActive: true}}, nil, false},
		{"kiosk user ignored", "true", nil, []data.UserRow{{ID: "kiosk", Role: "cashier", PinHash: "h", IsActive: true}}, nil, false},
		{"inactive manager", "true", nil, []data.UserRow{with(mgr, func(u *data.UserRow) { u.IsActive = false })}, nil, false},
		{"manager without PIN", "true", nil, []data.UserRow{with(mgr, func(u *data.UserRow) { u.PinHash = "" })}, nil, false},
		{"manager", "true", nil, []data.UserRow{mgr}, nil, true},
		{"admin", "true", nil, []data.UserRow{with(mgr, func(u *data.UserRow) { u.Role = "admin" })}, nil, true},
		{"super_admin", "true", nil, []data.UserRow{with(mgr, func(u *data.UserRow) { u.Role = "super_admin" })}, nil, true},
		{"cashier then manager", "true", nil, []data.UserRow{{Role: "cashier", PinHash: "h", IsActive: true}, mgr}, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := kioskPinReadyFrom(c.setup, c.setupErr, c.users, c.usersErr); got != c.want {
				t.Fatalf("kioskPinReadyFrom = %v, want %v", got, c.want)
			}
		})
	}
}

func TestKioskPinReadyNow_NilDeps(t *testing.T) {
	if kioskPinReadyNow(t.Context(), nil) {
		t.Fatal("nil Deps must be not ready")
	}
}

// The provider reads live: no restart between setup finishing, a manager PIN
// appearing and that manager being switched off.
func TestWireKioskPinReady_TracksLiveState(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	t.Cleanup(func() { kiosk.PinReadyProvider.Store(nil) })
	wireKioskPinReady(dp)
	f := kiosk.PinReadyProvider.Load()
	if f == nil {
		t.Fatal("provider not registered")
	}
	ready := func() bool { return (*f)() }
	if ready() {
		t.Fatal("fresh till must be not ready")
	}
	if err := dp.Settings.Set(t.Context(), "setup.completed", "true"); err != nil {
		t.Fatal(err)
	}
	if ready() {
		t.Fatal("setup done but no manager PIN must be not ready")
	}
	repo := data.NewAuthRepo(d.DB)
	id, err := repo.CreateUser(t.Context(), "mgr8000", "Manager", "manager")
	if err != nil {
		t.Fatal(err)
	}
	if ready() {
		t.Fatal("manager without PIN must be not ready")
	}
	if err := repo.SetUserPIN(t.Context(), id, "hash"); err != nil {
		t.Fatal(err)
	}
	if !ready() {
		t.Fatal("setup done + manager PIN must be ready")
	}
	if err := repo.SetUserActive(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	if ready() {
		t.Fatal("deactivated manager must be not ready")
	}
}

// Init must register the provider: without it mobile.KioskPinReady stays
// false for ever and a set-up kiosk is never pinned (tester, ut-docs#8000).
func TestInit_RegistersKioskPinReadyProvider(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	chdirRoot(t)
	paths.Init(t.TempDir())
	d := &db.DB{DB: openPagesTestDB(t)}
	defer d.Close()
	cfg := &config.Config{Theme: "default"}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	pm, err := plugins.Init(ctx, cfg, d.DB)
	if err != nil {
		t.Fatalf("plugins.Init: %v", err)
	}
	kiosk.PinReadyProvider.Store(nil)
	t.Cleanup(func() { kiosk.PinReadyProvider.Store(nil) })
	var wg sync.WaitGroup
	_, _ = Init(ctx, ctx, cfg, pm, d.DB, nil, &wg)
	t.Cleanup(func() { httpx.InitRailVisibility(nil) })
	if kiosk.PinReadyProvider.Load() == nil {
		t.Fatal("pages.Init did not register kiosk.PinReadyProvider")
	}
}
