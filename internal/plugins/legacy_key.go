package plugins

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// A plugin that replaces a core setting declares it on its own setting:
// {"key":"credential_source","legacy_key":"payments.<x>.credential_source"}.
// Install and update copy the core value in once (data.CopyLegacySetting), so a
// shop configured before the plugin owned the setting keeps working. Core names
// no key: the manifest does. Only declared keys are ever read.

var legacyKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}(\.[a-z0-9_]{1,48}){1,4}$`)

// ManifestSettingMigration copies core settings key From into this plugin's
// declared setting To, once per installed version (never overwriting a set
// value). Once must be true: a repeating migration is refused.
type ManifestSettingMigration struct {
	From string `json:"from"`
	To   string `json:"to"`
	Once bool   `json:"once"`
}

const maxMigrations = 16

// legacyPairs is every (core key, plugin setting) pair a manifest declares:
// each setting's legacy_key plus migrate_settings.
func legacyPairs(m *Manifest) []ManifestSettingMigration {
	var out []ManifestSettingMigration
	for _, s := range m.Settings {
		if s.LegacyKey != "" {
			out = append(out, ManifestSettingMigration{From: s.LegacyKey, To: s.Key, Once: true})
		}
	}
	return append(out, m.MigrateSettings...)
}

func validateLegacyKeys(m *Manifest) error {
	if len(m.MigrateSettings) > maxMigrations {
		return fmt.Errorf("manifest: more than %d migrate_settings", maxMigrations)
	}
	for _, mg := range m.MigrateSettings {
		var target *ManifestSetting
		for i := range m.Settings {
			if m.Settings[i].Key == mg.To {
				target = &m.Settings[i]
			}
		}
		switch {
		case !mg.Once:
			return fmt.Errorf("manifest migrate_settings %q: once must be true", mg.From)
		case target == nil:
			return fmt.Errorf("manifest migrate_settings %q: %q is not a declared setting", mg.From, mg.To)
		case !legacyKeyRe.MatchString(mg.From):
			return fmt.Errorf("manifest migrate_settings: %q is not a plain settings key", mg.From)
		case IsSecretSettingKey(mg.From) || target.Type == SettingTypeSecret || IsSecretSettingKey(mg.To):
			return fmt.Errorf("manifest migrate_settings %q: refused for secrets", mg.From)
		case target.Scope != "" && target.Scope != "global":
			return fmt.Errorf("manifest migrate_settings %q: needs a global setting", mg.From)
		}
	}
	for _, s := range m.Settings {
		if s.LegacyKey == "" {
			continue
		}
		if !legacyKeyRe.MatchString(s.LegacyKey) {
			return fmt.Errorf("manifest setting %q: legacy_key %q is not a plain settings key", s.Key, s.LegacyKey)
		}
		if IsSecretSettingKey(s.LegacyKey) || s.Type == SettingTypeSecret || IsSecretSettingKey(s.Key) {
			return fmt.Errorf("manifest setting %q: legacy_key is refused for secrets (a secret is never copied)", s.Key)
		}
		if sc := s.Scope; sc != "" && sc != "global" {
			return fmt.Errorf("manifest setting %q: legacy_key needs global scope", s.Key)
		}
	}
	return nil
}

// applyLegacyKeys never returns an error: a failed copy is logged and the
// legacy read-through keeps the shop working.
func applyLegacyKeys(ctx context.Context, repo *data.PluginRepo, tx *sql.Tx, m *Manifest) {
	for _, mg := range legacyPairs(m) {
		def := ""
		for _, s := range m.Settings {
			if s.Key == mg.To && s.DefaultValue != nil {
				b, _ := json.Marshal(s.DefaultValue)
				def = string(b)
			}
		}
		copied, err := repo.CopyLegacySetting(ctx, tx, m.ID, mg.To, mg.From, def)
		if err != nil {
			logging.L().Warnf("plugins: %s setting %s not taken over from %s: %v", m.ID, mg.To, mg.From, err)
			continue
		}
		if copied {
			logging.L().Infof("plugins: %s setting %s taken over from %s (once)", m.ID, mg.To, mg.From)
		}
	}
}
