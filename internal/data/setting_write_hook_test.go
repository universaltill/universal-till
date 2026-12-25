package data

import (
	"context"
	"database/sql"
	"sync/atomic"
	"testing"
)

// ut-docs#8214: a per-key hook runs after every write of that key through the
// settings repo, so a consumer (the Stripe broker's held token) can drop state
// bound to the key's value without the data layer naming any vendor.

const hookUnregistered = "pos.test.unregistered"

func hookRepo(t *testing.T) (*SettingsRepo, *sql.DB) {
	t.Helper()
	d := openMigratedDB(t, "hook.db")
	markReplica(t, d) // SetIfReplica needs sync.primary_url
	return NewSettingsRepo(d.DB), d.DB
}

func countHook(t *testing.T, key string) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	SetSettingWriteHook(key, func() { n.Add(1) })
	t.Cleanup(func() { SetSettingWriteHook(key, nil) })
	return &n
}

func TestSettingWriteHook_FiresOnEveryWritePath(t *testing.T) {
	ctx := context.Background()
	for _, key := range []string{hookUnregistered, metaKey} {
		r, db := hookRepo(t)
		n := countHook(t, key)
		paths := []struct {
			name string
			do   func() error
		}{
			{"Set", func() error { return r.Set(ctx, key, "30") }},
			{"SetMany", func() error { return r.SetMany(ctx, map[string]string{key: "31"}) }},
			{"SetManyMarkingCatalogModeEntry", func() error {
				_, err := r.SetManyMarkingCatalogModeEntry(ctx, map[string]string{key: "32"})
				return err
			}},
			{"SetTx", func() error {
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					return err
				}
				defer tx.Rollback()
				if err := r.SetTx(ctx, tx, key, "33"); err != nil {
					return err
				}
				return tx.Commit()
			}},
			{"SetIfReplica", func() error { return r.SetIfReplica(ctx, map[string]string{key: "34"}) }},
			{"SetFromCloud", func() error { return r.SetFromCloud(ctx, key, "35", nil, nil, "") }},
			{"Delete", func() error { return r.Delete(ctx, key) }},
		}
		for _, p := range paths {
			before := n.Load()
			if err := p.do(); err != nil {
				t.Fatalf("%s %s: %v", key, p.name, err)
			}
			if n.Load() <= before {
				t.Errorf("%s via %s: hook did not fire", key, p.name)
			}
		}
	}
}

func TestSettingWriteHook_FiresOnIdenticalValue(t *testing.T) {
	ctx := context.Background()
	r, _ := hookRepo(t)
	n := countHook(t, hookUnregistered)
	for i := 0; i < 2; i++ {
		if err := r.Set(ctx, hookUnregistered, "same"); err != nil {
			t.Fatal(err)
		}
	}
	if n.Load() != 2 {
		t.Errorf("identical-value writes must each fire: %d", n.Load())
	}
}

func TestSettingWriteHook_UnrelatedKeyDoesNotFire(t *testing.T) {
	ctx := context.Background()
	r, _ := hookRepo(t)
	n := countHook(t, hookUnregistered)
	if err := r.Set(ctx, "pos.test.other", "x"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetMany(ctx, map[string]string{"pos.test.other2": "y"}); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 0 {
		t.Errorf("a write of another key fired the hook: %d", n.Load())
	}
}

func TestApplyAdmin_SettingsRowFiresWriteHook(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	mustExec(t, primary, `INSERT INTO settings (key, value) VALUES (?, 'v1')`, hookUnregistered)
	n := countHook(t, hookUnregistered)
	other := countHook(t, "pos.test.never_in_bundle")
	b, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, b)); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 1 {
		t.Errorf("an applied settings row must fire its hook once: %d", n.Load())
	}
	if other.Load() != 0 {
		t.Errorf("a key not in the bundle fired: %d", other.Load())
	}
}
