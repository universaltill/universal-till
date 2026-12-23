package plugins

import (
	"context"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8637 (ADR-0270 section 3: the gate is checked per upload too). A
// snapshot queued while the gate was open is not sent once the gate closed.

func TestCloudSnapshotUploadAllowed_8637(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*cloudOpts)
		snap string
		want bool
	}{
		{"all open", func(*cloudOpts) {}, "availability", true},
		{"permission not granted", func(o *cloudOpts) { o.granted = false }, "availability", false},
		{"not first party", func(o *cloudOpts) { o.firstParty = false }, "availability", false},
		{"plan lacks the capability", func(o *cloudOpts) { o.plan = false }, "availability", false},
		{"shop setting off", func(o *cloudOpts) { o.settingOn = false }, "availability", false},
		{"replica", func(o *cloudOpts) { o.replica = true }, "availability", false},
		{"held purpose", func(o *cloudOpts) { o.purpose = "held" }, "availability", false},
		{"name not declared", func(*cloudOpts) {}, "other", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := allowed()
			c.mut(&o)
			e := newCloudEnv(t, o)
			if got := CloudSnapshotUploadAllowed(context.Background(), e.d, cloudPlugin, c.snap); got != c.want {
				t.Fatalf("allowed = %v, want %v", got, c.want)
			}
		})
	}
	t.Run("plugin switched off", func(t *testing.T) {
		e := newCloudEnv(t, allowed())
		if _, err := e.d.Exec(`UPDATE plugins SET is_active = 0 WHERE id = ?`, cloudPlugin); err != nil {
			t.Fatal(err)
		}
		if CloudSnapshotUploadAllowed(context.Background(), e.d, cloudPlugin, "availability") {
			t.Fatal("an inactive plugin's snapshot must not be sent")
		}
	})
	t.Run("no env fails closed", func(t *testing.T) {
		e := newCloudEnv(t, allowed())
		SetCloudRecordsEnv(nil)
		if CloudSnapshotUploadAllowed(context.Background(), e.d, cloudPlugin, "availability") {
			t.Fatal("no env must refuse")
		}
	})
}

// ADR-0270 section 5 (ut-docs#8637): a snapshot whose upload a person
// switched off is deleted in the cloud. CloudSnapshotSwitchedOff tells that
// apart from a gate that is only closed for a while or for a reason the
// cloud knows itself (plan, first-party check, satellite): those never
// delete. A read failure never deletes either.
func TestCloudSnapshotSwitchedOff_8637(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*cloudOpts)
		snap string
		want bool
	}{
		{"all open", func(*cloudOpts) {}, "availability", false},
		{"plugin's own setting off", func(o *cloudOpts) { o.settingOn = false }, "availability", true},
		{"cloud:records revoked", func(o *cloudOpts) { o.granted = false }, "availability", true},
		{"plan lacks the capability: the cloud knows", func(o *cloudOpts) { o.plan = false }, "availability", false},
		{"not first party", func(o *cloudOpts) { o.firstParty = false }, "availability", false},
		{"satellite till", func(o *cloudOpts) { o.replica = true; o.settingOn = false }, "availability", false},
		{"name no longer declared", func(*cloudOpts) {}, "other", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := allowed()
			c.mut(&o)
			e := newCloudEnv(t, o)
			if got := CloudSnapshotSwitchedOff(context.Background(), e.d, cloudPlugin, c.snap); got != c.want {
				t.Fatalf("switched off = %v, want %v", got, c.want)
			}
		})
	}
	t.Run("plugin switched off", func(t *testing.T) {
		e := newCloudEnv(t, allowed())
		if _, err := e.d.Exec(`UPDATE plugins SET is_active = 0 WHERE id = ?`, cloudPlugin); err != nil {
			t.Fatal(err)
		}
		if !CloudSnapshotSwitchedOff(context.Background(), e.d, cloudPlugin, "availability") {
			t.Fatal("a plugin switched off must have its snapshots deleted")
		}
	})
}

// Uninstall purges the plugin's queued snapshots and queues the cloud delete
// of each one the cloud holds (ADR-0270 section 5).
func TestUninstallQueuesCloudSnapshotDeletes_8637(t *testing.T) {
	e := newCloudEnv(t, allowed())
	repo := data.NewCloudSnapshotRepo(e.d)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, n := range []string{"availability", "draft"} {
		if _, _, err := repo.Put(ctx, cloudPlugin, n, []byte(`{"v":1}`), now); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.MarkSent(ctx, cloudPlugin, "availability", 1, now); err != nil {
		t.Fatal(err)
	}
	if err := UninstallPlugin(ctx, e.d, cloudPlugin); err != nil {
		t.Fatal(err)
	}
	if e.rows() != 0 {
		t.Fatal("queued snapshots left after uninstall")
	}
	got, err := repo.PendingDeletes(ctx, 10)
	if err != nil || len(got) != 1 || got[0] != (data.CloudSnapshotRef{PluginID: cloudPlugin, Name: "availability"}) {
		t.Fatalf("pending deletes %v err %v, want the one the cloud holds", got, err)
	}
}
