//go:build !wasip1

package plugin

import "testing"

func TestCloudSnapshotPut_FakeHost_8637(t *testing.T) {
	h := NewFakeHost()
	h.CloudSnapshotMax = map[string]int{"availability": 64}
	UseFakeHost(t, h)
	if got, err := CloudSnapshotPut("availability", map[string]int{"v": 1}); err != nil || got != CloudQueued {
		t.Fatalf("put = %v %v, want queued", got, err)
	}
	if _, err := CloudSnapshotPut("other", 1); err == nil || err.(*Error).Code != ErrDenied.Code {
		t.Fatalf("undeclared = %v, want denied", err)
	}
	rows, err := CloudRecordsStatus()
	if err != nil || len(rows) != 1 || rows[0].Name != "availability" || rows[0].Queued != 1 {
		t.Fatalf("status = %+v %v", rows, err)
	}
	h.CloudBlocked = true
	if got, err := CloudSnapshotPut("availability", 1); err != nil || got != CloudNotAllowed {
		t.Fatalf("blocked = %v %v, want not allowed", got, err)
	}
	h.Replica = true
	if got, err := CloudSnapshotPut("availability", 1); err != nil || got != CloudNotMain {
		t.Fatalf("replica = %v %v, want not main", got, err)
	}
}
