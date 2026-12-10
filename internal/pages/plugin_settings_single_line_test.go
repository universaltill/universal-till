package pages

import "testing"

func TestValidateTextField_RefusesControlRunes(t *testing.T) {
	for _, v := range []string{"a\nb", "a\rb", "a\x00b", "a\tb"} {
		if _, fe := validateTextField(nil, v, "en"); fe == nil || fe.key != "plugins.settings.error.single_line" {
			t.Errorf("validateTextField(%q) = %+v, want single_line", v, fe)
		}
	}
	if _, fe := validateTextField(nil, "one line", "en"); fe != nil {
		t.Errorf("plain text refused: %+v", fe)
	}
}
