package plugins

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tetratelabs/wazero/api"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8637: cloud_snapshot_put / cloud_records_status (ADR-0270 s2, s3).

const cloudPlugin = "com.universaltill.cloudtest"

type fakeCloudEnv struct {
	firstParty bool
	plan       bool
}

func (f fakeCloudEnv) FirstParty(context.Context, string) bool { return f.firstParty }
func (f fakeCloudEnv) PlanAllows(_ context.Context, c string) bool {
	return f.plan && c == "online_booking"
}

func cloudPutManifest(purpose string, maxBytes int) string {
	extra := `,"requires_cap":"online_booking","requires_setting":"online_enabled"`
	if purpose == "held" {
		extra = ""
	}
	return fmt.Sprintf(`{"id":%q,"name":"t","version":"1.0.0","entrypoint":"./plugin.wasm","runtime":"wasm","permissions":["cloud:records"],`+
		`"settings":[{"key":"online_enabled","type":"bool","default_value":false}],`+
		`"cloud_records":{"snapshots":[{"name":"availability","max_bytes":%d,"purpose":%q,"personal":[]%s}]}}`, cloudPlugin, maxBytes, purpose, extra)
}

type cloudEnvT struct {
	t  *testing.T
	d  *sql.DB
	m  api.Module
	hs *hostState
}

type cloudOpts struct {
	granted, replica, firstParty, plan, settingOn bool
	purpose                                       string
	maxBytes                                      int
}

func newCloudEnv(t *testing.T, o cloudOpts) *cloudEnvT {
	t.Helper()
	d := hostfnTestDB(t)
	seedPlugin(t, d, cloudPlugin)
	if o.granted {
		grantPerm(t, d, cloudPlugin, CloudRecordsPermission)
	}
	if o.purpose == "" {
		o.purpose = "function"
	}
	if o.maxBytes == 0 {
		o.maxBytes = 1024
	}
	withInstalledManifest(t, cloudPlugin, cloudPutManifest(o.purpose, o.maxBytes))
	if o.replica {
		if _, err := d.Exec(`INSERT INTO settings (key, value, updated_at) VALUES ('sync.primary_url','http://main', ?)`, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	if o.settingOn {
		if err := data.NewPluginRepo(d).UpsertPluginSetting(context.Background(), cloudPlugin, "online_enabled", "true"); err != nil {
			t.Fatal(err)
		}
	}
	SetCloudRecordsEnv(fakeCloudEnv{firstParty: o.firstParty, plan: o.plan})
	t.Cleanup(func() { SetCloudRecordsEnv(nil) })
	return &cloudEnvT{t: t, d: d, m: publishTestMemory(t), hs: &hostState{pluginID: cloudPlugin, db: d}}
}

func allowed() cloudOpts {
	return cloudOpts{granted: true, firstParty: true, plan: true, settingOn: true}
}

func (e *cloudEnvT) ctx() context.Context { return withHostState(context.Background(), e.hs) }

func (e *cloudEnvT) put(name string, payload []byte) int32 {
	e.t.Helper()
	if !e.m.Memory().Write(0, []byte(name)) || !e.m.Memory().Write(1024, payload) {
		e.t.Fatal("write guest memory")
	}
	return hostCloudSnapshotPut(e.ctx(), e.m, 0, uint32(len(name)), 1024, uint32(len(payload)))
}

func (e *cloudEnvT) rows() int {
	var n int
	if err := e.d.QueryRow(`SELECT COUNT(*) FROM plugin_cloud_snapshot`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestCloudSnapshotPut_AllowedQueuesAndReplaces_8637(t *testing.T) {
	e := newCloudEnv(t, allowed())
	if got := e.put("availability", []byte(`{"v":1}`)); got != 0 {
		t.Fatalf("first put = %d, want 0", got)
	}
	if got := e.put("availability", []byte(`{"v":2}`)); got != 0 {
		t.Fatalf("second put = %d, want 0", got)
	}
	rev, payload := e.latest()
	if e.rows() != 1 || rev != 2 || payload != `{"v":2}` {
		t.Fatalf("rows=%d rev=%d payload=%s, want one row at rev 2 with the newer bytes", e.rows(), rev, payload)
	}
}

func TestCloudSnapshotPut_SameBytesDoNotMoveRev_8637(t *testing.T) {
	e := newCloudEnv(t, allowed())
	e.put("availability", []byte(`{"v":1}`))
	if got := e.put("availability", []byte(`{"v":1}`)); got != 0 {
		t.Fatalf("repeat put = %d, want 0", got)
	}
	if rev, _ := e.latest(); e.rows() != 1 || rev != 1 {
		t.Fatalf("rows=%d rev=%d, want rev 1 (identical bytes upload nothing new)", e.rows(), rev)
	}
}

func TestCloudSnapshotPut_EveryNoQueuesNothing_8637(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*cloudOpts)
		want int32
	}{
		{"additional till", func(o *cloudOpts) { o.replica = true }, 1},
		{"not first party", func(o *cloudOpts) { o.firstParty = false }, 2},
		{"plan lacks capability", func(o *cloudOpts) { o.plan = false }, 2},
		{"shop switch off", func(o *cloudOpts) { o.settingOn = false }, 2},
		{"held data", func(o *cloudOpts) { o.purpose = "held" }, 2},
		{"permission not granted", func(o *cloudOpts) { o.granted = false }, hostErrDenied},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := allowed()
			c.mod(&o)
			e := newCloudEnv(t, o)
			if got := e.put("availability", []byte(`{"v":1}`)); got != c.want {
				t.Fatalf("put = %d, want %d", got, c.want)
			}
			if n := e.rows(); n != 0 {
				t.Fatalf("%d rows queued, want 0", n)
			}
		})
	}
}

func TestCloudSnapshotPut_NoEnvFailsClosed_8637(t *testing.T) {
	e := newCloudEnv(t, allowed())
	SetCloudRecordsEnv(nil)
	if got := e.put("availability", []byte(`{}`)); got != 2 || e.rows() != 0 {
		t.Fatalf("put = %d rows = %d, want 2 and none", got, e.rows())
	}
}

func TestCloudSnapshotPut_UndeclaredOrOversizeIsDeniedAndAudited_8637(t *testing.T) {
	e := newCloudEnv(t, allowed())
	if got := e.put("other", []byte(`{}`)); got != hostErrDenied {
		t.Fatalf("undeclared = %d, want %d", got, hostErrDenied)
	}
	big := []byte(`"` + strings.Repeat("x", 2000) + `"`)
	if got := e.put("availability", big); got != hostErrDenied {
		t.Fatalf("over declared max_bytes = %d, want %d", got, hostErrDenied)
	}
	if e.rows() != 0 {
		t.Fatal("a refused put must queue nothing")
	}
}

func TestCloudSnapshotPut_BadArguments_8637(t *testing.T) {
	e := newCloudEnv(t, allowed())
	if got := hostCloudSnapshotPut(e.ctx(), e.m, 0, 0, 1024, 2); got != hostErrInvalid {
		t.Fatalf("empty name = %d, want %d", got, hostErrInvalid)
	}
	if got := hostCloudSnapshotPut(e.ctx(), e.m, 0, 4, 1024, 0); got != hostErrInvalid {
		t.Fatalf("empty payload = %d, want %d", got, hostErrInvalid)
	}
}

func TestCloudSnapshotPut_PerEventCallCap_8637(t *testing.T) {
	e := newCloudEnv(t, allowed())
	for i := 0; i < cloudCallsPerEvent; i++ {
		e.put("availability", []byte(fmt.Sprintf(`{"v":%d}`, i)))
	}
	if got := e.put("availability", []byte(`{}`)); got != hostErrQuota {
		t.Fatalf("call over the cap = %d, want %d", got, hostErrQuota)
	}
}

func TestCloudRecordsStatus_OwnRowsNoContent_8637(t *testing.T) {
	e := newCloudEnv(t, allowed())
	e.put("availability", []byte(`{"secret":"x"}`))
	n := hostCloudRecordsStatus(e.ctx(), e.m, 2048, 4096)
	if n <= 0 {
		t.Fatalf("status = %d", n)
	}
	b, _ := e.m.Memory().Read(2048, uint32(n))
	s := string(b)
	if !strings.Contains(s, `"name":"availability"`) || !strings.Contains(s, `"queued":1`) || strings.Contains(s, "secret") {
		t.Fatalf("status = %s, want name and queued, never content", s)
	}
}

func TestCloudHostFns_InertWithoutSandboxState_8637(t *testing.T) {
	e := newCloudEnv(t, allowed())
	if got := hostCloudSnapshotPut(context.Background(), e.m, 0, 1, 1024, 1); got >= 0 {
		t.Fatalf("put without host state = %d, want an error", got)
	}
}

func TestUninstallPlugin_DropsCloudSnapshots_8637(t *testing.T) {
	e := newCloudEnv(t, allowed())
	e.put("availability", []byte(`{}`))
	if err := UninstallPlugin(context.Background(), e.d, cloudPlugin); err != nil {
		t.Fatal(err)
	}
	if e.rows() != 0 {
		t.Fatal("uninstall must stop uploads: queued snapshots remain")
	}
}

func TestSettingIsOn_8637(t *testing.T) {
	for in, want := range map[string]bool{"true": true, `"true"`: true, `"TRUE"`: true, "false": false, `"no"`: false, "": false, "1": false} {
		if got := settingIsOn(in); got != want {
			t.Errorf("settingIsOn(%q) = %v, want %v", in, got, want)
		}
	}
}

func (e *cloudEnvT) latest() (rev int64, payload string) {
	e.t.Helper()
	if err := e.d.QueryRow(`SELECT rev, payload FROM plugin_cloud_snapshot WHERE plugin_id = ? AND name = 'availability'`, cloudPlugin).Scan(&rev, &payload); err != nil {
		e.t.Fatal(err)
	}
	return rev, payload
}

func TestCloudSnapshotUploadAllowed_ReRunsTheGate_8637(t *testing.T) {
	ctx := context.Background()
	e := newCloudEnv(t, allowed())
	if v, ok := CloudSnapshotUploadAllowed(ctx, e.d, cloudPlugin, "availability"); !ok || v != "1.0.0" {
		t.Fatalf("allowed = %q %v, want 1.0.0 true", v, ok)
	}
	if _, ok := CloudSnapshotUploadAllowed(ctx, e.d, cloudPlugin, "other"); ok {
		t.Fatal("an undeclared snapshot must not upload")
	}
	SetCloudRecordsEnv(fakeCloudEnv{firstParty: true, plan: false})
	if _, ok := CloudSnapshotUploadAllowed(ctx, e.d, cloudPlugin, "availability"); ok {
		t.Fatal("a lapsed plan must hold the row")
	}
}
