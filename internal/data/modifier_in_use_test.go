package data

import (
	"context"
	"testing"
)

// ut-docs#3318: my. deletes a modifier group only while nothing offers it.
func TestModifierGroupInUse(t *testing.T) {
	db := newAuditTestDB(t)
	ctx := context.Background()
	r := NewModifierRepo(db)
	for _, q := range []string{
		`CREATE TABLE item_modifier_group_links (item_id TEXT, group_id TEXT)`,
		`CREATE TABLE category_modifier_group_links (category_id TEXT, group_id TEXT)`,
		`INSERT INTO item_modifier_group_links (item_id, group_id) VALUES ('i1', 'g-item')`,
		`INSERT INTO category_modifier_group_links (category_id, group_id) VALUES ('c1', 'g-cat')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for id, want := range map[string]bool{"g-item": true, "g-cat": true, "g-free": false, "g-none": false} {
		if got, err := r.GroupInUse(ctx, id); err != nil || got != want {
			t.Errorf("GroupInUse(%s) = %v %v, want %v", id, got, err, want)
		}
	}
}
