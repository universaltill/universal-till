package cloudsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// The per-till directives (shop-config-v1 4.4 and 4.5, ut-docs#7436): any
// till role, addressed by device_id (deviceTargetedTypes). This package only
// decodes the envelope; the seal, the manifest rules and the writes live in
// internal/pluginsecretapply, wired from internal/pages.

const (
	typePerTillValue = "set_till_plugin_setting"
	typePluginAction = "run_plugin_action"
	// actionInterrupted / actionFailedData: the outcome of an action whose
	// marker outlived the process that ran it. It is unknown whether the plugin
	// reached its provider, so it is never run again.
	actionInterrupted = "action_interrupted"
	actionFailedData  = `{"ok":false,"message_key":"plugin.action.failed"}`
	// donePostTimeout bounds the result post a finished worker makes itself.
	donePostTimeout = 15 * time.Second
)

// PerTillDirective is a decoded per-till directive: Name is the setting key
// or the action id.
type PerTillDirective struct {
	DirectiveID, PluginID, Name, SecretSealed string
}

// PluginActionStart is what Hooks.StartPluginAction did.
type PluginActionStart int

const (
	// PluginActionBusy: not now (a slot is taken, the manifest cannot be read);
	// the directive stays pending.
	PluginActionBusy PluginActionStart = iota
	// PluginActionStarted: the in-flight marker is stored and a worker runs it.
	PluginActionStarted
	// PluginActionRefused: terminal, with a reason code; the plugin was not asked.
	PluginActionRefused
)

func decodePerTill(d directive, nameField string) (PerTillDirective, bool) {
	str := func(k string) string { s, _ := d.Payload[k].(string); return s }
	out := PerTillDirective{DirectiveID: d.ID, PluginID: str("plugin_id"), Name: str(nameField), SecretSealed: str("secret_sealed")}
	return out, out.PluginID != "" && out.Name != "" && out.SecretSealed != ""
}

// handlePluginAction never waits for the plugin: it starts a worker (at most
// once per directive id) and returns. A stored result is re-posted; a marker of
// a run that is still going is left alone.
func handlePluginAction(ctx context.Context, cfg *config.Config, db *sql.DB, d directive, hooks Hooks) {
	repo := data.NewDirectiveResultsRepo(db)
	stored, found, err := repo.Get(ctx, d.ID)
	if err != nil {
		logging.L().Warnf("cloudsync: directive %s (%s) left pending: read stored result: %v", d.ID, d.Type, err)
		return
	}
	if found && stored.Status == data.DirectiveStatusRunning {
		if hooks.PluginActionRunning != nil && hooks.PluginActionRunning(d.ID) {
			return
		}
		if _, err := repo.Interrupt(ctx, d.ID, actionInterrupted, actionFailedData); err != nil {
			logging.L().Warnf("cloudsync: directive %s (%s): %v", d.ID, d.Type, err)
			return
		}
	}
	if found {
		postPluginActionResult(ctx, cfg, repo, d.ID)
		return
	}
	refuse := func(reason string) {
		res := data.DirectiveResult{DirectiveID: d.ID, DirectiveType: d.Type, Status: "failed", Message: reason, Data: actionFailedData}
		if err := repo.Save(ctx, res); err != nil {
			logging.L().Errorf("cloudsync: directive %s (%s) result not stored: %v", d.ID, d.Type, err)
		}
		postStoredDirectiveResult(ctx, cfg, repo, res)
	}
	if hooks.StartPluginAction == nil {
		refuse(d.Type + " is not supported on this till")
		return
	}
	in, ok := decodePerTill(d, "action")
	if !ok {
		refuse("open_failed")
		return
	}
	bg := context.WithoutCancel(ctx)
	state, reason := hooks.StartPluginAction(ctx, in, func() {
		pctx, cancel := context.WithTimeout(bg, donePostTimeout)
		defer cancel()
		postPluginActionResult(pctx, cfg, repo, d.ID)
	})
	if state == PluginActionRefused {
		refuse(reason)
	}
}

// postPluginActionResult posts what is stored for id; a marker is no result.
func postPluginActionResult(ctx context.Context, cfg *config.Config, repo *data.DirectiveResultsRepo, id string) {
	res, found, err := repo.Get(ctx, id)
	if err != nil || !found || res.Status == data.DirectiveStatusRunning {
		return
	}
	postStoredDirectiveResult(ctx, cfg, repo, res)
}

// storedResultData is the data block a stored result is posted with.
func storedResultData(r data.DirectiveResult) map[string]any {
	if r.Data != "" {
		var m map[string]any
		if json.Unmarshal([]byte(r.Data), &m) == nil {
			return m
		}
	}
	return resultKeyData(r.MessageKey)
}
