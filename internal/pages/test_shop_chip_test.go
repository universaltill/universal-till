package pages

import (
	"strings"
	"testing"
)

// ADR-0204: the TEST chip shows only when the cached cloud flag is exactly "true".
func TestTestShopChip_ShowsOnlyWhenFlagTrue(t *testing.T) {
	cases := []struct {
		name, val string
		set       bool
		want      bool
	}{
		{"flag true shows TEST chip", "true", true, true},
		{"flag false shows nothing", "false", true, false},
		{"never told shows nothing", "", false, false},
		{"garbage shows nothing", "yes", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mux, _, d := newFullAuthDeps(t)
			registerTestShopChip(mux, d)
			if c.set {
				if err := d.Settings.Set(t.Context(), "entitlement.test_shop", c.val); err != nil {
					t.Fatal(err)
				}
			}
			body := getAs(mux, "/ui/test-shop-chip", &cashUser).Body.String()
			got := strings.Contains(body, `data-testid="test-shop-banner"`)
			if got != c.want {
				t.Fatalf("shown=%v want %v; body=%q", got, c.want, body)
			}
			if c.want && !strings.Contains(body, "TEST shop - no real money") {
				t.Fatalf("missing words: %s", body)
			}
		})
	}
}
