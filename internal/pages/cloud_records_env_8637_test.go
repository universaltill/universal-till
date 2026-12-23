package pages

import "testing"

// ADR-0270 section 5 (ut-docs#8637): the upload's environment carries the
// switch-off check, so a snapshot the cloud holds is deleted there when its
// upload is switched off on this till.
func TestCloudRecordsSnapshotEnv_Wired(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	env := cloudRecordsSnapshotEnv(dp)
	if env == nil || env.Allowed == nil || env.Version == nil || env.SwitchedOff == nil {
		t.Fatalf("env %+v: the upload gate, version and switch-off check must all be wired", env)
	}
}
