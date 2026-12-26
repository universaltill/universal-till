package plugins

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tetratelabs/wazero/api"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// Plugin cloud records host functions (ADR-0270 section 2, ut-docs#8637):
// cloud_snapshot_put and cloud_records_status. Nothing here touches the
// network: a put only replaces the queued snapshot in plugin_cloud_snapshot;
// the upload is a separate step that reads that queue. The plugin never names
// a destination and never learns a URL.
//
// cloud_snapshot_put(name, bytes) i32:
//
//	0   queued (replaces any queued version; the same bytes again is still 0)
//	1   this till is not the main till: ignored (nothing queued)
//	2   not allowed for this shop now (the gate, below): nothing queued,
//	    not an error
//	-2  cloud:records not granted, the name is not declared, or the bytes
//	    are over the declared max_bytes (audited)
//	-3  internal
//	-4  bad arguments (empty or oversized name, unreadable guest memory)
//	-5  over the per-event call cap
//
// The gate (ADR-0270 section 3, in this order; a "no" queues nothing):
//  1. the plugin is installed and its manifest declares the snapshot (above);
//  2. this is the main till;
//  3. the snapshot is `purpose: function` (held data waits for ADR-0255);
//  4. the installed release is first-party, verified again now;
//  5. the effective plan includes the snapshot's requires_cap;
//  6. a manager has switched the plugin's requires_setting on.
//
// The deployment switch is the cloud's: it answers feature_off on ingest.

// cloudCallsPerEvent caps cloud_* calls in one event.
const cloudCallsPerEvent = 64

// CloudRecordsEnv answers what the gate cannot know inside this package. A
// nil env (nothing registered) refuses every upload: fail closed.
type CloudRecordsEnv interface {
	// FirstParty: the plugin's installed release verifies again now and is
	// signed by the first-party publisher key (IsFirstPartyRelease).
	FirstParty(ctx context.Context, pluginID string) bool
	// PlanAllows: the shop's effective plan includes the named capability.
	PlanAllows(ctx context.Context, capability string) bool
}

var cloudRecordsEnv atomic.Pointer[CloudRecordsEnv]

// SetCloudRecordsEnv registers the gate's environment (nil clears it).
func SetCloudRecordsEnv(env CloudRecordsEnv) {
	if env == nil {
		cloudRecordsEnv.Store(nil)
		return
	}
	cloudRecordsEnv.Store(&env)
}

func currentCloudRecordsEnv() CloudRecordsEnv {
	if p := cloudRecordsEnv.Load(); p != nil {
		return *p
	}
	return nil
}

// cloudRecordsGate runs what every cloud_* call shares: a host state, the
// per-event call cap, the cloud:records grant (-2, audited) and the plugin's
// declared block.
func cloudRecordsGate(ctx context.Context) (*hostState, *CloudRecordsBlock, int32) {
	s, ok := stateFrom(ctx)
	if !ok {
		return nil, nil, stateErr(ctx)
	}
	s.cloudCalls++
	if s.cloudCalls > cloudCallsPerEvent {
		return nil, nil, hostErrQuota
	}
	if err := CheckPermission(ctx, s.db, s.pluginID, CloudRecordsPermission); err != nil {
		return nil, nil, hostErrDenied
	}
	if !loadManifestFacts(ctx, s) {
		return nil, nil, hostErrDenied // no readable installed manifest: fail closed
	}
	return s, s.cloudRecords, 0
}

func cloudDeny(ctx context.Context, s *hostState, why string) int32 {
	if err := auditPermissionDenial(ctx, s.db, s.pluginID, CloudRecordsPermission, why); err != nil {
		logging.L().Warnf("failed to audit cloud records denial: %v", err)
	}
	return hostErrDenied
}

func hostCloudSnapshotPut(ctx context.Context, m api.Module, namePtr, nameLen, payPtr, payLen uint32) int32 {
	s, block, code := cloudRecordsGate(ctx)
	if code != 0 {
		return code
	}
	if nameLen == 0 || nameLen > 32 || payLen == 0 || payLen > data.CloudSnapshotMaxBytes {
		return hostErrInvalid
	}
	nameB, nok := readGuest(m, namePtr, nameLen)
	payB, pok := readGuest(m, payPtr, payLen)
	if !nok || !pok {
		return hostErrInvalid
	}
	name := string(nameB)
	decl, declared := block.SnapshotDecl(name)
	if !declared {
		return cloudDeny(ctx, s, "snapshot "+name+" not in manifest cloud_records.snapshots")
	}
	if int(payLen) > decl.MaxBytes {
		return hostErrDenied // over the declared cap
	}
	replica, err := isReplica(ctx, s)
	if err != nil {
		return hostErrInternal
	}
	if replica {
		return 1
	}
	if !cloudSnapshotAllowed(ctx, s.db, s.pluginID, decl) {
		return 2
	}
	_, _, err = data.NewCloudSnapshotRepo(s.db).Put(ctx, s.pluginID, name, bytes.Clone(payB), time.Now().UTC())
	switch {
	case err == nil:
		return 0
	case errors.Is(err, data.ErrCloudSnapshotTooLarge):
		return hostErrDenied
	}
	logging.L().Warnf("[wasm:%s] cloud_snapshot_put: %v", s.pluginID, err)
	return hostErrInternal
}

// cloudSnapshotAllowed is gate items 3 to 6 (see the file comment). Any
// failure to read an input is a "no", never a guess.
func cloudSnapshotAllowed(ctx context.Context, db *sql.DB, pluginID string, decl CloudSnapshotDecl) bool {
	if decl.Purpose != CloudPurposeFunction {
		return false
	}
	env := currentCloudRecordsEnv()
	if env == nil || !env.FirstParty(ctx, pluginID) || !env.PlanAllows(ctx, decl.RequiresCap) {
		return false
	}
	raw, found, err := data.NewPluginRepo(db).GetPluginSetting(ctx, pluginID, decl.RequiresSetting)
	if err != nil || !found {
		return false
	}
	return settingIsOn(raw)
}

// CloudSnapshotUploadAllowed is the gate again, at upload time (ADR-0270
// section 3: per item, per upload): the plugin is installed and active, holds
// cloud:records, its installed manifest still declares the snapshot, this is
// the main till, and gate items 3 to 6 hold now. A "no" sends nothing; the
// queued row stays. Any read failure is a "no".
func CloudSnapshotUploadAllowed(ctx context.Context, db *sql.DB, pluginID, name string) bool {
	active, err := data.NewPluginRepo(db).PluginActive(ctx, pluginID)
	if err != nil || !active {
		return false
	}
	if granted, err := CheckPermissionGranted(ctx, db, pluginID, CloudRecordsPermission); err != nil || !granted {
		return false
	}
	m, ok, err := InstalledManifest(ctx, db, pluginID)
	if err != nil || !ok || m == nil {
		return false
	}
	block, err := m.CloudRecordsBlock()
	if err != nil {
		return false
	}
	decl, declared := block.SnapshotDecl(name)
	if !declared {
		return false
	}
	if replica, err := data.NewSettingsRepo(db).IsReplica(ctx); err != nil || replica {
		return false
	}
	return cloudSnapshotAllowed(ctx, db, pluginID, decl)
}

// CloudSnapshotSwitchState is what the till sees of a declared snapshot's
// upload switch (ADR-0270 section 5, contract B2 "feature off" (b), review
// G2). Off: the plugin is switched off or not installed, or it no longer
// holds cloud:records. OffGrantHeld: active, holds the grant, and only its
// own requires_setting is off (at first sight this owes one delete). On:
// none of those. Unknown on a satellite, for a name the installed manifest
// does not declare as a function snapshot, and on any read failure: nothing
// is decided on a guess. The plan and the first-party check are not part of
// it: the cloud knows those itself.
func CloudSnapshotSwitchState(ctx context.Context, db *sql.DB, pluginID, name string) data.CloudSnapshotSwitch {
	if replica, err := data.NewSettingsRepo(db).IsReplica(ctx); err != nil || replica {
		return data.SnapshotSwitchUnknown
	}
	active, err := data.NewPluginRepo(db).PluginActive(ctx, pluginID)
	if err != nil {
		return data.SnapshotSwitchUnknown
	}
	if !active {
		return data.SnapshotSwitchOff
	}
	granted, err := CheckPermissionGranted(ctx, db, pluginID, CloudRecordsPermission)
	if err != nil {
		return data.SnapshotSwitchUnknown
	}
	if !granted {
		return data.SnapshotSwitchOff
	}
	decl, ok := functionSnapshotDecl(ctx, db, pluginID, name)
	if !ok {
		return data.SnapshotSwitchUnknown
	}
	raw, found, err := data.NewPluginRepo(db).GetPluginSetting(ctx, pluginID, decl.RequiresSetting)
	if err != nil {
		return data.SnapshotSwitchUnknown
	}
	if found && settingIsOn(raw) {
		return data.SnapshotSwitchOn
	}
	return data.SnapshotSwitchOffGrantHeld
}

// CloudSnapshotDeclared lists the declared function snapshots of every
// installed plugin that asked for cloud:records (granted now or not): the
// snapshots whose switch the main till watches. A plugin that never asked
// for it is never listed. Read failures leave a plugin out.
func CloudSnapshotDeclared(ctx context.Context, db *sql.DB) []data.CloudSnapshotRef {
	ids, err := data.NewPluginRepo(db).PluginIDsWithPermissionRow(ctx, CloudRecordsPermission)
	if err != nil {
		return nil
	}
	var out []data.CloudSnapshotRef
	for _, id := range ids {
		for _, n := range functionSnapshotNames(ctx, db, id) {
			out = append(out, data.CloudSnapshotRef{PluginID: id, Name: n})
		}
	}
	return out
}

// cloudSnapshotOnNames lists the plugin's declared function snapshots whose
// switch is on now (uninstall reads it before removing the plugin).
func cloudSnapshotOnNames(ctx context.Context, db *sql.DB, pluginID string) []string {
	var out []string
	for _, n := range functionSnapshotNames(ctx, db, pluginID) {
		if CloudSnapshotSwitchState(ctx, db, pluginID, n) == data.SnapshotSwitchOn {
			out = append(out, n)
		}
	}
	return out
}

func functionSnapshotNames(ctx context.Context, db *sql.DB, pluginID string) []string {
	m, ok, err := InstalledManifest(ctx, db, pluginID)
	if err != nil || !ok || m == nil {
		return nil
	}
	block, err := m.CloudRecordsBlock()
	if err != nil || block == nil {
		return nil
	}
	var out []string
	for _, d := range block.Snapshots {
		if d.Purpose == CloudPurposeFunction {
			out = append(out, d.Name)
		}
	}
	return out
}

func functionSnapshotDecl(ctx context.Context, db *sql.DB, pluginID, name string) (CloudSnapshotDecl, bool) {
	m, ok, err := InstalledManifest(ctx, db, pluginID)
	if err != nil || !ok || m == nil {
		return CloudSnapshotDecl{}, false
	}
	block, err := m.CloudRecordsBlock()
	if err != nil {
		return CloudSnapshotDecl{}, false
	}
	decl, declared := block.SnapshotDecl(name)
	if !declared || decl.Purpose != CloudPurposeFunction {
		return CloudSnapshotDecl{}, false
	}
	return decl, true
}

// settingIsOn reads a stored bool setting value (JSON true, or "true").
func settingIsOn(valueJSON string) bool {
	v := strings.TrimSpace(valueJSON)
	if v == "true" {
		return true
	}
	var s string
	return json.Unmarshal([]byte(v), &s) == nil && strings.EqualFold(strings.TrimSpace(s), "true")
}

// hostCloudRecordsStatus answers a JSON array [{name,bytes,queued,last_sent,
// last_refusal}] for this plugin's snapshots: counts and codes, never content.
func hostCloudRecordsStatus(ctx context.Context, m api.Module, dstPtr, dstCap uint32) int32 {
	s, _, code := cloudRecordsGate(ctx)
	if code != 0 {
		return code
	}
	rows, err := data.NewCloudSnapshotRepo(s.db).Status(ctx, s.pluginID)
	if err != nil {
		return hostErrInternal
	}
	out, err := json.Marshal(rows)
	if err != nil {
		return hostErrInternal
	}
	return writeGuest(m, dstPtr, dstCap, out)
}
