package offsitebackup

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// seedShopA fills every off-site row (and a sealed pending file) as shop st_A
// left them, with the marker naming st_A (ut-docs#7211 B).
func seedShopA(t *testing.T, e *tillEnv) string {
	t.Helper()
	ctx := context.Background()
	if err := os.MkdirAll(e.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sealed := filepath.Join(e.dir, "offsite-A.utbk")
	if err := os.WriteFile(sealed, []byte("sealed"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range data.OffsiteBackupKeys {
		if err := e.set.Set(ctx, k, "1"); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{
		data.OffsiteKeyInCloudKey: data.OffsiteKeyInCloudOn, data.OffsiteLinkCopyKey: "yes",
		data.OffsitePendingFileKey: "offsite-A.utbk", data.OffsiteStoreIDKey: "st_A",
	} {
		if err := e.set.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	return sealed
}

func TestForgetOtherStore_ClearsEveryRowWhenStoreChanged(t *testing.T) {
	e := newTill(t)
	sealed := seedShopA(t, e)
	e.up.StoreID = func() string { return "st_B" }
	if !e.up.ForgetOtherStore(context.Background()) {
		t.Fatal("ForgetOtherStore = false, want true when the live store is st_B and the marker is st_A")
	}
	for _, k := range data.OffsiteBackupKeys {
		if k == data.OffsiteStoreIDKey {
			continue
		}
		if v := e.get(k); v != "" {
			t.Errorf("%s = %q, want it cleared", k, v)
		}
	}
	if got := e.get(data.OffsiteStoreIDKey); got != "st_B" {
		t.Errorf("store marker = %q, want st_B", got)
	}
	if _, err := os.Stat(sealed); !os.IsNotExist(err) {
		t.Errorf("sealed pending file still there: %v", err)
	}
}

func TestForgetOtherStore_SameStoreKeepsEverything(t *testing.T) {
	e := newTill(t)
	seedShopA(t, e)
	e.up.StoreID = func() string { return "st_A" }
	if e.up.ForgetOtherStore(context.Background()) {
		t.Fatal("ForgetOtherStore = true for the same store, want false")
	}
	if got := e.get(data.OffsiteCopyHeldKey); got != "1" {
		t.Errorf("copy_held = %q, want 1 kept", got)
	}
	if got := e.get(data.OffsiteKeyInCloudKey); got != "on" {
		t.Errorf("key_in_cloud = %q, want on kept", got)
	}
}

func TestForgetOtherStore_EmptyMarkerAdoptsWithoutClearing(t *testing.T) {
	e := newTill(t) // newTill sets key_in_cloud=on, no marker, live st_1
	if e.up.ForgetOtherStore(context.Background()) {
		t.Fatal("ForgetOtherStore = true with no marker, want false (adopt)")
	}
	if got := e.get(data.OffsiteStoreIDKey); got != "st_1" {
		t.Errorf("marker = %q, want st_1 adopted", got)
	}
	if got := e.get(data.OffsiteKeyInCloudKey); got != "on" {
		t.Errorf("key_in_cloud = %q, want on kept", got)
	}
}

func TestForgetOtherStore_UnpairedDoesNothing(t *testing.T) {
	e := newTill(t)
	seedShopA(t, e)
	e.up.StoreID = func() string { return "" }
	if e.up.ForgetOtherStore(context.Background()) {
		t.Fatal("ForgetOtherStore = true while unpaired, want false")
	}
	if got := e.get(data.OffsiteStoreIDKey); got != "st_A" {
		t.Errorf("marker = %q, want st_A untouched", got)
	}
	if got := e.get(data.OffsiteCopyHeldKey); got != "1" {
		t.Errorf("copy_held = %q, want 1 untouched", got)
	}
}

// The D17 regression: shop A's key_in_cloud=on must not escrow shop B's new key.
func TestRound_AfterMoveDoesNotEscrowTheNewShopsKey(t *testing.T) {
	e := newTill(t)
	ctx := context.Background()
	for k, v := range map[string]string{data.OffsiteKeyInCloudKey: "on", data.OffsiteStoreIDKey: "st_A", data.OffsiteCopyHeldKey: "1"} {
		if err := e.set.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	e.up.StoreID = func() string { return "st_1" } // shop B is the fake cloud's store
	e.snapshot()
	e.round(true)
	e.cloud.mu.Lock()
	dek := e.cloud.keyDEK
	e.cloud.mu.Unlock()
	if dek != nil {
		t.Errorf("cloud holds a wrapped key (%d bytes) for shop B, want none: the choice was shop A's", len(dek))
	}
	if got := e.get(data.OffsiteKeyInCloudKey); got == "on" {
		t.Errorf("key_in_cloud = %q, want shop A's on cleared", got)
	}
}
