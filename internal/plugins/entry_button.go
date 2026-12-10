package plugins

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Entry config.button (ut-docs#8075, ADR-0198 / ADR-0235 amendments): a
// payment entry may declare, in its free-form `config`, which label its Pay
// button shows on which build surface and which of the plugin's own text
// settings holds a manager-set "Button name". Core reads only this generic
// shape; it names no provider, entry key or plugin id.
//
//	"button": {
//	  "name_setting": "tap_button_name",
//	  "reader": {"label": "some.i18n.key", "name_setting": "device_button_name"},
//	  "ios":    {"label": "other.i18n.key", "name_setting": ""}
//	}
//
// Base = the entry's own label + button.name_setting. A variant's missing
// label inherits the entry label; its name_setting, when present (even ""),
// replaces the base one ("" = no rename on that surface). Unknown variant
// names are ignored (forward compatible).

// Button surfaces, selected by the host at render time.
const (
	ButtonSurfaceBase   = "base"
	ButtonSurfaceReader = "reader"
	ButtonSurfaceIOS    = "ios"
)

// MaxButtonNameSettingLen is the largest max_len a button-name setting may
// declare (the host caps the shown name at the same number of runes).
const MaxButtonNameSettingLen = 24

const maxButtonLabelBytes = 128

// ButtonVariant is one surface's label and name-setting key. Label "" =
// inherit the entry label; NameSetting nil = inherit the base setting key.
type ButtonVariant struct {
	Label       string
	NameSetting *string
}

// ButtonConfig is a parsed config.button block.
type ButtonConfig struct {
	Base        ButtonVariant
	Reader, IOS *ButtonVariant
}

// For returns the label key and the name-setting key ("" = none) for a
// surface; entryLabel is the entry's own label, the base and the inherited one.
func (c ButtonConfig) For(surface, entryLabel string) (label, nameSetting string) {
	label = entryLabel
	if c.Base.NameSetting != nil {
		nameSetting = *c.Base.NameSetting
	}
	var v *ButtonVariant
	switch surface {
	case ButtonSurfaceReader:
		v = c.Reader
	case ButtonSurfaceIOS:
		v = c.IOS
	}
	if v == nil {
		return label, nameSetting
	}
	if v.Label != "" {
		label = v.Label
	}
	if v.NameSetting != nil {
		nameSetting = *v.NameSetting
	}
	return label, nameSetting
}

// ParseButtonConfig reads config.button from an entry's persisted config
// JSON. Tolerant (render path): bad JSON, no block or a malformed one is
// false and the caller shows the entry as today.
func ParseButtonConfig(configJSON string) (ButtonConfig, bool) {
	if configJSON == "" {
		return ButtonConfig{}, false
	}
	var c map[string]any
	if json.Unmarshal([]byte(configJSON), &c) != nil {
		return ButtonConfig{}, false
	}
	raw, ok := c["button"]
	if !ok {
		return ButtonConfig{}, false
	}
	cfg, err := buttonFromAny(raw)
	if err != nil {
		return ButtonConfig{}, false
	}
	return cfg, true
}

func buttonFromAny(raw any) (ButtonConfig, error) {
	obj, ok := raw.(map[string]any)
	if !ok {
		return ButtonConfig{}, fmt.Errorf("button must be an object")
	}
	var cfg ButtonConfig
	base, err := variantFromMap(obj, false)
	if err != nil {
		return ButtonConfig{}, err
	}
	cfg.Base = base
	for name, dst := range map[string]**ButtonVariant{ButtonSurfaceReader: &cfg.Reader, ButtonSurfaceIOS: &cfg.IOS} {
		v, present := obj[name]
		if !present {
			continue
		}
		vm, ok := v.(map[string]any)
		if !ok {
			return ButtonConfig{}, fmt.Errorf("button.%s must be an object", name)
		}
		bv, err := variantFromMap(vm, true)
		if err != nil {
			return ButtonConfig{}, fmt.Errorf("button.%s: %w", name, err)
		}
		*dst = &bv
	}
	return cfg, nil
}

func variantFromMap(m map[string]any, allowLabel bool) (ButtonVariant, error) {
	var v ButtonVariant
	if allowLabel {
		if raw, present := m["label"]; present {
			s, ok := raw.(string)
			if !ok || !validButtonLabel(s) {
				return v, fmt.Errorf("label must be a non-empty i18n key of at most %d bytes with no control characters", maxButtonLabelBytes)
			}
			v.Label = s
		}
	}
	if raw, present := m["name_setting"]; present {
		s, ok := raw.(string)
		if !ok {
			return v, fmt.Errorf("name_setting must be a string")
		}
		v.NameSetting = &s
	}
	return v, nil
}

func validButtonLabel(s string) bool {
	return s != "" && len(s) <= maxButtonLabelBytes && utf8.ValidString(s) &&
		!strings.ContainsFunc(s, unicode.IsControl)
}

// validateButtonFields enforces the config.button rules at manifest parse
// (fail closed): payment entries only, well-formed shape, and every
// name_setting naming a text, global-scope setting of this plugin with a
// max_len between 1 and MaxButtonNameSettingLen.
func validateButtonFields(m *Manifest) error {
	for _, e := range m.Entries {
		raw, declared := e.Config["button"]
		if !declared {
			continue
		}
		if e.Type != "payment" {
			return fmt.Errorf("manifest entry %q: config.button is only allowed on a payment entry", e.Key)
		}
		cfg, err := buttonFromAny(raw)
		if err != nil {
			return fmt.Errorf("manifest entry %q: config.%w", e.Key, err)
		}
		// ADR-0198 legal condition: a tap entry's iPhone button keeps Apple's
		// name, so its ios variant may not name a rename setting (the host
		// also ignores any inherited one on iOS at render).
		if tap, _ := e.Config["tap"].(bool); tap && cfg.IOS != nil && cfg.IOS.NameSetting != nil && *cfg.IOS.NameSetting != "" {
			return fmt.Errorf("manifest entry %q: config.button.ios name_setting must be empty on a tap entry (no rename on iPhone)", e.Key)
		}
		variants := []*ButtonVariant{&cfg.Base, cfg.Reader, cfg.IOS}
		for _, v := range variants {
			if v == nil || v.NameSetting == nil || *v.NameSetting == "" {
				continue
			}
			if err := checkButtonNameSetting(m, *v.NameSetting); err != nil {
				return fmt.Errorf("manifest entry %q: config.button name_setting: %w", e.Key, err)
			}
		}
	}
	return nil
}

func checkButtonNameSetting(m *Manifest, key string) error {
	d := m.SettingDecl(key)
	if d == nil {
		return fmt.Errorf("%q is not a declared setting", key)
	}
	if d.Type != SettingTypeText {
		return fmt.Errorf("%q must be type %q", key, SettingTypeText)
	}
	if d.Scope != "" && d.Scope != "global" {
		return fmt.Errorf("%q must have global scope", key)
	}
	if d.MaxLen < 1 || d.MaxLen > MaxButtonNameSettingLen {
		return fmt.Errorf("%q must set max_len between 1 and %d", key, MaxButtonNameSettingLen)
	}
	return nil
}
