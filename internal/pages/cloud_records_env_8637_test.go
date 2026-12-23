package pages

import "testing"

// ADR-0270 section 5 (ut-docs#8637): the upload's environment carries the
// declared snapshots and their switch state, so a snapshot is deleted in the
// cloud when its upload is switched off on this till.
func TestCloudRecordsSnapshotEnv_Wired(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	env := cloudRecordsSnapshotEnv(dp)
	if env == nil || env.Allowed == nil || env.Version == nil || env.Declared == nil || env.SwitchState == nil {
		t.Fatalf("env %+v: the upload gate, version, declared list and switch state must all be wired", env)
	}
}
