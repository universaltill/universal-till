package data

import (
	"errors"
	"testing"
)

// SetManyIfSame writes only while the seen values still stand, all or nothing.
func TestSetManyIfSame(t *testing.T) {
	r := NewSettingsRepo(openMigratedDB(t, "same.db").DB)
	ctx := t.Context()
	seen := map[string]string{"receipt.logo_align": "", "receipt.show_logo": ""} // no row reads as ""
	kv := map[string]string{"receipt.logo_align": "left", "receipt.show_logo": "true"}
	if err := r.SetManyIfSame(ctx, kv, seen); err != nil {
		t.Fatal(err)
	}
	if err := r.SetManyIfSame(ctx, map[string]string{"receipt.logo_align": "right", "receipt.show_logo": "false"},
		map[string]string{"receipt.logo_align": "left", "receipt.show_logo": "false"}); !errors.Is(err, ErrSettingChanged) {
		t.Fatalf("err = %v", err)
	}
	for k, want := range kv {
		if v, _, err := r.Get(ctx, k); err != nil || v != want {
			t.Errorf("%s = %q, %v", k, v, err)
		}
	}
}
