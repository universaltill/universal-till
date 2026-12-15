package pages

import (
	"testing"

	"github.com/universaltill/universal-till/internal/plugins"
)

func TestValidateTextField_RefusesControlRunes(t *testing.T) {
	decl := &plugins.ManifestSetting{Key: "n", Type: plugins.SettingTypeText}
	for _, v := range []string{"a\nb", "a\rb", "a\x00b", "a\tb"} {
		if _, fe := validateTextField(decl, v, "en"); fe == nil || fe.key != "plugins.settings.error.single_line" {
			t.Errorf("validateTextField(%q) = %+v, want single_line", v, fe)
		}
	}
	if _, fe := validateTextField(decl, "one line", "en"); fe != nil {
		t.Errorf("plain text refused: %+v", fe)
	}
	// Review (ut-docs#8075): list/map (nil decl) keep today's raw, unchecked
	// text box; the one-line rule is for declared text settings only.
	if _, fe := validateTextField(nil, "a\tb", "en"); fe != nil {
		t.Errorf("nil decl must stay unchecked: %+v", fe)
	}
}
