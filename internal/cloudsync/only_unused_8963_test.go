package cloudsync

import (
	"context"
	"net/http/httptest"
	"testing"
)

// ut-docs#3318: with only_unused a group in use is refused and never deleted;
// without it (an older cloud) the delete behaves as before.
func TestDeleteModifierGroup_OnlyUnused8963(t *testing.T) {
	for name, c := range map[string]struct {
		payload map[string]any
		status  string
		deleted bool
	}{
		"in use":      {map[string]any{"id": "g1", "only_unused": true}, "failed", false},
		"older cloud": {map[string]any{"id": "g1"}, "applied", true},
	} {
		t.Run(name, func(t *testing.T) {
			deleted := false
			hooks := func() Hooks {
				return Hooks{
					ModifierGroupUnused: func(context.Context, string) error { return &ReasonError{Key: "k.in_use", Message: "in use"} },
					DeleteModifierGroup: func(context.Context, string) (string, error) { deleted = true; return "deleted", nil },
				}
			}
			cloud := &guestCloud{batches: [][]map[string]any{{{"id": "d1", "type": "delete_modifier_group", "payload": c.payload}}}}
			srv := httptest.NewServer(cloud.handler())
			defer srv.Close()
			if err := Tick(context.Background(), testCfg(srv.URL), openMigratedDB(t, "unused.db").DB, hooks()); err != nil {
				t.Fatal(err)
			}
			res := cloud.snapshot()
			if len(res) != 1 || res[0]["status"] != c.status || deleted != c.deleted {
				t.Fatalf("results %v, deleted %v; want %s, %v", res, deleted, c.status, c.deleted)
			}
		})
	}
}
