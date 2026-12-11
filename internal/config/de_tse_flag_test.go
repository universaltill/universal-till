package config

import "testing"

// Owner 2026-12-11: the Fiscal / TSE provider page is visible by default (an
// Android tablet has no way to set an env var); only an explicit off value
// turns it off.
func TestDETSEProviderChoiceDefaultsOn(t *testing.T) {
	for _, v := range []string{"", "  ", "true", "1", "yes", "garbage"} {
		t.Setenv("DE_TSE_PROVIDER_CHOICE_ENABLED", v)
		t.Setenv("UT_DATA_DIR", t.TempDir())
		cfg, err := Init()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.DETSEProviderChoice {
			t.Errorf("%q must leave the flag on (the default)", v)
		}
	}
	for _, v := range []string{"false", "FALSE", "0", "no", "off", " false "} {
		t.Setenv("DE_TSE_PROVIDER_CHOICE_ENABLED", v)
		t.Setenv("UT_DATA_DIR", t.TempDir())
		cfg, err := Init()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.DETSEProviderChoice {
			t.Errorf("%q must turn the flag off", v)
		}
	}
}
