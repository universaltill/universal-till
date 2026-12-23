package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

// errFirstPartyUnverified: the installed release could not be verified now.
var errFirstPartyUnverified = errors.New("first-party release not verifiable now")

func (p pluginEventPorts) IsReplica(ctx context.Context) (bool, error) {
	return data.NewSettingsRepo(p.d.Db).IsReplica(ctx)
}

func (p pluginEventPorts) PluginActive(ctx context.Context, pluginID string) (bool, error) {
	return data.NewPluginRepo(p.d.Db).PluginActive(ctx, pluginID)
}

func (p pluginEventPorts) EventNameAllowed(pluginID, event string) bool {
	return plugins.CheckPluginEventName(pluginID, event) == nil
}

// FirstParty: the same first-party-release gate as cloud_snapshot_put
// (cloudRecordsEnv.FirstParty): the installed release verifies again and
// carries the first-party publisher signature (independent review
// 2026-12-23 B). A refusal is never cached.
func (p pluginEventPorts) FirstParty(ctx context.Context, pluginID string) (bool, error) {
	// One verdict, one branch (review S1): asking twice could see "no
	// manifest" and then "yes" mid-update and answer a final no. A release
	// that could not be verified right now (being replaced, unreadable) is
	// not ready; only a verified "not ours" is final (review I3).
	switch tapFirstPartyVerdictCached(ctx, p.d, pluginID) {
	case firstPartyYes:
		return true, nil
	case firstPartyNo:
		return false, nil
	default:
		return false, errFirstPartyUnverified
	}
}

func (p pluginEventPorts) PermissionGranted(ctx context.Context, pluginID, permission string) (bool, error) {
	return plugins.CheckPermissionGranted(ctx, p.d.Db, pluginID, permission)
}

func (p pluginEventPorts) HasHook(ctx context.Context, pluginID, event string) (bool, error) {
	return data.NewPluginRepo(p.d.Db).HasActiveHook(ctx, pluginID, event)
}

// Ask asks the plugin. A state that passes is reported as
// plugineventdeliver.ErrNotReady (independent review 2026-12-23 A): the
// runtime could not run the call (plugins.IsPassingCallError: no free call
// slot, killed at its deadline, module reloading), or nobody answered
// because the plugin is not on the bus (reloading during an update). A
// plugin on the bus that answers nothing has declined: that stays final.
func (p pluginEventPorts) Ask(ctx context.Context, pluginID, event string, payload json.RawMessage) ([]byte, bool, error) {
	raw, answered, err := boundedAskPlugin(ctx, p.d, "pages.cloudPluginEvent", pluginID, event, payload, cloudPluginEventTimeout)
	if err != nil && plugins.IsPassingCallError(err) {
		return nil, false, fmt.Errorf("%w: %w", plugineventdeliver.ErrNotReady, err)
	}
	if err == nil && !answered && !slices.Contains(plugins.SharedBus(p.d.Db).SubscriberIDs(event), pluginID) {
		return nil, false, plugineventdeliver.ErrNotReady
	}
	return raw, answered, err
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
	var notReady *plugineventdeliver.NotReadyError
	switch {
	case errors.Is(err, plugineventdeliver.ErrRetry):
		return "", cloudsync.ErrPluginEventRetry
	case errors.As(err, &notReady):
		return "", cloudsync.PluginEventNotReady(notReady.Code)
	}
	return answer, err
}
