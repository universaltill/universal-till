package entitlement

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// ut-docs#7870 (ADR-0246; contract cloud-catalog-changes.md "Accepted
// fields"): the till uploads an item's tags only to a cloud whose
// catalog_changes.fields.item lists "tags". Anything else — no block, an
// older list, a malformed value — caches "false".
func TestBlockValuesCatalogTagsUpload(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, raw, want string
	}{
		{"listed", `{"fields":{"item":["active","name","tags"],"category":["name"]}}`, "true"},
		{"an older cloud's list", `{"fields":{"item":["active","name","icon"]}}`, "false"},
		{"listed for another kind only", `{"fields":{"category":["tags"]}}`, "false"},
		{"absent", ``, "false"},
		{"null", `null`, "false"},
		{"a wrong type never rejects the block", `"tags"`, "false"},
		{"a wrong fields type", `{"fields":["tags"]}`, "false"},
		{"a near miss is not the field", `{"fields":{"item":["Tags","tags "]}}`, "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := Block{Plan: "shop", SubscriptionStatus: "active", CatalogChanges: json.RawMessage(tc.raw)}
			got, err := b.Values(now)
			if err != nil {
				t.Fatalf("Values: %v", err)
			}
			if got[KeyCatalogTagsUpload] != tc.want {
				t.Errorf("%s = %q, want %q", KeyCatalogTagsUpload, got[KeyCatalogTagsUpload], tc.want)
			}
		})
	}
}

// The wire form: the key rides in the entitlement block as the contract
// shows it.
func TestBlockDecodesCatalogChanges(t *testing.T) {
	var b Block
	raw := `{"plan":"shop","subscription_status":"active","catalog_master":"cloud",
		"catalog_changes":{"fields":{"item":["name","tags"]}}}`
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Fatal(err)
	}
	got, err := b.Values(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got[KeyCatalogTagsUpload] != "true" {
		t.Errorf("%s = %q, want true", KeyCatalogTagsUpload, got[KeyCatalogTagsUpload])
	}
}

func TestCatalogTagsUploadReader(t *testing.T) {
	ctx := context.Background()
	if CatalogTagsUpload(ctx, mapReader{}) {
		t.Error("no row must read as false")
	}
	if CatalogTagsUpload(ctx, mapReader{KeyCatalogTagsUpload: "false"}) {
		t.Error(`"false" must read as false`)
	}
	if CatalogTagsUpload(ctx, mapReader{KeyCatalogTagsUpload: "TRUE"}) {
		t.Error(`only the exact "true" is true`)
	}
	if !CatalogTagsUpload(ctx, mapReader{KeyCatalogTagsUpload: "true"}) {
		t.Error(`"true" must read as true`)
	}
	if CatalogTagsUpload(ctx, errReader{}) {
		t.Error("a read error must read as false")
	}
}
