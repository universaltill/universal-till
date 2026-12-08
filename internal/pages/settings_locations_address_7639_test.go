package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7639: the manager-gated shop-wide toggle for locations.address_enabled.

func TestLocationsAddressToggleEndpoint(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	key := data.LocationsAddressEnabledKey
	const path = "/api/settings/locations-address"

	if v, ok, _ := d.Settings.Get(t.Context(), key); ok && v == "true" {
		t.Fatalf("%s must default off, got %q", key, v)
	}
	if rec := postForm(mux, path, url.Values{"enabled": {"true"}}, &cashUser); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "elevation-dialog") {
		t.Fatalf("cashier = %d body=%s, want 200 with the elevation prompt", rec.Code, rec.Body.String())
	}
	if v, ok, _ := d.Settings.Get(t.Context(), key); ok && v == "true" {
		t.Fatal("an un-elevated cashier POST turned the setting on")
	}
	if rec := postForm(mux, path, url.Values{"enabled": {"not-a-bool"}}, &mgrUser); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed = %d, want 400", rec.Code)
	}
	if rec := postForm(mux, path, url.Values{"enabled": {"true"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("enable = %d, want 204", rec.Code)
	}
	if v, _, _ := d.Settings.Get(t.Context(), key); v != "true" {
		t.Fatalf("stored = %q, want true", v)
	}
	if rec := postForm(mux, path, url.Values{"enabled": {"false"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("disable = %d, want 204", rec.Code)
	}
	if v, _, _ := d.Settings.Get(t.Context(), key); v != "false" {
		t.Fatalf("stored = %q, want false", v)
	}
	var n int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'locations_address_changed' AND entity_id = ?`, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("audit rows = %d, want 2", n)
	}
}

func TestSettingsPage_LocationsAddressCheckbox(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	checked := func() (present, on bool) {
		body := getAs(mux, "/settings", &mgrUser).Body.String()
		i := strings.Index(body, `id="locations-address-cb"`)
		if i < 0 {
			return false, false
		}
		end := strings.Index(body[i:], ">")
		return true, strings.HasSuffix(strings.TrimSpace(body[i:i+end]), "checked")
	}
	if p, on := checked(); !p || on {
		t.Fatalf("unset: present=%v checked=%v, want present, unchecked", p, on)
	}
	for v, want := range map[string]bool{"true": true, "1": false, "false": false} {
		if err := d.Settings.Set(t.Context(), data.LocationsAddressEnabledKey, v); err != nil {
			t.Fatal(err)
		}
		if p, on := checked(); !p || on != want {
			t.Fatalf("value %q: present=%v checked=%v, want checked=%v", v, p, on, want)
		}
	}
}

func TestLocationsAddressToggle_EnablesLocationsFields(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	lmux := http.NewServeMux()
	registerLocations(lmux, d)
	const marker = `name="street"`
	if body := getLocations(lmux, mgrUser); strings.Contains(body, marker) {
		t.Fatal("address fields shown before the toggle is on")
	}
	if rec := postForm(mux, "/api/settings/locations-address", url.Values{"enabled": {"true"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("enable = %d", rec.Code)
	}
	if body := getLocations(lmux, mgrUser); !strings.Contains(body, marker) {
		t.Fatal("address fields missing after the toggle is on")
	}
	if rec := postForm(mux, "/api/settings/locations-address", url.Values{"enabled": {"false"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("disable = %d", rec.Code)
	}
	if body := getLocations(lmux, mgrUser); strings.Contains(body, marker) {
		t.Fatal("address fields still shown after the toggle is off")
	}
}
