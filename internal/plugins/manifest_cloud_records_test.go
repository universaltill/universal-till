package plugins

import (
	"encoding/json"
	"strings"
	"testing"
)

// ADR-0270 §1 (ut-docs#8637): the cloud_records declaration, its refusals and
// the signing position.

func cloudManifest(block string, perms ...string) *Manifest {
	m := &Manifest{ID: "com.universaltill.appointments", Permissions: perms,
		Settings: []ManifestSetting{{Key: "online_enabled", Type: SettingTypeBool}}}
	if block != "" {
		m.CloudRecords = json.RawMessage(block)
	}
	return m
}

const feedPBlock = `{"snapshots":[{"name":"projection","max_bytes":262144,"purpose":"function","personal":["staff","client_ref"],"requires_cap":"online_booking","requires_setting":"online_enabled"}]}`

func TestCloudRecords_ValidBlock(t *testing.T) {
	m := cloudManifest(feedPBlock, CloudRecordsPermission)
	if err := validateCloudRecords(m); err != nil {
		t.Fatal(err)
	}
	b, err := m.CloudRecordsBlock()
	if err != nil || b == nil {
		t.Fatalf("CloudRecordsBlock() = %v, %v", b, err)
	}
	s, ok := b.SnapshotDecl("projection")
	if !ok || s.Purpose != CloudPurposeFunction || s.MaxBytes != 262144 {
		t.Fatalf("SnapshotDecl = %+v, %v", s, ok)
	}
	if _, ok := b.SnapshotDecl("nope"); ok {
		t.Fatal("an undeclared snapshot was found")
	}
}

func TestCloudRecords_NoBlockIsFine(t *testing.T) {
	m := cloudManifest("")
	if err := validateCloudRecords(m); err != nil {
		t.Fatal(err)
	}
	if b, err := m.CloudRecordsBlock(); b != nil || err != nil {
		t.Fatalf("CloudRecordsBlock() = %v, %v", b, err)
	}
}

func TestCloudRecords_Refusals(t *testing.T) {
	long := strings.Repeat("a", 40)
	snaps := func(n int) string {
		var parts []string
		for i := 0; i < n; i++ {
			parts = append(parts, `{"name":"s`+string(rune('a'+i))+`","max_bytes":10,"purpose":"function","personal":[],"requires_cap":"online_booking","requires_setting":"online_enabled"}`)
		}
		return `{"snapshots":[` + strings.Join(parts, ",") + `]}`
	}
	cases := []struct {
		name, block string
		perms       []string
		want        string
	}{
		{"no permission", feedPBlock, nil, "needs the cloud:records permission"},
		{"unknown field", `{"snapshots":[{"name":"p","max_bytes":10,"purpose":"function","personal":[],"requires_cap":"online_booking","requires_setting":"online_enabled","url":"x"}]}`, []string{CloudRecordsPermission}, "unknown field"},
		{"unknown top field", `{"snapshots":[],"hosts":["x"]}`, []string{CloudRecordsPermission}, "unknown field"},
		{"trailing data", feedPBlock + `{}`, []string{CloudRecordsPermission}, "unexpected data"},
		{"not an object", `[1]`, []string{CloudRecordsPermission}, "cloud_records"},
		{"empty", `{}`, []string{CloudRecordsPermission}, "declares nothing"},
		{"bad name", `{"snapshots":[{"name":"Proj","max_bytes":10,"purpose":"function","personal":[],"requires_cap":"online_booking","requires_setting":"online_enabled"}]}`, []string{CloudRecordsPermission}, "must match"},
		{"name too long", `{"snapshots":[{"name":"` + long + `","max_bytes":10,"purpose":"function","personal":[],"requires_cap":"online_booking","requires_setting":"online_enabled"}]}`, []string{CloudRecordsPermission}, "must match"},
		{"duplicate", `{"snapshots":[{"name":"p","max_bytes":10,"purpose":"function","personal":[],"requires_cap":"online_booking","requires_setting":"online_enabled"},{"name":"p","max_bytes":10,"purpose":"function","personal":[],"requires_cap":"online_booking","requires_setting":"online_enabled"}]}`, []string{CloudRecordsPermission}, "twice"},
		{"too many snapshots", snaps(9), []string{CloudRecordsPermission}, "max 8"},
		{"snapshot too big", `{"snapshots":[{"name":"p","max_bytes":262145,"purpose":"function","personal":[],"requires_cap":"online_booking","requires_setting":"online_enabled"}]}`, []string{CloudRecordsPermission}, "max_bytes"},
		{"snapshot zero", `{"snapshots":[{"name":"p","max_bytes":0,"purpose":"function","personal":[],"requires_cap":"online_booking","requires_setting":"online_enabled"}]}`, []string{CloudRecordsPermission}, "max_bytes"},
		{"personal missing", `{"snapshots":[{"name":"p","max_bytes":10,"purpose":"function","requires_cap":"online_booking","requires_setting":"online_enabled"}]}`, []string{CloudRecordsPermission}, "must list personal"},
		{"personal health", `{"snapshots":[{"name":"p","max_bytes":10,"purpose":"function","personal":["health"],"requires_cap":"online_booking","requires_setting":"online_enabled"}]}`, []string{CloudRecordsPermission}, "personal"},
		{"personal twice", `{"snapshots":[{"name":"p","max_bytes":10,"purpose":"function","personal":["staff","staff"],"requires_cap":"online_booking","requires_setting":"online_enabled"}]}`, []string{CloudRecordsPermission}, "twice"},
		{"bad purpose", `{"snapshots":[{"name":"p","max_bytes":10,"purpose":"cache","personal":[]}]}`, []string{CloudRecordsPermission}, "purpose"},
		{"function without cap", `{"snapshots":[{"name":"p","max_bytes":10,"purpose":"function","personal":[]}]}`, []string{CloudRecordsPermission}, "requires_cap"},
		{"unknown cap", `{"snapshots":[{"name":"p","max_bytes":10,"purpose":"function","personal":[],"requires_cap":"free_money"}]}`, []string{CloudRecordsPermission}, "requires_cap"},
		{"function without setting", `{"snapshots":[{"name":"p","max_bytes":10,"purpose":"function","personal":[],"requires_cap":"online_booking"}]}`, []string{CloudRecordsPermission}, "requires_setting"},
		{"setting not declared", `{"snapshots":[{"name":"p","max_bytes":10,"purpose":"function","personal":[],"requires_cap":"online_booking","requires_setting":"nope"}]}`, []string{CloudRecordsPermission}, "requires_setting"},
		{"held with setting", `{"snapshots":[{"name":"p","max_bytes":10,"purpose":"held","personal":[],"requires_setting":"online_enabled"}]}`, []string{CloudRecordsPermission}, "no requires_cap or requires_setting"},
		{"held with cap", `{"snapshots":[{"name":"p","max_bytes":10,"purpose":"held","personal":[],"requires_cap":"online_booking","requires_setting":"online_enabled"}]}`, []string{CloudRecordsPermission}, "no requires_cap or requires_setting"},
		{"row too big", `{"records":[{"collection":"c","max_row_bytes":16385,"max_rows":10,"personal":[]}]}`, []string{CloudRecordsPermission}, "max_row_bytes"},
		{"too many rows", `{"records":[{"collection":"c","max_row_bytes":10,"max_rows":100001,"personal":[]}]}`, []string{CloudRecordsPermission}, "max_rows"},
		{"collection personal missing", `{"records":[{"collection":"c","max_row_bytes":10,"max_rows":10}]}`, []string{CloudRecordsPermission}, "must list personal"},
		{"too large block", `{"snapshots":[],"x":"` + strings.Repeat("a", MaxCloudRecordsBytes) + `"}`, []string{CloudRecordsPermission}, "bytes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateCloudRecords(cloudManifest(c.block, c.perms...))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to contain %q", err, c.want)
			}
		})
	}
}

func TestCloudRecords_HeldAndCollectionsDeclareFine(t *testing.T) {
	m := cloudManifest(`{"snapshots":[{"name":"board","max_bytes":1000,"purpose":"held","personal":["client"]}],"records":[{"collection":"appointments","max_row_bytes":2048,"max_rows":5000,"personal":["staff","client_ref"]}]}`, CloudRecordsPermission)
	if err := validateCloudRecords(m); err != nil {
		t.Fatal(err)
	}
}

// A manifest without the block signs byte-identically to before; with it the
// block is the last key, after connect (ut-cloud's CanonicalManifest mirror).
func TestCloudRecords_SigningPosition(t *testing.T) {
	plain := Manifest{ID: "x", Version: "1.0.0"}
	b, err := legacySignedBytes(plain)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "cloud_records") {
		t.Fatalf("a manifest without the block marshals cloud_records: %s", b)
	}
	with := Manifest{ID: "x", Version: "1.0.0", Connect: json.RawMessage(`{"a":1}`), CloudRecords: json.RawMessage(feedPBlock)}
	b, err = legacySignedBytes(with)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.HasSuffix(s, `,"cloud_records":`+feedPBlock+`}`) || strings.Index(s, `"connect"`) > strings.Index(s, `"cloud_records"`) {
		t.Fatalf("cloud_records is not the last key after connect: %s", s)
	}
}

// Only a first-party release gets cloud:records on install.
func TestInstallGrantsCloudRecordsOnlyToFirstParty(t *testing.T) {
	thirdParty := &Manifest{ID: "com.example.plugin", Permissions: []string{CloudRecordsPermission}}
	if installGrantsPermission(thirdParty, CloudRecordsPermission, false) {
		t.Fatal("a third-party release was granted cloud:records")
	}
	// A first-party id without the publisher signature is not first-party.
	idOnly := &Manifest{ID: FirstPartyIDPrefix + "appointments", Permissions: []string{CloudRecordsPermission}}
	if installGrantsPermission(idOnly, CloudRecordsPermission, false) != IsFirstPartyRelease(idOnly) {
		t.Fatal("the grant rule and IsFirstPartyRelease disagree")
	}
	if installGrantsPermission(idOnly, CloudRecordsPermission, true) {
		t.Fatal("an already declared permission was granted again")
	}
}

func TestCloudRecordsPermissionIsAllowListed(t *testing.T) {
	if err := validatePermissions(&Manifest{Permissions: []string{CloudRecordsPermission}}); err != nil {
		t.Fatal(err)
	}
}
