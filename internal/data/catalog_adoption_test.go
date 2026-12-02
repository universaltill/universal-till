package data

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// ut-docs#7443: the repository reads the adoption scan and the link/outbox
// housekeeping the upload needs.

func TestCatalogAdoption_ScansKeysetAndCategoriesParentsFirst(t *testing.T) {
	d := openMigratedDB(t, "adopt-scan.db")
	ctx := context.Background()
	repo := NewCatalogRepo(d.DB)
	// A 3-level tree, an orphan (its parent does not exist) and a top level.
	obExec(t, d.DB, `PRAGMA foreign_keys = OFF`)
	obExec(t, d.DB, `INSERT INTO categories (id, name, parent_id) VALUES
		('c-b-child', 'B child', 'c-b'), ('c-b', 'B', NULL), ('c-a', 'A', ''),
		('c-b-grand', 'B grand', 'c-b-child'), ('c-orphan', 'Orphan', 'c-missing')`)
	var all []DepthID
	after := DepthID{}
	for {
		page, err := repo.AdoptionCategoryIDs(ctx, d.DB, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		all = append(all, page...)
		after = page[len(page)-1]
	}
	want := []DepthID{{0, "c-a"}, {0, "c-b"}, {0, "c-orphan"}, {1, "c-b-child"}, {2, "c-b-grand"}}
	if fmt.Sprint(all) != fmt.Sprint(want) {
		t.Fatalf("categories scan = %v, want %v", all, want)
	}
	n, err := repo.AdoptionRowCount(ctx, d.DB)
	if err != nil {
		t.Fatal(err)
	}
	var taxes int
	_ = d.DB.QueryRow(`SELECT COUNT(*) FROM tax_codes`).Scan(&taxes)
	if n != taxes+5 {
		t.Fatalf("AdoptionRowCount = %d, want %d tax codes + 5 categories", n, taxes)
	}
	obExec(t, d.DB, `INSERT INTO items (id, sku, name, base_price) VALUES ('i1','S1','A',1),('i2','S2','B',2),('i3','S3','C',3)`)
	ids, err := repo.AdoptionItemIDs(ctx, d.DB, "i1", 5)
	if err != nil || fmt.Sprint(ids) != "[i2 i3]" {
		t.Fatalf("AdoptionItemIDs after i1 = %v, %v; want [i2 i3]", ids, err)
	}
	tax, err := repo.AdoptionTaxCodeIDs(ctx, d.DB, "", 100)
	if err != nil || len(tax) != taxes {
		t.Fatalf("AdoptionTaxCodeIDs = %v, %v; want %d ids", tax, err, taxes)
	}
}

func TestCatalogAdoption_LinkAndOutboxHelpers(t *testing.T) {
	d := openMigratedDB(t, "adopt-links.db")
	ctx := context.Background()
	links, out := NewCloudLinkRepo(), NewCloudOutboxRepo()
	for _, l := range []CloudLink{
		{Entity: "item", CloudID: "x", LocalID: "i1", Version: 1, Gen: 1},
		{Entity: "item", CloudID: "y", LocalID: "i1", Version: 2, Gen: 3},
		{Entity: "item", CloudID: "z", LocalID: "i2", Version: 2, Gen: 3},
		{Entity: "category", CloudID: "w", LocalID: "c1", Version: 2, Gen: 3},
	} {
		if err := links.Upsert(ctx, d.DB, l); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := links.DropOtherLinksOfLocal(ctx, d.DB, "item", "i1", "y"); err != nil || n != 1 {
		t.Fatalf("DropOtherLinksOfLocal keep y = %d, %v; want 1 (x)", n, err)
	}
	if _, ok, _ := links.State(ctx, d.DB, "item", "x"); ok {
		t.Fatal("link x survived")
	}
	if n, err := links.CountByGen(ctx, d.DB, "item", 3); err != nil || n != 2 {
		t.Fatalf("CountByGen item gen 3 = %d, %v; want 2 (y, z)", n, err)
	}
	if n, err := links.DropOtherLinksOfLocal(ctx, d.DB, "item", "i2", ""); err != nil || n != 1 {
		t.Fatalf("DropOtherLinksOfLocal all = %d, %v; want 1", n, err)
	}
	obExec(t, d.DB, `INSERT INTO cloud_outbox (entity, local_id, created_at) VALUES ('item','i1','2026-01-01T00:00:00Z'),('item','i2','2026-01-01T00:00:00Z')`)
	if _, err := d.DB.Exec(`UPDATE cloud_outbox SET sealed_at = '2026-01-01T00:00:00Z', change_id = 'c', body = '{}' WHERE local_id = 'i2'`); err != nil {
		t.Fatal(err)
	}
	if n, err := out.DeleteAll(ctx, d.DB); err != nil || n != 2 {
		t.Fatalf("DeleteAll = %d, %v; want 2 (open and sealed)", n, err)
	}
}

func TestDismissCatalogNotice_OnlyTheStampDrawn(t *testing.T) {
	r, _ := newConflictsRepo(t)
	ctx := context.Background()
	stamp := time.Now().UTC().Format(time.RFC3339)
	if err := r.Set(ctx, "cloudsync.catalog.handover_at", stamp); err != nil {
		t.Fatal(err)
	}
	ok, err := r.DismissCatalogNotice(ctx, "cloudsync.catalog.handover_dismissed", "cloudsync.catalog.handover_at", "2020-01-01T00:00:00Z")
	if err != nil || ok {
		t.Fatalf("stale stamp: ok=%v err=%v, want false", ok, err)
	}
	if v, _, _ := r.Get(ctx, "cloudsync.catalog.handover_dismissed"); v != "" {
		t.Fatalf("a stale dismiss wrote %q", v)
	}
	ok, err = r.DismissCatalogNotice(ctx, "cloudsync.catalog.handover_dismissed", "cloudsync.catalog.handover_at", stamp)
	if err != nil || !ok {
		t.Fatalf("matching stamp: ok=%v err=%v, want true", ok, err)
	}
	if v, _, _ := r.Get(ctx, "cloudsync.catalog.handover_dismissed"); v != stamp {
		t.Fatalf("dismissed = %q, want %q", v, stamp)
	}
}
