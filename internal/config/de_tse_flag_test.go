package config

import "testing"

func TestDETSEProviderChoiceDefaultsOff(t *testing.T) {
	for _, v := range []string{"", "no", "garbage", "0"} {
		t.Setenv("DE_TSE_PROVIDER_CHOICE_ENABLED", v)
		t.Setenv("UT_DATA_DIR", t.TempDir())
		cfg, err := Init()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.DETSEProviderChoice {
			t.Errorf("%q must leave the flag off", v)
		}
	}
	t.Setenv("DE_TSE_PROVIDER_CHOICE_ENABLED", "true")
	t.Setenv("UT_DATA_DIR", t.TempDir())
	cfg, _ := Init()
	if !cfg.DETSEProviderChoice {
		t.Fatal("true must turn it on")
	}
}
