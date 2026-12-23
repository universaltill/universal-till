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

// ADR-0270 section 5 (ut-docs#8637, review G2): what the till sees of a
// declared snapshot's upload switch. on/off decide the cloud delete; known
// is false where the till cannot or must not tell (a satellite, a name the
// manifest no longer declares, a read failure), and then nothing changes.
// The plan and the first-party check are not part of it: the cloud knows
// those itself.
func TestCloudSnapshotSwitchState_8637(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*cloudOpts)
		snap string
		want data.CloudSnapshotSwitch
	}{
		{"all open", func(*cloudOpts) {}, "availability", data.SnapshotSwitchOn},
		{"plugin's own setting off: grant held", func(o *cloudOpts) { o.settingOn = false }, "availability", data.SnapshotSwitchOffGrantHeld},
		{"cloud:records revoked", func(o *cloudOpts) { o.granted = false }, "availability", data.SnapshotSwitchOff},
		{"revoked and setting off", func(o *cloudOpts) { o.granted = false; o.settingOn = false }, "availability", data.SnapshotSwitchOff},
		{"plan lacks the capability: the cloud knows", func(o *cloudOpts) { o.plan = false }, "availability", data.SnapshotSwitchOn},
		{"not first party: the cloud knows", func(o *cloudOpts) { o.firstParty = false }, "availability", data.SnapshotSwitchOn},
		{"satellite till", func(o *cloudOpts) { o.replica = true; o.settingOn = false }, "availability", data.SnapshotSwitchUnknown},
		{"name no longer declared", func(*cloudOpts) {}, "other", data.SnapshotSwitchUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := allowed()
			c.mut(&o)
			e := newCloudEnv(t, o)
			if got := CloudSnapshotSwitchState(context.Background(), e.d, cloudPlugin, c.snap); got != c.want {
				t.Fatalf("switch %v, want %v", got, c.want)
			}
		})
	}
	t.Run("plugin switched off", func(t *testing.T) {
		o := allowed()
		o.settingOn = false
		e := newCloudEnv(t, o)
		if _, err := e.d.Exec(`UPDATE plugins SET is_active = 0 WHERE id = ?`, cloudPlugin); err != nil {
			t.Fatal(err)
		}
		if got := CloudSnapshotSwitchState(context.Background(), e.d, cloudPlugin, "availability"); got != data.SnapshotSwitchOff {
			t.Fatalf("switch %v: a plugin switched off is off without a held grant", got)
		}
	})
}

// The declared function snapshots the till watches: plugins that asked for
// cloud:records (granted now or not), never a plugin that never held it.
func TestCloudSnapshotDeclared_8637(t *testing.T) {
	ref := data.CloudSnapshotRef{PluginID: cloudPlugin, Name: "availability"}
	e := newCloudEnv(t, allowed())
	if got := CloudSnapshotDeclared(context.Background(), e.d); len(got) != 1 || got[0] != ref {
		t.Fatalf("declared %v, want %v", got, ref)
	}
	if _, err := e.d.Exec(`UPDATE plugin_permissions SET granted = 0 WHERE plugin_id = ?`, cloudPlugin); err != nil {
		t.Fatal(err)
	}
	if got := CloudSnapshotDeclared(context.Background(), e.d); len(got) != 1 {
		t.Fatalf("declared %v: a revoked grant is still watched (its switch-off deletes)", got)
	}
	o := allowed()
	o.granted = false
	if got := CloudSnapshotDeclared(context.Background(), newCloudEnv(t, o).d); len(got) != 0 {
		t.Fatalf("declared %v for a plugin that never held cloud:records", got)
	}
	o = allowed()
	o.purpose = "held"
	if got := CloudSnapshotDeclared(context.Background(), newCloudEnv(t, o).d); len(got) != 0 {
		t.Fatalf("declared %v for a held snapshot", got)
	}
}

// Uninstall purges the plugin's queued snapshots and owes a cloud delete for
// every declared function snapshot switched on at that moment (names read
// from its manifest before removal), even one this till never uploaded.
func TestUninstallQueuesCloudSnapshotDeletes_8637(t *testing.T) {
	ctx := context.Background()
	e := newCloudEnv(t, allowed())
	repo := data.NewCloudSnapshotRepo(e.d)
	if _, _, err := repo.Put(ctx, cloudPlugin, "availability", []byte(`{"v":1}`), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := UninstallPlugin(ctx, e.d, cloudPlugin); err != nil {
		t.Fatal(err)
	}
	if e.rows() != 0 {
		t.Fatal("queued snapshots left after uninstall")
	}
	got, err := repo.PendingDeletes(ctx, time.Now().UTC(), 10)
	if err != nil || len(got) != 1 || got[0].PluginID != cloudPlugin || got[0].Name != "availability" {
		t.Fatalf("pending deletes %+v err %v", got, err)
	}

	t.Run("never put, but on", func(t *testing.T) {
		e := newCloudEnv(t, allowed())
		if err := UninstallPlugin(ctx, e.d, cloudPlugin); err != nil {
			t.Fatal(err)
		}
		if got, _ := data.NewCloudSnapshotRepo(e.d).PendingDeletes(ctx, time.Now().UTC(), 10); len(got) != 1 {
			t.Fatalf("pending %v, want one delete for the declared snapshot", got)
		}
	})
	t.Run("never held cloud:records", func(t *testing.T) {
		o := allowed()
		o.granted = false
		e := newCloudEnv(t, o)
		if err := UninstallPlugin(ctx, e.d, cloudPlugin); err != nil {
			t.Fatal(err)
		}
		if got, _ := data.NewCloudSnapshotRepo(e.d).PendingDeletes(ctx, time.Now().UTC(), 10); len(got) != 0 {
			t.Fatalf("pending %v for a plugin that never held cloud:records", got)
		}
	})
}
