package data_test

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7870: the import's add-only write, the form's dry check, and the
// export's tags.

func addTags(t *testing.T, f saveFixture, itemID string, labels ...string) []*data.TagError {
	t.Helper()
	tx, err := f.d.DB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	skipped, err := f.catalog.AddItemTagsTx(context.Background(), tx, itemID, labels)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("AddItemTagsTx(%v): %v", labels, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return skipped
}

func TestAddItemTagsNeverRemoves(t *testing.T) {
	f := newSaveFixture(t)
	if err := f.catalog.SetItemTags(context.Background(), "itm1", []string{"Summer", "Gifts"}); err != nil {
		t.Fatal(err)
	}
	if skipped := addTags(t, f, "itm1", "SUMMER", "Beach"); len(skipped) != 0 {
		t.Fatalf("skipped = %v, want none", skipped)
	}
	// "SUMMER" is the tag the item has (its spelling stays), "Gifts" is not
	// named and stays, "Beach" is added at the end.
	if got, want := itemTags(t, f, "itm1"), []string{"Summer", "Gifts", "Beach"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
	if skipped := addTags(t, f, "itm1"); len(skipped) != 0 {
		t.Fatalf("no labels: skipped = %v", skipped)
	}
	if got, want := itemTags(t, f, "itm1"), []string{"Summer", "Gifts", "Beach"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("an empty add changed the tags: %v, want %v", got, want)
	}
}

func TestAddItemTagsSkipsWhatDoesNotFit(t *testing.T) {
	f := newSaveFixture(t)
	nineteen := make([]string, 0, 19)
	for i := 0; i < 19; i++ {
		nineteen = append(nineteen, fmt.Sprintf("tag %02d", i))
	}
	if err := f.catalog.SetItemTags(context.Background(), "itm1", nineteen); err != nil {
		t.Fatal(err)
	}
	skipped := addTags(t, f, "itm1", "twentieth", "twenty-first")
	if len(skipped) != 1 || skipped[0].Code != data.TagCodeTooMany || skipped[0].Label != "twenty-first" {
		t.Fatalf("skipped = %+v, want one %s for %q", skipped, data.TagCodeTooMany, "twenty-first")
	}
	got := itemTags(t, f, "itm1")
	if len(got) != 20 || got[19] != "twentieth" {
		t.Fatalf("tags = %d ending %q, want 20 ending %q", len(got), got[len(got)-1], "twentieth")
	}
}

func TestAddItemTagsVocabularyFullSkipsOnlyTheNewTag(t *testing.T) {
	f := newSaveFixture(t)
	const maxPerShop = 500
	for i := 0; i < maxPerShop-1; i++ {
		id := fmt.Sprintf("seed-%03d", i)
		f.exec(t, `INSERT INTO tags (id, label, tag_key, created_at) VALUES (?, ?, ?, '2026-01-01T00:00:00Z')`, id, "seed "+id, "seed "+id)
		f.exec(t, `INSERT INTO item_tags (item_id, tag_id, position) VALUES ('itm-anchor', ?, ?)`, id, i)
	}
	// One place is free: the first new tag takes it, the second does not
	// fit, and a tag the shop already has is always fine.
	skipped := addTags(t, f, "itm1", "fits", "does not fit", "SEED seed-000")
	if len(skipped) != 1 || skipped[0].Code != data.TagCodeVocabFull || skipped[0].Label != "does not fit" {
		t.Fatalf("skipped = %+v, want one %s for %q", skipped, data.TagCodeVocabFull, "does not fit")
	}
	if got, want := itemTags(t, f, "itm1"), []string{"fits", "seed seed-000"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
	if n := f.str(t, `SELECT COUNT(*) FROM tags`); n != "500" {
		t.Errorf("tags rows = %s, want 500", n)
	}
}

func TestCheckItemTagsWritesNothing(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	if err := f.catalog.SetItemTags(ctx, "itm1", []string{"Summer"}); err != nil {
		t.Fatal(err)
	}
	got, err := f.catalog.CheckItemTags(ctx, "itm1", []string{" Gifts ", "gifts", "Beach"})
	if err != nil {
		t.Fatalf("CheckItemTags: %v", err)
	}
	if want := []string{"Gifts", "Beach"}; !reflect.DeepEqual(got, want) {
		t.Errorf("checked set = %v, want %v", got, want)
	}
	if got, want := itemTags(t, f, "itm1"), []string{"Summer"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the check wrote: tags = %v, want %v", got, want)
	}
	if n := f.str(t, `SELECT COUNT(*) FROM tags`); n != "1" {
		t.Errorf("tags rows = %s, want 1 (the check wrote nothing)", n)
	}
	if _, err := f.catalog.CheckItemTags(ctx, "itm1", []string{"a|b"}); tagCode(err) != "tag_bad_char" {
		t.Errorf("bad label: code = %q (err %v), want tag_bad_char", tagCode(err), err)
	}
	if _, err := f.catalog.CheckItemTags(ctx, "no-such-item", []string{"x"}); err != data.ErrItemNotFound {
		t.Errorf("unknown item: err = %v, want ErrItemNotFound", err)
	}
	if got, err := f.catalog.CheckItemTags(ctx, "", nil); err != nil || got == nil || len(got) != 0 {
		t.Errorf("no labels for a new item: %v, %v; want an empty set, nil", got, err)
	}
}

func TestCheckItemTagsVocabularyLimit(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	const maxPerShop = 500
	for i := 0; i < maxPerShop-1; i++ {
		id := fmt.Sprintf("seed-%03d", i)
		f.exec(t, `INSERT INTO tags (id, label, tag_key, created_at) VALUES (?, ?, ?, '2026-01-01T00:00:00Z')`, id, "seed "+id, "seed "+id)
		f.exec(t, `INSERT INTO item_tags (item_id, tag_id, position) VALUES ('itm-anchor', ?, ?)`, id, i)
	}
	if err := f.catalog.SetItemTags(ctx, "itm1", []string{"five hundredth"}); err != nil {
		t.Fatal(err)
	}
	// A new item ("" id): one new tag too many is refused, an existing one
	// is fine.
	if _, err := f.catalog.CheckItemTags(ctx, "", []string{"seed seed-001", "brand new"}); tagCode(err) != "tag_vocab_full" {
		t.Errorf("new item, new tag at the limit: code = %q (err %v), want tag_vocab_full", tagCode(err), err)
	}
	if _, err := f.catalog.CheckItemTags(ctx, "", []string{"SEED seed-001", "Five Hundredth"}); err != nil {
		t.Errorf("new item, existing tags at the limit: %v", err)
	}
	// An existing item swapping its only-here tag for a new one frees the
	// place first, exactly as the write would.
	if _, err := f.catalog.CheckItemTags(ctx, "itm1", []string{"replacement"}); err != nil {
		t.Errorf("swap at the limit: %v", err)
	}
	if _, err := f.catalog.CheckItemTags(ctx, "itm1", []string{"five hundredth", "one too many"}); tagCode(err) != "tag_vocab_full" {
		t.Errorf("existing item, 501st tag: code = %q (err %v), want tag_vocab_full", tagCode(err), err)
	}
	if n := f.str(t, `SELECT COUNT(*) FROM tags`); n != "500" {
		t.Errorf("tags rows = %s, want 500 (no check wrote)", n)
	}
}

func TestExportPayloadTagsEmptyArrayNotNull(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	if err := f.catalog.SetItemTags(ctx, "itm1", []string{"Summer", "Gifts"}); err != nil {
		t.Fatal(err)
	}
	rows, err := f.catalog.ExportRows(ctx)
	if err != nil {
		t.Fatalf("ExportRows: %v", err)
	}
	if len(rows) < 2 {
		t.Fatalf("rows = %d, want the fixture's items", len(rows))
	}
	var itm1SKU string
	if err := f.d.DB.QueryRow(`SELECT sku FROM items WHERE id = 'itm1'`).Scan(&itm1SKU); err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
	tagged := 0
	for _, r := range rows {
		if r.Tags == nil {
			t.Errorf("item %q: Tags is nil, want [] (a consumer must never meet null)", r.Name)
		}
		if r.SKU == itm1SKU && len(r.Tags) > 0 {
			tagged++
			if want := []string{"Summer", "Gifts"}; !reflect.DeepEqual(r.Tags, want) {
				t.Errorf("itm1 tags = %v, want %v", r.Tags, want)
			}
		} else if len(r.Tags) != 0 {
			t.Errorf("item %q: tags = %v, want none", r.Name, r.Tags)
		}
	}
	if tagged != 1 {
		t.Errorf("%d export rows carry itm1's tags, want 1", tagged)
	}
}
