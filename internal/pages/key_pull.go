package pages

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/keypull"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// The till's provider key pull (ADR-0258, ut-docs#8173; cards #8179-#8181):
// a paid shop's payment provider key is kept sealed in the cloud and any till
// that runs the plugin asks for it. Which keys: the global secret settings the
// installed payment plugins declare in their verified manifests
// (keyPullWanted); core names no provider (owner ruling 2026-12-16). The client lives in internal/keypull; this file
// only wires it (target, paid gate, settings seam) and the three triggers:
// at start, after a check-in, and when a plugin declines with no_secret_key.
// None of them runs inside a sale or blocks the sale screen.

// keyPullOptInSetting is the owner's opt-in for a FREE shop to upload a key
// typed on this till (read directly; no screen yet). Paid shops need none.
const keyPullOptInSetting = "cloud.provider_key_upload_optin"

// keyPullStartDelay lets the till finish booting before its first pull.
const keyPullStartDelay = 20 * time.Second

var activeKeyPull atomic.Pointer[keypull.Client]

// keyPullSettings adapts the plugin repository to keypull.Local and the
// apply's Settings seam.
type keyPullSettings struct{ pluginSecretSettings }

// Value is the opened global value of a secret setting ("" = unset).
func (s keyPullSettings) Value(ctx context.Context, pluginID, key string) (string, bool, error) {
	raw, ok, err := s.repo().GetPluginSetting(ctx, pluginID, key)
	if err != nil || !ok {
		return "", false, err
	}
	var v string
	if json.Unmarshal([]byte(raw), &v) != nil {
		return "", false, nil
	}
	return v, v != "", nil
}

func newKeyPullClient(d *common.Deps) *keypull.Client {
	set := keyPullSettings{pluginSecretSettings{d: d}}
	ap := newPluginSecretApplier(d, directivekey.Shared())
	return keypull.New(keypull.Config{
		Target: func(context.Context) (string, string, bool) {
			t, ok := payBrokerTarget(d.Cfg)
			return t.BaseURL, t.Bearer, ok
		},
		Applier:  ap,
		Local:    set,
		WantedFn: func(ctx context.Context) []keypull.Wanted { return keyPullWanted(ctx, d) },
		Paid:     func(ctx context.Context) bool { return shopPaidNow(ctx, d) },
		UploadOptIn: func(ctx context.Context) bool {
			if d == nil || d.Settings == nil {
				return false
			}
			v, _, _ := d.Settings.Get(ctx, keyPullOptInSetting)
			return strings.TrimSpace(v) == "true"
		},
	})
}

// startKeyPull builds the client and runs the start trigger in the
// background. It is called once from StartCloudSync.
func startKeyPull(ctx context.Context, d *common.Deps) *keypull.Client {
	c := newKeyPullClient(d)
	activeKeyPull.Store(c)
	go func() {
		defer logging.RecoverAndLog("pages.keyPullStart")
		select {
		case <-ctx.Done():
		case <-time.After(keyPullStartDelay):
			c.Pull(ctx, keypull.TriggerStart)
		}
	}()
	return c
}

// kickKeyPullOnDecline starts a background pull when a card plugin declined
// because its key is missing. The sale already got its answer; the pull
// fills the cache for the next attempt.
func kickKeyPullOnDecline(code string) {
	if code != declineCodeNoSecretKey {
		return
	}
	activeKeyPull.Load().Kick(keypull.TriggerDecline)
}

// uploadTypedKeys sends the secret values just typed on this till for the
// providers the cloud keeps (never logged, never echoed). Runs in the
// background after the save has committed.
func uploadTypedKeys(pluginID string, writes []data.PluginSettingWrite, changed []string) {
	c := activeKeyPull.Load()
	if c == nil {
		return
	}
	typed := map[string]bool{}
	for _, k := range changed {
		typed[k] = true
	}
	for _, w := range writes {
		if !w.DeclaredSecret || !typed[w.Key] || w.ValueJSON == `""` {
			continue
		}
		key := w.Key
		go func() {
			defer logging.RecoverAndLog("pages.keyPullUpload")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if c.Wants(ctx, pluginID, key) {
				c.Upload(ctx, pluginID, key)
			}
		}()
	}
}

// keyPullChip is the status chip text for a secret setting ("" = none): a
// label only; the explanation sits behind the payments help topic.
func keyPullChip(pluginID, key, locale string) string {
	c := activeKeyPull.Load()
	if c == nil {
		return ""
	}
	switch s := c.Status(pluginID, key); s {
	case keypull.StatusApplied, keypull.StatusUpToDate, keypull.StatusNotSet, keypull.StatusRevoked,
		keypull.StatusUploaded, keypull.StatusNewerInCloud, keypull.StatusOffline, keypull.StatusRateLimited,
		keypull.StatusRefused, keypull.StatusNoTillKey, keypull.StatusNotHeld:
		return httpx.T(locale, "keypull.status."+s)
	}
	return "" // not enabled, free plan, not enrolled or nothing yet: quiet
}

// keyPullWanted lists the secrets this till may pull: for every installed
// plugin (active or not) whose verified manifest is canonical_type payment,
// its global secret settings. An unverifiable manifest contributes nothing.
func keyPullWanted(ctx context.Context, d *common.Deps) []keypull.Wanted {
	if d == nil || d.Db == nil || d.Cfg == nil {
		return nil
	}
	ids, err := data.NewPluginRepo(d.Db).ListWasmPluginIDs(ctx)
	if err != nil {
		return nil
	}
	mv, err := plugins.NewManifestVerifier(enroll.Effective(d.Cfg).Marketplace.PublicKey)
	if err != nil {
		return nil
	}
	return keyPullWantedFrom(ids, func(id string) *plugins.Manifest {
		m, ok, err := plugins.VerifiedManifestSettings(ctx, d.Db, mv, id)
		if err != nil || !ok {
			return nil
		}
		return m
	})
}

// keyPullWantedFrom is keyPullWanted over a manifest reader (nil = none).
func keyPullWantedFrom(ids []string, manifest func(id string) *plugins.Manifest) []keypull.Wanted {
	var out []keypull.Wanted
	for _, id := range ids {
		m := manifest(id)
		if m == nil || m.CanonicalType != "payment" {
			continue
		}
		for _, s := range m.Settings {
			if s.Type == plugins.SettingTypeSecret && (s.Scope == "" || s.Scope == "global") {
				out = append(out, keypull.Wanted{PluginID: id, SettingKey: s.Key})
			}
		}
	}
	return out
}
