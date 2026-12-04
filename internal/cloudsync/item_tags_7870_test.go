package cloudsync

import (
	"context"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// ut-docs#7870 (ADR-0245): item tags in the two till-master paths — the
// snapshot the till reports and the save_item directive my. sends.

// Every reported item carries "tags" as an array: the labels in attach
// order, [] for an item without tags, never null and never left out.
func TestSnapshotReportsTagsArrayNeverNull(t *testing.T) {
	origData := paths.DataDir()
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init(origData) })
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := testsupport.NewCatalogTestDB(t)
	if _, err := db.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"it-tagged", "it-plain"} {
		testsupport.SeedItem(t, db, testsupport.ItemSeed{ID: id, SKU: id, Name: id, BasePrice: 100, IsActive: true})
	}
	if err := data.NewCatalogRepo(db).SetItemTags(context.Background(), "it-tagged", []string{"Summer", "Gifts"}); err != nil {
		t.Fatal(err)
	}
	if err := pushSnapshotIfChanged(context.Background(), testCfg(srv.URL), db, nil); err != nil {
		t.Fatal(err)
	}
	got := map[string][]any{}
	for _, it := range cloud.snapshots[0]["items"].([]any) {
		m := it.(map[string]any)
		raw, ok := m["tags"]
		if !ok {
			t.Fatalf("item %v has no tags field", m["id"])
		}
		list, isList := raw.([]any)
		if !isList {
			t.Fatalf("item %v tags = %#v, want a JSON array (never null)", m["id"], raw)
		}
		got[m["id"].(string)] = list
	}
	if want := []any{"Summer", "Gifts"}; !reflect.DeepEqual(got["it-tagged"], want) {
		t.Errorf("it-tagged tags = %v, want %v", got["it-tagged"], want)
	}
	if len(got["it-plain"]) != 0 {
		t.Errorf("it-plain tags = %v, want []", got["it-plain"])
	}

	// A tag edit alone changes the snapshot, so it is pushed again.
	if err := data.NewCatalogRepo(db).SetItemTags(context.Background(), "it-plain", []string{"New"}); err != nil {
		t.Fatal(err)
	}
	if err := pushSnapshotIfChanged(context.Background(), testCfg(srv.URL), db, nil); err != nil {
		t.Fatal(err)
	}
	if len(cloud.snapshots) != 2 {
		t.Fatalf("snapshots pushed = %d, want 2: a tag change is a catalogue change", len(cloud.snapshots))
	}
}

func TestDecodeSaveItemTags(t *testing.T) {
	patch, msg := decodeSaveItem(payload{"id": "it-1", "tags": `["a","b"]`})
	if msg != "" {
		t.Fatalf("decode: %q", msg)
	}
	if patch.Tags == nil || !reflect.DeepEqual(*patch.Tags, []string{"a", "b"}) {
		t.Fatalf("Tags = %v, want [a b]", patch.Tags)
	}

	// "[]" clears: a non-nil, empty set.
	patch, msg = decodeSaveItem(payload{"id": "it-1", "tags": `[]`})
	if msg != "" || patch.Tags == nil || len(*patch.Tags) != 0 {
		t.Fatalf("empty list: Tags = %v, msg = %q; want a non-nil empty set", patch.Tags, msg)
	}

	// No key (an older cloud): keep.
	patch, msg = decodeSaveItem(payload{"id": "it-1", "name": "Mug"})
	if msg != "" || patch.Tags != nil {
		t.Fatalf("absent key: Tags = %v, msg = %q; want nil (keep)", patch.Tags, msg)
	}

	for name, raw := range map[string]any{
		"bad JSON":           `["a",`,
		"not a list":         `"a"`,
		"JSON null":          `null`,
		"a list of numbers":  `[1,2]`,
		"a real JSON array":  []any{"a"},
		"more than the wire": tooManyTagsJSON(),
	} {
		if _, msg := decodeSaveItem(payload{"id": "it-1", "tags": raw}); msg != "bad tags" {
			t.Errorf("%s: msg = %q, want %q", name, msg, "bad tags")
		}
	}
}

func tooManyTagsJSON() string {
	out := []byte("[")
	for i := 0; i <= maxDirectiveTags; i++ {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, `"t"`...)
	}
	return string(append(out, ']'))
}

// TestDecodeSaveItemTagsIgnoredByKnownKeyDecoder: the payload is read key by
// key, so a build that does not know a key ignores it. Pinned with a key no
// build knows: the patch is exactly what the known keys say.
func TestDecodeSaveItemTagsIgnoredByKnownKeyDecoder(t *testing.T) {
	patch, msg := decodeSaveItem(payload{"id": "it-1", "name": "Mug", "a_key_from_the_future": `["x"]`})
	if msg != "" {
		t.Fatalf("an unknown key failed the directive: %q", msg)
	}
	if patch.Name == nil || *patch.Name != "Mug" || patch.Tags != nil {
		t.Errorf("patch = %+v, want only the name set", patch)
	}
}
