package plugins

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/secrets"
)

// Till actions my. can start (ADR-0214 D6, ut-docs#7436; contract ut-docs
// reference/contracts/shop-config-v1.md 4.5, reference/plugin-manifest.md
// `actions`): each runs on ONE till and is answered by the plugin through
// ui.settings.action.ask. Declarations only; the run is in
// internal/pluginsecretapply.

// SettingsActionAskEvent is the ask an action's plugin answers.
const SettingsActionAskEvent = "ui.settings.action.ask"

// SettingsTestAskEvent is the ask of a settings_tests entry.
const SettingsTestAskEvent = "ui.settings.test.ask"

// TestActionPrefix marks the host's own action "run this settings test". The
// colon keeps it out of the plugin's id space (settingsFormIDRe).
const TestActionPrefix = "test:"

const (
	maxActions           = 4
	maxActionInputs      = 4
	maxActionMessages    = 8
	maxActionInputLen    = 256
	actionPermission     = "events:receive"
	maxActionOptionCount = 32
)

var actionMessageRe = regexp.MustCompile(`^[a-z0-9_.-]{1,128}$`)

// ManifestAction is one action. Label and Help are i18n keys of the plugin's
// own bundle; Messages the keys its answer may return; OwnerOnly limits who
// may start it in my.
type ManifestAction struct {
	ID        string                `json:"id"`
	Label     string                `json:"label"`
	Help      string                `json:"help,omitempty"`
	Input     []ManifestActionInput `json:"input,omitempty"`
	Messages  []string              `json:"messages,omitempty"`
	OwnerOnly bool                  `json:"owner_only,omitempty"`
}

// ManifestActionInput is one field asked before the action runs. Never a
// secret.
type ManifestActionInput struct {
	Key      string                  `json:"key"`
	Type     string                  `json:"type"`
	Label    string                  `json:"label"`
	Help     string                  `json:"help,omitempty"`
	Required bool                    `json:"required,omitempty"`
	MaxLen   int                     `json:"max_len,omitempty"`
	Options  []ManifestSettingOption `json:"options,omitempty"`
}

// Action returns the declared action, or nil.
func (m *Manifest) Action(id string) *ManifestAction {
	for i := range m.Actions {
		if m.Actions[i].ID == id {
			return &m.Actions[i]
		}
	}
	return nil
}

// HasHook reports whether the manifest subscribes to event.
func (m *Manifest) HasHook(event string) bool {
	return slices.ContainsFunc(m.Hooks, func(h ManifestHook) bool { return h.Event == event })
}

func badI18n(key string, required bool) bool {
	return len(key) > maxSettingI18nKey || (required && key == "")
}

// validateActions checks `actions`; shared by ParseManifest and
// VerifyManifest through validateSettingsV2.
func validateActions(m *Manifest) error {
	if len(m.Actions) == 0 {
		return nil
	}
	if len(m.Actions) > maxActions {
		return fmt.Errorf("manifest declares %d actions, at most %d are allowed", len(m.Actions), maxActions)
	}
	if !m.HasHook(SettingsActionAskEvent) || !slices.Contains(m.Permissions, actionPermission) {
		return fmt.Errorf("manifest actions need the %s hook and the %s permission", SettingsActionAskEvent, actionPermission)
	}
	seen := map[string]bool{}
	for i, a := range m.Actions {
		where := fmt.Sprintf("manifest actions[%d]", i)
		if !settingsFormIDRe.MatchString(a.ID) || seen[a.ID] {
			return fmt.Errorf("%s: id %q must be unique and match %s", where, a.ID, settingsFormIDRe)
		}
		seen[a.ID] = true
		if badI18n(a.Label, true) || badI18n(a.Help, false) {
			return fmt.Errorf("%s: needs a label of 1..%d bytes and a help of at most %d bytes", where, maxSettingI18nKey, maxSettingI18nKey)
		}
		if len(a.Messages) > maxActionMessages {
			return fmt.Errorf("%s: %d messages, at most %d", where, len(a.Messages), maxActionMessages)
		}
		for _, msg := range a.Messages {
			if !actionMessageRe.MatchString(msg) {
				return fmt.Errorf("%s: message %q must match %s", where, msg, actionMessageRe)
			}
		}
		if len(a.Input) > maxActionInputs {
			return fmt.Errorf("%s: %d inputs, at most %d", where, len(a.Input), maxActionInputs)
		}
		keys := map[string]bool{}
		for _, in := range a.Input {
			if err := validateActionInput(where, in, keys); err != nil {
				return err
			}
			keys[in.Key] = true
		}
	}
	return nil
}

func validateActionInput(where string, in ManifestActionInput, seen map[string]bool) error {
	switch {
	case !settingsFormIDRe.MatchString(in.Key) || seen[in.Key]:
		return fmt.Errorf("%s: input key %q must be unique and match %s", where, in.Key, settingsFormIDRe)
	case secrets.IsSecretSettingKey(in.Key):
		return fmt.Errorf("%s: input %q has a credential's name; an action never asks for a secret", where, in.Key)
	case !settingTypeIn(in.Type, SettingTypeText, SettingTypeChoice, SettingTypeNumber, SettingTypeBool):
		return fmt.Errorf("%s: input %q has type %q (allowed: text, choice, number, bool)", where, in.Key, in.Type)
	case badI18n(in.Label, true) || badI18n(in.Help, false):
		return fmt.Errorf("%s: input %q needs a label of 1..%d bytes and a help of at most %d bytes", where, in.Key, maxSettingI18nKey, maxSettingI18nKey)
	case in.MaxLen < 0 || in.MaxLen > maxActionInputLen || (in.MaxLen > 0 && in.Type != SettingTypeText):
		return fmt.Errorf("%s: input %q max_len must be 1..%d and is only for text", where, in.Key, maxActionInputLen)
	case (in.Type == SettingTypeChoice) != (len(in.Options) > 0) || len(in.Options) > maxActionOptionCount:
		return fmt.Errorf("%s: input %q: options are required for a choice (at most %d) and only allowed there", where, in.Key, maxActionOptionCount)
	}
	for _, o := range in.Options {
		if o.Value == "" || len(o.Value) > maxActionInputLen || badI18n(o.Label, true) {
			return fmt.Errorf("%s: input %q: an option needs a value and a label", where, in.Key)
		}
	}
	return nil
}

// ValidInput reports whether input is exactly what the action declares: no
// other key, every required one present, every value valid for its type.
func (a *ManifestAction) ValidInput(input map[string]string) bool {
	for k := range input {
		if !slices.ContainsFunc(a.Input, func(in ManifestActionInput) bool { return in.Key == k }) {
			return false
		}
	}
	for _, in := range a.Input {
		v, given := input[in.Key]
		if !given || v == "" {
			if in.Required {
				return false
			}
			continue
		}
		limit := in.MaxLen
		if limit == 0 {
			limit = maxActionInputLen
		}
		if !utf8.ValidString(v) || utf8.RuneCountInString(v) > limit || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return false
		}
		switch in.Type {
		case SettingTypeChoice:
			if !slices.ContainsFunc(in.Options, func(o ManifestSettingOption) bool { return o.Value == v }) {
				return false
			}
		case SettingTypeNumber:
			if n, err := strconv.ParseInt(v, 10, 64); err != nil || strconv.FormatInt(n, 10) != v {
				return false
			}
		case SettingTypeBool:
			if v != "true" && v != "false" {
				return false
			}
		}
	}
	return true
}
