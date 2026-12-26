package cloudsync

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

func perTillTick(t *testing.T, db *sql.DB, cloud *fakeCloud, hooks Hooks) {
	t.Helper()
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	served := cloud.directives
	defer func() { cloud.directives = served }() // still pending: served again next time
	if err := Tick(context.Background(), testCfg(srv.URL), db, hooks); err != nil {
		t.Fatal(err)
	}
}

func ownDevice(t *testing.T) {
	t.Helper()
	orig := ownDeviceID
	ownDeviceID = func() string { return "dev-self" }
	t.Cleanup(func() { ownDeviceID = orig })
}

func perTillDirective(id, typ string) map[string]any {
	return map[string]any{"id": id, "type": typ, "payload": map[string]any{"device_id": "dev-self", "plugin_id": "p", "setting_key": "k", "action": "pair", "ver": 4, "secret_sealed": "v1.x.y.z"}}
}

func TestTick_PerTillValueReachesItsHook(t *testing.T) {
	ownDevice(t)
	db := testDB(t)
	var got PerTillDirective
	perTillTick(t, db, &fakeCloud{directives: []map[string]any{perTillDirective("s1", "set_till_plugin_setting")}},
		Hooks{SetPerTillValue: func(_ context.Context, d PerTillDirective) (string, error) { got = d; return "applied", nil }})
	if got != (PerTillDirective{DirectiveID: "s1", PluginID: "p", Name: "k", SecretSealed: "v1.x.y.z"}) {
		t.Fatalf("hook got %+v", got)
	}
}

func TestTick_PluginActionRunsOnceAndPostsItsData(t *testing.T) {
	ownDevice(t)
	db := testDB(t)
	repo := data.NewDirectiveResultsRepo(db)
	cloud := &fakeCloud{directives: []map[string]any{perTillDirective("a1", "run_plugin_action")}}
	starts, running := 0, false
	hooks := Hooks{
		StartPluginAction: func(ctx context.Context, d PerTillDirective, _ func()) (PluginActionStart, string) {
			starts++
			if d.Name != "pair" {
				t.Errorf("action %q", d.Name)
			}
			if ok, err := repo.Begin(ctx, d.DirectiveID, "run_plugin_action"); err != nil || !ok {
				t.Fatalf("begin %v %v", ok, err)
			}
			running = true
			return PluginActionStarted, ""
		},
		PluginActionRunning: func(string) bool { return running },
	}
	perTillTick(t, db, cloud, hooks)
	perTillTick(t, db, cloud, hooks) // served again while it runs
	if starts != 1 || len(cloud.results) != 0 {
		t.Fatalf("starts %d results %v: the check-in must neither wait nor start twice", starts, cloud.results)
	}
	// The worker is gone and left its marker (a restart): never re-run.
	running = false
	perTillTick(t, db, cloud, hooks)
	if starts != 1 || len(cloud.results) != 1 {
		t.Fatalf("starts %d results %v", starts, cloud.results)
	}
	r := cloud.results[0]
	d := cloud.resultData[0]
	if r["status"] != "failed" || r["message"] != "action_interrupted" || d["ok"] != false || d["message_key"] != "plugin.action.failed" {
		t.Fatalf("result %v, want failed action_interrupted with its data", r)
	}
	perTillTick(t, db, cloud, hooks)
	if starts != 1 || len(cloud.results) != 2 {
		t.Fatalf("a re-delivery must re-post, not re-run: starts %d results %d", starts, len(cloud.results))
	}
}

// done posts the stored result without waiting for the next check-in.
func TestTick_PluginActionDonePosts(t *testing.T) {
	ownDevice(t)
	db := testDB(t)
	repo := data.NewDirectiveResultsRepo(db)
	cloud := &fakeCloud{directives: []map[string]any{perTillDirective("a1", "run_plugin_action")}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	var done func()
	hooks := Hooks{
		StartPluginAction: func(ctx context.Context, d PerTillDirective, f func()) (PluginActionStart, string) {
			done = f
			_, _ = repo.Begin(ctx, d.DirectiveID, "run_plugin_action")
			return PluginActionStarted, ""
		},
		PluginActionRunning: func(string) bool { return true },
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	if err := Tick(ctx, testCfg(srv.URL), db, hooks); err != nil {
		t.Fatal(err)
	}
	cancel() // the check-in is long over when the worker finishes
	done()
	if len(cloud.results) != 0 {
		t.Fatal("a marker was posted as a result")
	}
	if _, err := repo.Interrupt(context.Background(), "a1", "x", `{"ok":false}`); err != nil {
		t.Fatal(err)
	}
	done()
	if len(cloud.results) != 1 {
		t.Fatalf("results %v", cloud.results)
	}
}

func TestTick_PluginActionRefusedAndBusy(t *testing.T) {
	ownDevice(t)
	db := testDB(t)
	state, reason := PluginActionBusy, ""
	hooks := Hooks{
		StartPluginAction:   func(context.Context, PerTillDirective, func()) (PluginActionStart, string) { return state, reason },
		PluginActionRunning: func(string) bool { return false },
	}
	cloud := &fakeCloud{directives: []map[string]any{perTillDirective("a1", "run_plugin_action")}}
	perTillTick(t, db, cloud, hooks)
	if len(cloud.results) != 0 {
		t.Fatalf("busy must leave it pending, posted %v", cloud.results)
	}
	state, reason = PluginActionRefused, "expired"
	perTillTick(t, db, cloud, hooks)
	if len(cloud.results) != 1 || cloud.results[0]["status"] != "failed" || cloud.results[0]["message"] != "expired" {
		t.Fatalf("results %v", cloud.results)
	}
}
