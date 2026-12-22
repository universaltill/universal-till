//go:build !wasip1

package plugin

import (
	"encoding/json"
	"slices"
)

func rawCloudSnapshotPut(name, payload []byte) int32 {
	h, denied := enter("cloud_snapshot_put")
	defer h.mu.Unlock()
	if denied {
		return ErrDenied.Code
	}
	if len(name) == 0 || len(name) > 32 || len(payload) == 0 || len(payload) > 256<<10 {
		return ErrInvalid.Code
	}
	limit, ok := h.CloudSnapshotMax[string(name)]
	if !ok || len(payload) > limit {
		return ErrDenied.Code
	}
	if h.Replica {
		return 1
	}
	if h.CloudBlocked {
		return 2
	}
	if h.CloudQueue == nil {
		h.CloudQueue = map[string][]byte{}
	}
	h.CloudQueue[string(name)] = slices.Clone(payload)
	return 0
}

func rawCloudRecordsStatus(dst []byte) int32 {
	h, denied := enter("cloud_records_status")
	defer h.mu.Unlock()
	if denied {
		return ErrDenied.Code
	}
	rows := []CloudSnapshotStatus{}
	for name, b := range h.CloudQueue {
		rows = append(rows, CloudSnapshotStatus{Name: name, Bytes: len(b), Queued: 1})
	}
	slices.SortFunc(rows, func(a, b CloudSnapshotStatus) int {
		if a.Name < b.Name {
			return -1
		}
		return 1
	})
	out, _ := json.Marshal(rows)
	return fill(dst, out)
}
