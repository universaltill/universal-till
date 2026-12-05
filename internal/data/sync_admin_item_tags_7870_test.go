package data

import (
	"context"
	"reflect"
	"testing"
)

// ut-docs#7870 (ADR-0246, ADR-0086): a replica mirrors the main till's item
// tags — the vocabulary and the links — and follows a removal and a tag that
// was dropped as unused and written again.
func TestAdminDumpApplyRoundTrip_ItemTags(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	mustExec(t, primary, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm-mug', 'MUG-1', 'Mug', 500)`)
	cat := NewCatalogRepo(primary.DB)
	sync := func(step string) {
		t.Helper()
		bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
		if err != nil {
			t.Fatalf("%s: dump: %v", step, err)
		}
		if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
			t.Fatalf("%s: apply: %v", step, err)
		}
	}
	replicaTags := func() []string {
		t.Helper()
		got, err := NewCatalogRepo(replica.DB).ItemTags(ctx, replica.DB, "itm-mug")
		if err != nil {
			t.Fatalf("replica ItemTags: %v", err)
		}
		return got
	}

	if err := cat.SetItemTags(ctx, "itm-mug", []string{"Summer", "Gifts"}); err != nil {
		t.Fatal(err)
	}
	sync("first")
	if got, want := replicaTags(), []string{"Summer", "Gifts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("replica tags = %v, want %v", got, want)
	}

	// A removal on the main till reaches the replica, and the vocabulary
	// row nobody uses any more leaves it too.
	if err := cat.SetItemTags(ctx, "itm-mug", []string{"Gifts"}); err != nil {
		t.Fatal(err)
	}
	sync("removal")
	if got, want := replicaTags(), []string{"Gifts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("replica tags after the removal = %v, want %v", got, want)
	}
	var n int
	if err := replica.QueryRow(`SELECT COUNT(*) FROM tags`).Scan(&n); err != nil || n != 1 {
		t.Errorf("replica vocabulary rows = %d (err %v), want 1", n, err)
	}

	// The same tag written again (another spelling) arrives under the id
	// the replica would derive itself: no UNIQUE tag_key clash.
	if err := cat.SetItemTags(ctx, "itm-mug", []string{"Gifts", "SUMMER"}); err != nil {
		t.Fatal(err)
	}
	sync("re-add")
	if got, want := replicaTags(), []string{"Gifts", "SUMMER"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("replica tags after the re-add = %v, want %v", got, want)
	}
}

// ut-docs#7870: a replica's own tag rows are never marked for the cloud
// upload; only the main till uploads (084's rule, migration 143's triggers).
func TestItemTagWriteOnReplicaMarksNothing(t *testing.T) {
	ctx := context.Background()
	d := openReplicaDB(t, "replica.db")
	mustExec(t, d, `INSERT INTO settings (key, value) VALUES ('entitlement.catalog_master', 'cloud')
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`)
	mustExec(t, d, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm-mug', 'MUG-1', 'Mug', 500)`)
	mustExec(t, d, `DELETE FROM cloud_outbox`)
	if err := NewCatalogRepo(d.DB).SetItemTags(ctx, "itm-mug", []string{"Summer"}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM cloud_outbox`).Scan(&n); err != nil || n != 0 {
		t.Errorf("outbox marks on a replica = %d (err %v), want 0", n, err)
	}
}
