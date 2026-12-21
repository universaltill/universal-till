package cloudsync

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

// Review 1220 S2: the 24 h grace of a set_catalog_image that waits for its
// item was kept in memory only, so a till restarting more often than every
// 24 h (nightly kiosk reboot, update, power cut) restarted the clock each
// time: the directive stayed pending for ever and counted against the
// cloud's pending ceiling. The first-seen time must survive a restart.
func TestTick_SetCatalogImageGraceSurvivesARestart(t *testing.T) {
	now := time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC) // fixed-date:ok fake clock, never compared with the real one
	notYetNow = func() time.Time { return now }
	t.Cleanup(func() { notYetNow = time.Now; simulateTillRestart() })
	simulateTillRestart()

	dir := map[string]any{"id": "dir-restart", "type": "set_catalog_image",
		"payload": map[string]any{"entity": "item", "id": "gone", "clear": true}}
	cloud := &guestCloud{batches: [][]map[string]any{{dir}, {dir}}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := openMigratedDB(t, "s2_restart.db").DB
	hooks := Hooks{SetCatalogImage: func(context.Context, CatalogImage) (string, error) {
		return "", NotOnTillYet("item gone is not on this till")
	}}

	if err := Tick(context.Background(), testCfg(srv.URL), db, hooks); err != nil {
		t.Fatal(err)
	}
	if res := cloud.snapshot(); len(res) != 0 {
		t.Fatalf("first delivery must wait, not post a result: %v", res)
	}

	simulateTillRestart() // the process goes away; only the database is kept
	now = now.Add(notYetGrace + time.Minute)

	if err := Tick(context.Background(), testCfg(srv.URL), db, hooks); err != nil {
		t.Fatal(err)
	}
	res := cloud.snapshot()
	if len(res) != 1 || res[0]["status"] != "failed" || res[0]["directive_id"] != "dir-restart" {
		t.Fatalf("after a restart and the grace window the directive must fail for good, got %v", res)
	}
}
