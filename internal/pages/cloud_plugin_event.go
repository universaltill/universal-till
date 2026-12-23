package pages

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugineventdeliver"
	"github.com/universaltill/universal-till/internal/plugins"
)

// plugin_event (ADR-0121 section 9, ut-docs#3162): the cloud addresses one
// event to one installed plugin on the main till. The rules live in
// internal/plugineventdeliver; this file only connects them to the plugin
// repository, the permission checks and the shared bus. No plugin is named.

// cloudPluginEventTimeout bounds one delivery, even if the handler ignores
// its context. The runtime's own event deadline is shorter.
const cloudPluginEventTimeout = 15 * time.Second

type pluginEventPorts struct{ d *common.Deps }

func (p pluginEventPorts) IsReplica(ctx context.Context) (bool, error) {
	return data.NewSettingsRepo(p.d.Db).IsReplica(ctx)
}

func (p pluginEventPorts) PluginActive(ctx context.Context, pluginID string) (bool, error) {
	return data.NewPluginRepo(p.d.Db).PluginActive(ctx, pluginID)
}

func (p pluginEventPorts) EventNameAllowed(pluginID, event string) bool {
	return plugins.CheckPluginEventName(pluginID, event) == nil
}

func (p pluginEventPorts) PermissionGranted(ctx context.Context, pluginID, permission string) (bool, error) {
	return plugins.CheckPermissionGranted(ctx, p.d.Db, pluginID, permission)
}

func (p pluginEventPorts) HasHook(ctx context.Context, pluginID, event string) (bool, error) {
	return data.NewPluginRepo(p.d.Db).HasActiveHook(ctx, pluginID, event)
}

func (p pluginEventPorts) Ask(ctx context.Context, pluginID, event string, payload json.RawMessage) ([]byte, bool, error) {
	return boundedAskPlugin(ctx, p.d, "pages.cloudPluginEvent", pluginID, event, payload, cloudPluginEventTimeout)
}

// Audit: who was asked what, and the outcome. Never the payload or the answer.
func (p pluginEventPorts) Audit(ctx context.Context, pluginID, event, result string) {
	auditCloudDirective(ctx, p.d, "plugin", pluginID, "cloud_plugin_event", map[string]any{"via": "cloud", "event": event, "result": result})
}

// cloudDeliverPluginEvent is cloudsync.Hooks.DeliverPluginEvent.
func cloudDeliverPluginEvent(ctx context.Context, d *common.Deps, in cloudsync.PluginEventDirective) (string, error) {
	answer, err := plugineventdeliver.Deliver(ctx, pluginEventPorts{d: d}, plugineventdeliver.Event{
		DirectiveID: in.DirectiveID, PluginID: in.PluginID, Event: in.Event, Payload: in.Payload,
	})
	if errors.Is(err, plugineventdeliver.ErrRetry) {
		return "", cloudsync.ErrPluginEventRetry
	}
	return answer, err
}
