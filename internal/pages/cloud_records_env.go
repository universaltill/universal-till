package pages

import (
	"context"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// cloudRecordsEnv answers the two questions the cloud_snapshot_put gate
// cannot (ADR-0270 section 3, ut-docs#8637): is the plugin's installed
// release Universal Till's own, and does the shop's plan include the
// capability. Nothing is cached beyond tapFirstParty's 30 s pass cache.
type cloudRecordsEnv struct{ d *common.Deps }

// wireCloudRecords registers the gate environment for cloud_snapshot_put,
// and the same gate, asked again per upload, for the upload step
// (cloudsync.PluginSnapshotLoop; ADR-0270 section 3).
func wireCloudRecords(d *common.Deps) {
	plugins.SetCloudRecordsEnv(cloudRecordsEnv{d: d})
	cloudsync.SetPluginSnapshotEnv(cloudRecordsSnapshotEnv(d))
}

// cloudRecordsSnapshotEnv is the upload's environment: the gate asked per
// upload, the installed version, and the switch-off check that makes the
// main till delete a snapshot the cloud holds (ADR-0270 section 5).
func cloudRecordsSnapshotEnv(d *common.Deps) *cloudsync.PluginSnapshotEnv {
	return &cloudsync.PluginSnapshotEnv{
		Allowed: func(ctx context.Context, pluginID, name string) bool {
			return plugins.CloudSnapshotUploadAllowed(ctx, d.Db, pluginID, name)
		},
		Version: func(ctx context.Context, pluginID string) string {
			v, _, _ := data.NewPluginRepo(d.Db).GetInstalledPluginVersion(ctx, pluginID)
			return v
		},
		Declared: func(ctx context.Context) []data.CloudSnapshotRef {
			return plugins.CloudSnapshotDeclared(ctx, d.Db)
		},
		SwitchState: func(ctx context.Context, pluginID, name string) data.CloudSnapshotSwitch {
			return plugins.CloudSnapshotSwitchState(ctx, d.Db, pluginID, name)
		},
	}
}

func (e cloudRecordsEnv) FirstParty(ctx context.Context, pluginID string) bool {
	return tapFirstPartyCached(ctx, e.d, pluginID, false)
}

// cloudCapabilityFloor is the plan rung a gated capability needs. Online
// booking sits at Local Plus, the rung of ADR-0262 Booksy (ADR-0267 plan gate).
var cloudCapabilityFloor = map[string]entitlement.Plan{
	"online_booking": entitlement.PlanLocalPlus,
}

func (e cloudRecordsEnv) PlanAllows(ctx context.Context, capability string) bool {
	floor, ok := cloudCapabilityFloor[capability]
	if !ok || e.d == nil || e.d.Settings == nil {
		return false
	}
	return entitlement.PlanAtLeast(entitlement.EffectivePlan(ctx, e.d.Settings, time.Now()), floor)
}
