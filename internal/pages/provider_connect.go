package pages

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paybroker"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Core's side of a payment plugin's "connect my account" flow (ADR-0260
// amendment 2b, owner 2026-12-15: the screen is the plugin's, core only keeps
// what has an effect). The plugin reaches it through the payment_connect host
// function (internal/plugins/wasm_paybroker_connect.go); this is the backend
// that function calls: who may connect, the credential_source setting and the
// audit row. Nothing here names a provider: it works for any provider the
// broker allows.

const (
	// prefetchEvery is how often the held token is checked (C.6).
	prefetchEvery = time.Minute
)

// providerConnectBackend implements plugins.ConnectBackend on this till.
type providerConnectBackend struct{ d *common.Deps }

// wireProviderConnect installs the backend for payment_connect.
func wireProviderConnect(d *common.Deps) {
	plugins.SetConnectBackend(providerConnectBackend{d: d})
}

// Available: only a main or standalone till that is not the reader app may
// hold a provider connection; an additional till, a kiosk and the reader app
// never do (ADR-0260 amendment 2b C.1, ADR-0235).
func (b providerConnectBackend) Available(ctx context.Context) bool {
	return b.d != nil && b.d.Settings != nil && !buildinfo.OnReaderApp() && ownTillRole(ctx, b.d) == ""
}

// connectSourceNameRe is the shape of a setting name a plugin may declare
// for its credential source (a key inside the plugin's own settings namespace).
var connectSourceNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// declaredSourceSetting is the credential-source setting name the payment
// entry's config declares ({"connect":{"source_setting":"<name>"}}), "" when
// it declares no connect flow.
func declaredSourceSetting(configJSON string) string {
	var c struct {
		Connect *struct {
			SourceSetting string `json:"source_setting"`
		} `json:"connect"`
	}
	if json.Unmarshal([]byte(configJSON), &c) != nil || c.Connect == nil || !connectSourceNameRe.MatchString(c.Connect.SourceSetting) {
		return ""
	}
	return c.Connect.SourceSetting
}

// providerEntry finds the active payment entry pluginID declares for provider.
func (b providerConnectBackend) providerEntry(ctx context.Context, pluginID, provider string) (data.PaymentEntryRow, bool) {
	if b.d == nil || b.d.Db == nil || pluginID == "" || provider == "" {
		return data.PaymentEntryRow{}, false
	}
	entries, err := data.NewPluginRepo(b.d.Db).ListPaymentEntries(ctx)
	if err != nil {
		return data.PaymentEntryRow{}, false
	}
	for _, e := range entries {
		if e.PluginID == pluginID && e.EntryKey == provider {
			return e, true
		}
	}
	return data.PaymentEntryRow{}, false
}

// OwnsProvider: pluginID is an active plugin with a payment entry whose key is
// provider. A plugin may connect only its own provider.
func (b providerConnectBackend) OwnsProvider(ctx context.Context, pluginID, provider string) bool {
	_, ok := b.providerEntry(ctx, pluginID, provider)
	return ok
}

// Declared: that entry declares a connect flow and its source setting.
func (b providerConnectBackend) Declared(ctx context.Context, pluginID, provider string) bool {
	e, ok := b.providerEntry(ctx, pluginID, provider)
	return ok && declaredSourceSetting(e.ConfigJSON) != ""
}

// CredentialSource reads the plugin's declared source setting from the
// plugin's own settings namespace.
func (b providerConnectBackend) CredentialSource(ctx context.Context, pluginID, provider string) string {
	e, ok := b.providerEntry(ctx, pluginID, provider)
	if !ok {
		return ""
	}
	return readConnectSource(ctx, b.d, e)
}

func readConnectSource(ctx context.Context, d *common.Deps, e data.PaymentEntryRow) string {
	name := declaredSourceSetting(e.ConfigJSON)
	if name == "" {
		return ""
	}
	raw, ok, err := data.NewPluginRepo(d.Db).GetPluginSetting(ctx, e.PluginID, name)
	if err != nil || !ok {
		return ""
	}
	var v string
	if json.Unmarshal([]byte(raw), &v) != nil {
		return ""
	}
	return strings.TrimSpace(v)
}

func (b providerConnectBackend) SetCredentialSource(ctx context.Context, pluginID, provider, source string) error {
	e, ok := b.providerEntry(ctx, pluginID, provider)
	name := ""
	if ok {
		name = declaredSourceSetting(e.ConfigJSON)
	}
	if name == "" {
		return paybroker.ErrNotSupported
	}
	v, _ := json.Marshal(source)
	if err := data.NewPluginRepo(b.d.Db).OnSettingsChanged(func() { plugins.SharedBus(b.d.Db).BumpGeneration() }).UpsertPluginSettingScoped(ctx, pluginID, name, string(v), "global", false); err != nil {
		return err
	}
	paybroker.ForgetHostCredential(provider) // the held token belongs to the source it was pulled under
	return nil
}

// Health, LoadToken and ForgetToken: the till holds one token per provider (the
// broker's credential slots), read through core's credential gate.
func (b providerConnectBackend) Health(_ context.Context, _, provider string) paybroker.Health {
	return paybroker.CredentialHealth(provider)
}

func (b providerConnectBackend) LoadToken(ctx context.Context, _, provider string) error {
	_, err := paybroker.HostCredential(ctx, provider)
	return err
}

func (b providerConnectBackend) ForgetToken(_, provider string) {
	paybroker.ForgetHostCredential(provider)
}

// Audit writes the payment_connection row: with the approving manager's id
// when a PIN was typed, as "system" for a change nobody typed a PIN for (the
// recovery of a lost confirm answer), as the settings audit does.
func (b providerConnectBackend) Audit(ctx context.Context, by plugins.ConnectApproval, provider, action string, payload map[string]any) {
	now := time.Now().UTC().Format(time.RFC3339)
	repo := data.NewPOSRepo(b.d.Db)
	var err error
	if by.By != "" && by.By != "system" {
		actor := by.Actor
		if actor == "" {
			actor = by.By
		}
		err = repo.InsertAuditElevated(ctx, nil, by.By, actor, "payment_connection", "payment_app", action, payload, now, "")
	} else {
		err = repo.InsertAudit(ctx, nil, "system", "payment_connection", "payment_app", action, payload, now, "")
	}
	if err != nil {
		logging.L().Errorf("payment connect audit: %s failed: %v", action, err)
	}
}

// tokenPrefetchTick keeps a connected shop's tokens fresh (C.6): on a main or
// standalone till, for each provider whose shop uses the app credential, pull when none is held
// or half of its life is gone. Best effort and bounded; never blocks a sale.
func tokenPrefetchTick(ctx context.Context, d *common.Deps) {
	if d == nil || d.Db == nil || d.Settings == nil {
		return
	}
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if seen[e.EntryKey] || declaredSourceSetting(e.ConfigJSON) == "" {
			continue
		}
		seen[e.EntryKey] = true
		if !appCredentialSource(ctx, d, e.EntryKey) {
			continue
		}
		if err := paybroker.PrefetchHostCredential(ctx, e.EntryKey); err != nil && !errors.Is(err, paybroker.ErrCredentialBackoff) {
			logging.L().Debugf("card connect: token prefetch did not complete")
		}
	}
}

// startTokenPrefetch runs tokenPrefetchTick at opening and every
// minute until ctx ends; joined through wg.
func startTokenPrefetch(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.tokenPrefetch")
		defer wg.Done()
		t := time.NewTicker(prefetchEvery)
		defer t.Stop()
		first := time.NewTimer(10 * time.Second)
		defer first.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-first.C:
			case <-t.C:
			}
			tokenPrefetchTick(ctx, d)
		}
	}()
}
