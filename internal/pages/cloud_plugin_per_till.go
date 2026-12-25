package pages

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pluginsecretapply"
)

// The per-till directives of shop-config-v1 4.4 and 4.5 (ut-docs#7436) on
// whichever till they name: one register-scope plugin setting, or one declared
// plugin action (pair a reader, test the connection). cloudsync decodes the
// envelope, internal/pluginsecretapply holds every rule, this file connects
// the repositories, the plugin bus and the reader registry.

const pluginActionDirectiveType = pluginsecretapply.ActionDirectiveType

// perTillRuntime lives as long as the process: its slots know which actions
// run now.
type perTillRuntime struct {
	d     *common.Deps
	per   *pluginsecretapply.PerTill
	slots pluginsecretapply.Slots
}

func newPerTillRuntime(d *common.Deps, keys *directivekey.Store) *perTillRuntime {
	return &perTillRuntime{d: d, per: &pluginsecretapply.PerTill{
		Keys:     keys,
		Settings: tillOwnPluginSettings{pluginSecretSettings{d: d}},
		StoreID:  func() string { return enroll.Effective(d.Cfg).Marketplace.StoreID },
		DeviceID: func() string { return strings.TrimSpace(enroll.CurrentStatus().DeviceID) },
		Now:      time.Now,
		Manifest: func(ctx context.Context, pluginID string) (*plugins.Manifest, bool, error) {
			return verifiedManifest(ctx, d, pluginID)
		},
		Ask: func(ctx context.Context, pluginID, event string, payload any) ([]byte, bool, error) {
			return boundedAskPlugin(ctx, d, "pages.pluginAction", pluginID, event, payload, pluginsecretapply.ActionAskTimeout)
		},
		OwnMessage: func(pluginID, key string) bool { return pluginOwnLocaleKeys(d, pluginID)[key] },
		Notify:     pluginChangeNotifier{d: d},
	}}
}

// tillOwnPluginSettings is pluginSecretSettings on this till's register rows.
type tillOwnPluginSettings struct{ pluginSecretSettings }

func (s tillOwnPluginSettings) LocalMeta(ctx context.Context, pluginID, key string) (int64, string, error) {
	ver, origin, _, err := s.repo().PluginSettingScopedVer(ctx, pluginID, key, "register")
	return ver, origin, err
}

func (s tillOwnPluginSettings) SaveChecked(ctx context.Context, pluginID string, writes []pluginsecretapply.Write, ver int64,
	check func(localMeta func(key string) (int64, string, error)) error) ([]string, error) {
	return s.repo().SavePluginSettingsBatchCheckedScope(ctx, pluginID, "register",
		settingWrites(writes, &data.PluginSettingMeta{Ver: ver, Origin: data.PluginSettingOriginCloud}), check)
}

// settingWrites maps the apply package's writes to the repository's; a nil
// meta is a till-side edit (the repository mints ver, origin till).
func settingWrites(writes []pluginsecretapply.Write, meta *data.PluginSettingMeta) []data.PluginSettingWrite {
	batch := make([]data.PluginSettingWrite, len(writes))
	for i, w := range writes {
		batch[i] = data.PluginSettingWrite{Key: w.Key, Scope: w.Scope, ValueJSON: w.ValueJSON, DeclaredSecret: w.DeclaredSecret, Meta: meta}
	}
	return batch
}

func (r *perTillRuntime) audit(ctx context.Context, pluginID, action string, fields map[string]any) {
	if err := data.NewPOSRepo(r.d.Db).InsertAudit(ctx, nil, "system", "plugin", pluginID, action, fields,
		time.Now().UTC().Format(time.RFC3339), ""); err != nil {
		logging.L().Warnf("[plugins] %s audit for %s: %v", action, pluginID, err)
	}
}

func (r *perTillRuntime) setValue(ctx context.Context, in cloudsync.PerTillDirective) (string, error) {
	ver, err := r.per.ApplySetting(ctx, pluginsecretapply.TillDirective(in))
	if errors.Is(err, pluginsecretapply.ErrRetryable) {
		return "", cloudsync.ErrPluginSecretRetry
	}
	if err != nil {
		return "", err
	}
	r.audit(ctx, in.PluginID, "plugin_setting_cloud_applied",
		map[string]any{"via": "cloud", "directive_id": in.DirectiveID, "key": in.Name, "scope": "register", "ver": ver})
	return "applied", nil
}

func (r *perTillRuntime) running(directiveID string) bool { return r.slots.Running(directiveID) }

// startAction checks the directive, takes a slot, stores the in-flight
// marker, then asks the plugin off the check-in path. Refusals come before the
// marker and the ask.
func (r *perTillRuntime) startAction(ctx context.Context, in cloudsync.PerTillDirective, done func()) (cloudsync.PluginActionStart, string) {
	a, err := r.per.PrepareAction(ctx, pluginsecretapply.TillDirective(in))
	if errors.Is(err, pluginsecretapply.ErrRetryable) {
		return cloudsync.PluginActionBusy, ""
	}
	if err != nil {
		return cloudsync.PluginActionRefused, err.Error()
	}
	if !r.slots.Take(in.DirectiveID, in.PluginID) {
		return cloudsync.PluginActionBusy, ""
	}
	started, err := data.NewDirectiveResultsRepo(r.d.Db).Begin(ctx, in.DirectiveID, pluginActionDirectiveType)
	if err != nil || !started {
		// No marker, no ask: the next delivery tries again, or finds the result.
		r.slots.Release(in.DirectiveID)
		if err != nil {
			logging.L().Warnf("plugin action %s: %v", in.DirectiveID, err)
		}
		return cloudsync.PluginActionBusy, ""
	}
	// The worker outlives the check-in; the ask has its own time limit.
	go func() {
		defer logging.RecoverAndLog("pages.pluginAction")
		r.runAction(context.WithoutCancel(ctx), in.DirectiveID, a, done)
	}()
	return cloudsync.PluginActionStarted, ""
}

func (r *perTillRuntime) runAction(ctx context.Context, directiveID string, a pluginsecretapply.Action, done func()) {
	defer logging.RecoverAndLog("pages.pluginAction")
	// A panic leaves the marker with no slot: the next delivery reports
	// action_interrupted.
	defer r.slots.Release(directiveID)
	out := r.per.RunAction(ctx, a)
	if out.Reason == "" && out.OK && out.Reader != nil {
		out = r.addReader(ctx, a.PluginID, out)
	}
	res := data.DirectiveResult{DirectiveID: directiveID, DirectiveType: pluginActionDirectiveType, Status: "applied"}
	if out.Reason != "" {
		res.Status, res.Message = "failed", out.Reason
	}
	if !out.OK {
		out.Writes = nil
	}
	repo := pluginSecretSettings{d: r.d}.repo()
	changed, err := repo.FinishPluginAction(ctx, a.PluginID, settingWrites(out.Writes, nil), res, out.DataJSON)
	if err != nil {
		// The plugin answered but this till could not store it: say so, never
		// ask again.
		logging.L().Warnf("plugin action %s (%s): store the result: %v", directiveID, a.PluginID, err)
		failed := pluginsecretapply.ActionOutcome{MessageKey: pluginsecretapply.MessageActionFailed}
		if _, err := data.NewDirectiveResultsRepo(r.d.Db).Interrupt(ctx, directiveID, pluginsecretapply.ReasonWriteFailed, failed.DataJSON(nil)); err != nil {
			logging.L().Errorf("plugin action %s: %v", directiveID, err)
		}
	} else {
		r.per.NotifyRun(ctx, a, out.OK, changed)
	}
	r.audit(ctx, a.PluginID, "plugin_action_run",
		map[string]any{"via": "cloud", "directive_id": directiveID, "action": a.ID, "ok": out.OK && err == nil, "reason": out.Reason})
	r.slots.Release(directiveID)
	done()
}

// addReader lists the reader a plugin just paired in this till's reader
// registry. Only a payment method of that same plugin that takes part in the
// registry (its readers hook) is accepted, so a plugin can never add a reader
// for another plugin's method or for core's own card method.
func (r *perTillRuntime) addReader(ctx context.Context, pluginID string, out pluginsecretapply.ActionOutcome) pluginsecretapply.ActionOutcome {
	refuse := func(reason string) pluginsecretapply.ActionOutcome {
		return pluginsecretapply.ActionOutcome{Reason: reason, MessageKey: pluginsecretapply.MessageReaderNotAdded}
	}
	method := out.Reader.Method
	if method == data.PaymentMethodCardExternal {
		return refuse(pluginsecretapply.ReasonInvalidValue)
	}
	managed, err := methodManaged(ctx, r.d, pluginID, method)
	if err != nil {
		return refuse(pluginsecretapply.ReasonWriteFailed)
	}
	if !managed {
		return refuse(pluginsecretapply.ReasonInvalidValue)
	}
	name := out.Reader.Label
	if strings.TrimSpace(name) == "" {
		name = out.Reader.Ref
	}
	res, err := data.NewCardReaderRepo(r.d.Db).AddDiscovered(ctx, data.DiscoveredReader{
		MethodKey: method, PluginID: pluginID, ReaderRef: out.Reader.Ref, Name: name})
	switch {
	case errors.Is(err, data.ErrCardReaderRef), errors.Is(err, data.ErrCardReaderName):
		return refuse(pluginsecretapply.ReasonInvalidValue)
	case err != nil || res.Outcome == data.DiscoveredLimit:
		return refuse(pluginsecretapply.ReasonWriteFailed)
	case res.Outcome == data.DiscoveredAlreadyPresent:
		// Discovery never brings back a reader the shop removed; an explicit
		// pairing by the owner does, or it reports that it did not.
		repo := data.NewCardReaderRepo(r.d.Db)
		cur, err := repo.GetByRef(ctx, method, out.Reader.Ref)
		if err != nil {
			return refuse(pluginsecretapply.ReasonWriteFailed)
		}
		if cur.RemovedAt != "" {
			if _, err := repo.Create(ctx, data.CardReader{MethodKey: method, PluginID: pluginID, ReaderRef: out.Reader.Ref, Name: name,
				Kind: data.CardReaderKindCloud, Transport: data.CardReaderTransportInternet, Source: data.CardReaderSourceAuto}); err != nil {
				return refuse(pluginsecretapply.ReasonWriteFailed)
			}
		}
	}
	return out
}
