package plugins

import (
	"context"
	"testing"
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
