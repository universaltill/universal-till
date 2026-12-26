package cloudsync

import "testing"

func TestTillSettingCondFrom_BaseOrigin(t *testing.T) {
	base := func(v any) map[string]any { return map[string]any{"ver": 3.0, "base_ver": 2.0, "base_origin": v} }
	for _, o := range []string{"cloud", "till"} {
		if c, ok := tillSettingCondFrom(base(o)); !ok || c.BaseOrigin != o {
			t.Errorf("%s: cond %+v ok %v", o, c, ok)
		}
	}
	if c, ok := tillSettingCondFrom(map[string]any{"ver": 3.0, "base_ver": 2.0}); !ok || c.BaseOrigin != "" {
		t.Errorf("absent: cond %+v ok %v, want the legacy rule", c, ok)
	}
	// Malformed is refused, never read as "not stated" (that would be the
	// silent overwrite); so is an origin with no base_ver to compare.
	for _, v := range []any{"default", "", 1.0} {
		if _, ok := tillSettingCondFrom(base(v)); ok {
			t.Errorf("base_origin %v accepted", v)
		}
	}
	if _, ok := tillSettingCondFrom(map[string]any{"ver": 3.0, "base_origin": "till"}); ok {
		t.Error("base_origin without base_ver accepted")
	}
}
