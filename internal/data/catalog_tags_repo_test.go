package data_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// Item tags (ut-docs#7870, ADR-0245): the repository behind the item
// screen, the import, the directives and the catalogue pull. The fixture is
// newSaveFixture's: cat1 Drinks; itm1 (cat1), itm-nocat, itm-anchor.

func tagsp(labels ...string) *[]string { return &labels }

func itemTags(t *testing.T, f saveFixture, itemID string) []string {
	t.Helper()
	got, err := f.catalog.ItemTags(context.Background(), f.d.DB, itemID)
	if err != nil {
		t.Fatalf("ItemTags(%s): %v", itemID, err)
	}
	return got
}

func tagCode(err error) string {
	var te *data.TagError
	if errors.As(err, &te) {
		return te.Code
	}
	return ""
}

func TestSaveItemTagsPersistsInAttachOrder(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	res, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp("Summer", "Gifts")})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if !reflect.DeepEqual(res.Changed, []string{"tags"}) {
		t.Errorf("Changed = %v, want [tags]", res.Changed)
	}
	if got, want := itemTags(t, f, "itm1"), sl("Summer", "Gifts"); !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %v, want %v", got, want)
	}
	if n := f.str(t, `SELECT COUNT(*) FROM item_tags WHERE item_id = 'itm1'`); n != "2" {
		t.Errorf("item_tags rows = %s, want 2", n)
	}
	// A new full set in another order is the new display order.
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp("Gifts", "Summer", "New")}); err != nil {
		t.Fatalf("reorder: %v", err)
	}
	if got, want := itemTags(t, f, "itm1"), sl("Gifts", "Summer", "New"); !reflect.DeepEqual(got, want) {
		t.Errorf("tags after reorder = %v, want %v", got, want)
	}
}

func TestSaveItemTagsKeepsFirstSpelling(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp("Summer")}); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm-nocat", Tags: tagsp("summer")}); err != nil {
		t.Fatalf("second: %v", err)
	}
	if n := f.str(t, `SELECT COUNT(*) FROM tags`); n != "1" {
		t.Fatalf("tags rows = %s, want 1 (case-insensitive vocabulary)", n)
	}
	if label := f.str(t, `SELECT label FROM tags`); label != "Summer" {
		t.Errorf("label = %q, want the first-written spelling %q", label, "Summer")
	}
	if got, want := itemTags(t, f, "itm-nocat"), sl("Summer"); !reflect.DeepEqual(got, want) {
		t.Errorf("second item's tags = %v, want %v", got, want)
	}
	// The same tag twice in one set, in two spellings, is one tag.
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp("SUMMER", "summer")}); err != nil {
		t.Fatalf("repeat in one set: %v", err)
	}
	if got, want := itemTags(t, f, "itm1"), sl("Summer"); !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %v, want %v", got, want)
	}
}

func TestSaveItemTagsBounds(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	const maxPerItem = 20
	labels := make([]string, 0, maxPerItem+1)
	for i := 0; i < maxPerItem+1; i++ {
		labels = append(labels, fmt.Sprintf("tag %02d", i))
	}
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp(labels[:maxPerItem]...)}); err != nil {
		t.Fatalf("%d tags must be accepted: %v", maxPerItem, err)
	}
	_, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp(labels...)})
	if got := tagCode(err); got != "tags_too_many" {
		t.Fatalf("21 tags: code = %q (err %v), want tags_too_many", got, err)
	}
	if got := len(itemTags(t, f, "itm1")); got != maxPerItem {
		t.Errorf("after the refusal the item has %d tags, want the %d it had", got, maxPerItem)
	}

	for _, tc := range []struct{ name, label, code string }{
		{"41 runes", strings.Repeat("x", 41), "tag_too_long"},
		{"blank", "   ", "tag_empty"},
		{"pipe", "a|b", "tag_bad_char"},
		{"comma", "a,b", "tag_bad_char"},
		{"reserved", "ut:abc", "tag_reserved"},
	} {
		_, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm-nocat", Tags: tagsp(tc.label)})
		if got := tagCode(err); got != tc.code {
			t.Errorf("%s: code = %q (err %v), want %s", tc.name, got, err, tc.code)
		}
	}
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm-nocat", Tags: tagsp(strings.Repeat("x", 40))}); err != nil {
		t.Errorf("a 40-rune tag must be accepted: %v", err)
	}
}

func TestSaveItemTagsVocabularyFull(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	const maxPerShop = 500
	// 498 more vocabulary rows, each kept alive by a link, beside the two
	// the saves below add: 500 in all.
	for i := 0; i < maxPerShop-2; i++ {
		id := fmt.Sprintf("seed-%03d", i)
		f.exec(t, `INSERT INTO tags (id, label, tag_key, created_at) VALUES (?, ?, ?, '2026-01-01T00:00:00Z')`, id, "seed "+id, "seed "+id)
		f.exec(t, `INSERT INTO item_tags (item_id, tag_id, position) VALUES ('itm-anchor', ?, ?)`, id, i)
	}
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp("first", "second")}); err != nil {
		t.Fatalf("the 499th and 500th tags must be accepted: %v", err)
	}
	_, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp("first", "second", "one too many")})
	if got := tagCode(err); got != "tag_vocab_full" {
		t.Fatalf("501st tag: code = %q (err %v), want tag_vocab_full", got, err)
	}
	if n := f.str(t, `SELECT COUNT(*) FROM tags`); n != "500" {
		t.Errorf("tags rows = %s, want 500 (the refused save wrote nothing)", n)
	}
	// An existing tag is always usable, whatever its spelling.
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm-nocat", Tags: tagsp("FIRST")}); err != nil {
		t.Errorf("reusing an existing tag at the limit: %v", err)
	}
	// Swapping one tag for a new one frees a place first.
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp("first", "replacement")}); err != nil {
		t.Errorf("replacing a tag at the limit: %v", err)
	}
}

func TestSaveItemTagsNilKeepsEmptyClears(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp("Summer", "Gifts")}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	res, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Name: strp("Renamed")})
	if err != nil {
		t.Fatalf("patch without tags: %v", err)
	}
	for _, c := range res.Changed {
		if c == "tags" {
			t.Errorf("Changed names tags for a patch without them: %v", res.Changed)
		}
	}
	if got, want := itemTags(t, f, "itm1"), sl("Summer", "Gifts"); !reflect.DeepEqual(got, want) {
		t.Fatalf("nil Tags changed the tags: %v, want %v", got, want)
	}
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp()}); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if got := itemTags(t, f, "itm1"); len(got) != 0 {
		t.Errorf("an empty set must clear the tags, got %v", got)
	}
	if n := f.str(t, `SELECT COUNT(*) FROM tags`); n != "0" {
		t.Errorf("tags rows = %s, want 0: a tag no item carries is removed", n)
	}
}

func TestDeleteUnusedTags(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp("Kept")}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	f.exec(t, `INSERT INTO tags (id, label, tag_key, created_at) VALUES ('orphan-1', 'Orphan', 'orphan', '2026-01-01T00:00:00Z')`)
	f.exec(t, `INSERT INTO tags (id, label, tag_key, created_at) VALUES ('orphan-2', 'Other', 'other', '2026-01-01T00:00:00Z')`)
	n, err := f.catalog.DeleteUnusedTags(ctx)
	if err != nil {
		t.Fatalf("DeleteUnusedTags: %v", err)
	}
	if n != 2 {
		t.Errorf("removed %d, want 2", n)
	}
	if got, want := f.col(t, `SELECT label FROM tags ORDER BY label`), sl("Kept"); !reflect.DeepEqual(got, want) {
		t.Errorf("tags left = %v, want %v", got, want)
	}
}

func TestItemTagsCascadeOnItemDelete(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	// A bare item nothing else references, so the delete is not FK-blocked.
	f.exec(t, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm-bare', 'BARE-1', 'Bare', 100)`)
	if err := f.catalog.SetItemTags(ctx, "itm-bare", []string{"Summer"}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// "Kept" is also on an item that stays: only the tag nothing carries
	// any more may leave the shop's vocabulary.
	f.exec(t, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm-stays', 'STAY-1', 'Stays', 100)`)
	if err := f.catalog.SetItemTags(ctx, "itm-stays", []string{"Kept"}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := f.catalog.SetItemTags(ctx, "itm-bare", []string{"Summer", "Kept"}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	f.exec(t, `DELETE FROM items WHERE id = 'itm-bare'`)
	if got, want := f.col(t, `SELECT item_id FROM item_tags`), sl("itm-stays"); !reflect.DeepEqual(got, want) {
		t.Errorf("item_tags items = %v, want %v after the item was deleted", got, want)
	}
	// Every way an item is deleted (item delete, catalogue cleanup, demo
	// removal) goes through this cascade; an orphan left here would stay
	// in the type-ahead and count against the shop's 500 for good.
	if got, want := f.col(t, `SELECT label FROM tags ORDER BY label`), sl("Kept"); !reflect.DeepEqual(got, want) {
		t.Errorf("tags left = %v, want %v: a deleted item's last-use tag leaves the vocabulary", got, want)
	}
}

func TestListItemTagsAndVocabulary(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm1", Tags: tagsp("Summer", "Gifts")}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.catalog.SaveItem(ctx, data.ItemPatch{ID: "itm-nocat", Tags: tagsp("gifts", "Sale")}); err != nil {
		t.Fatal(err)
	}
	all, err := f.catalog.ListItemTags(ctx)
	if err != nil {
		t.Fatalf("ListItemTags: %v", err)
	}
	want := map[string][]string{"itm1": {"Summer", "Gifts"}, "itm-nocat": {"Gifts", "Sale"}}
	if !reflect.DeepEqual(all, want) {
		t.Errorf("ListItemTags = %v, want %v", all, want)
	}
	vocab, err := f.catalog.ListTagVocabulary(ctx, "", 0)
	if err != nil {
		t.Fatalf("ListTagVocabulary: %v", err)
	}
	if want := sl("Gifts", "Sale", "Summer"); !reflect.DeepEqual(vocab, want) {
		t.Errorf("vocabulary = %v, want %v (by key order)", vocab, want)
	}
	// The search folds case and matches anywhere in the tag; a match at the
	// start sorts first.
	match, err := f.catalog.ListTagVocabulary(ctx, "S", 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := sl("Sale", "Summer", "Gifts"); !reflect.DeepEqual(match, want) {
		t.Errorf("vocabulary for S = %v, want %v", match, want)
	}
	one, err := f.catalog.ListTagVocabulary(ctx, "s", 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := sl("Sale"); !reflect.DeepEqual(one, want) {
		t.Errorf("vocabulary for s, limit 1 = %v, want %v", one, want)
	}
	// LIKE wildcards in the search text are literal characters.
	none, err := f.catalog.ListTagVocabulary(ctx, "%", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(none) != 0 {
		t.Errorf("vocabulary for %% = %v, want none", none)
	}
}

func TestSetItemTagsUnknownItem(t *testing.T) {
	f := newSaveFixture(t)
	err := f.catalog.SetItemTags(context.Background(), "no-such-item", []string{"Summer"})
	if !errors.Is(err, data.ErrItemNotFound) {
		t.Fatalf("err = %v, want ErrItemNotFound", err)
	}
	if n := f.str(t, `SELECT COUNT(*) FROM tags`); n != "0" {
		t.Errorf("tags rows = %s, want 0", n)
	}
}

// TestTagIDIsStablePerKey: a tag dropped as unused and written again gets
// the same id, so a replica's upsert of the main till's row never meets a
// UNIQUE tag_key held under another id (migration 143's header).
func TestTagIDIsStablePerKey(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	if err := f.catalog.SetItemTags(ctx, "itm1", []string{"Summer"}); err != nil {
		t.Fatal(err)
	}
	first := f.str(t, `SELECT id FROM tags WHERE tag_key = 'summer'`)
	if err := f.catalog.SetItemTags(ctx, "itm1", nil); err != nil {
		t.Fatal(err)
	}
	if err := f.catalog.SetItemTags(ctx, "itm1", []string{"SUMMER"}); err != nil {
		t.Fatal(err)
	}
	if second := f.str(t, `SELECT id FROM tags WHERE tag_key = 'summer'`); second != first {
		t.Errorf("the re-created tag's id = %s, want %s again", second, first)
	}
}

// TestItemTagEditMarksItemForCloudUpload: on a cloud-master main till a tag
// added to or taken off an item marks that item in the outbox (migration
// 143's cloud_outbox triggers), and marks nothing on a till-master store.
func TestItemTagEditMarksItemForCloudUpload(t *testing.T) {
	f := newSaveFixture(t)
	ctx := context.Background()
	marks := func() string {
		return f.str(t, `SELECT COUNT(*) FROM cloud_outbox WHERE entity = 'item' AND local_id = 'itm1'`)
	}
	if err := f.catalog.SetItemTags(ctx, "itm1", []string{"Summer"}); err != nil {
		t.Fatal(err)
	}
	if got := marks(); got != "0" {
		t.Fatalf("till-master store: marks = %s, want 0", got)
	}
	f.exec(t, `INSERT INTO settings (key, value) VALUES ('entitlement.catalog_master', 'cloud')
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`)
	if err := f.catalog.SetItemTags(ctx, "itm1", []string{"Summer", "Gifts"}); err != nil {
		t.Fatal(err)
	}
	if got := marks(); got != "1" {
		t.Fatalf("after adding a tag: marks = %s, want 1", got)
	}
	f.exec(t, `DELETE FROM cloud_outbox`)
	if err := f.catalog.SetItemTags(ctx, "itm1", []string{"Gifts"}); err != nil {
		t.Fatal(err)
	}
	if got := marks(); got != "1" {
		t.Fatalf("after removing a tag: marks = %s, want 1", got)
	}
	f.exec(t, `DELETE FROM cloud_outbox`)
	// The same set again writes nothing, so it marks nothing.
	if err := f.catalog.SetItemTags(ctx, "itm1", []string{"gifts"}); err != nil {
		t.Fatal(err)
	}
	if got := marks(); got != "0" {
		t.Fatalf("an unchanged set: marks = %s, want 0", got)
	}
}
