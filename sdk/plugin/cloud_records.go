package plugin

import (
	"encoding/json"
	"fmt"
)

// Plugin cloud records (ut-docs#8637, ADR-0270; permission "cloud:records",
// first-party plugins only, and a manifest cloud_records block naming each
// snapshot with its byte cap). Nothing here reaches the network: a put only
// queues the snapshot on the main till for core to upload.

// CloudPut is the outcome of CloudSnapshotPut.
type CloudPut int

const (
	// CloudQueued: stored as the latest version of the named snapshot.
	CloudQueued CloudPut = iota
	// CloudNotMain: this is not the main till; nothing was queued. Not an error.
	CloudNotMain
	// CloudNotAllowed: this shop is not allowed to upload it now (plan,
	// the shop's own switch, or a release core does not treat as first-party);
	// nothing was queued. Not an error: try again when something changes.
	CloudNotAllowed
)

// cloudStatusMax is the buffer cloud_records_status needs at most.
const cloudStatusMax = 64 << 10

// CloudSnapshotPut queues v as the latest version of the snapshot name
// declared in cloud_records.snapshots, replacing any queued version. v must
// marshal to JSON within the declared max_bytes. ErrDenied: cloud:records not
// granted, the name not declared or v over its cap; ErrInvalid: empty name or
// payload. It never blocks the sale path.
func CloudSnapshotPut(name string, v any) (CloudPut, error) {
	p, err := json.Marshal(v)
	if err != nil {
		return CloudNotAllowed, err
	}
	n := rawCloudSnapshotPut([]byte(name), p)
	if n < 0 {
		return CloudNotAllowed, codeErr("cloud_snapshot_put", n)
	}
	switch n {
	case 0:
		return CloudQueued, nil
	case 1:
		return CloudNotMain, nil
	}
	return CloudNotAllowed, nil
}

// CloudSnapshotStatus is one snapshot's upload state: counts and codes,
// never content.
type CloudSnapshotStatus struct {
	Name        string `json:"name"`
	Bytes       int    `json:"bytes"`
	Queued      int    `json:"queued"`
	LastSent    string `json:"last_sent"`
	LastRefusal string `json:"last_refusal"`
}

// CloudRecordsStatus lists this plugin's queued snapshots.
func CloudRecordsStatus() ([]CloudSnapshotStatus, error) {
	out, err := bufCall("cloud_records_status", cloudStatusMax, rawCloudRecordsStatus)
	if err != nil {
		return nil, err
	}
	var rows []CloudSnapshotStatus
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("ut cloud_records_status: decode: %w", err)
	}
	return rows, nil
}
