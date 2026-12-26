package pages

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// One plugin can answer the readers hook for two payment entries: its card
// reader entry and its Tap to Pay entry ("tap": true, the phone itself). Find
// readers with no method asked must talk to the card reader entry, not fall
// silent as "ambiguous" (hand test 2026-12-16: the picker listed nothing).
func TestReadersMethod_TapEntryNeverMakesTheDefaultAmbiguous(t *testing.T) {
	_, dp := authRig(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := dp.Db.Exec(q, args...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	exec(`INSERT INTO plugin_catalog (id, version, name, description, runtime, entrypoint, package_url, sha256, author, website, tags_json, is_deprecated, min_pos_version, api_version, published_at)
	          VALUES ('p.demo', '1.0.0', 'Demo', 'demo', 'wasm', 'demo.wasm', 'https://example.test/demo.wasm', 'deadbeef', 'auth', 'site', '[]', 0, '0.0.0', '1', datetime('now'))`)
	exec(`INSERT INTO plugins (id, name, version, entrypoint, runtime, is_active) VALUES ('p.demo', 'Demo', '1.0.0', 'demo.wasm', 'wasm', 1)`)
	// The tap entry sorts first, so order alone cannot pick the right one.
	exec(`INSERT INTO plugin_entries (id, plugin_id, key, label, type, trigger_event, is_active, config_json, sort_order) VALUES
	      ('e1', 'p.demo', 'demo_tap', 'Tap', 'payment', 'payment.demo_tap.requested', 1, '{"tap":true,"provider":"demo"}', 1),
	      ('e2', 'p.demo', 'demo', 'Card', 'payment', 'payment.demo.requested', 1, '{"connect":{"source_setting":"credential_source"}}', 2)`)
	exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES
	      ('h1', 'p.demo', 'payment.demo_tap.readers', 'h', 1),
	      ('h2', 'p.demo', 'payment.demo.readers', 'h', 1)`)

	if got := readersMethod(ctx, dp, ""); got != "demo" {
		t.Fatalf("default readers method = %q, want %q (the non-tap entry)", got, "demo")
	}
	if got := readersMethod(ctx, dp, "demo_tap"); got != "demo_tap" {
		t.Fatalf("asked for the tap entry = %q, want %q", got, "demo_tap")
	}
	if got := readersMethod(ctx, dp, "demo"); got != "demo" {
		t.Fatalf("asked for demo = %q, want demo", got)
	}

	// Two card reader (non-tap) entries stay ambiguous unless asked for.
	exec(`INSERT INTO plugin_entries (id, plugin_id, key, label, type, trigger_event, is_active, config_json, sort_order) VALUES
	      ('e3', 'p.demo', 'demo2', 'Card 2', 'payment', 'payment.demo2.requested', 1, '{}', 3)`)
	exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES ('h3', 'p.demo', 'payment.demo2.readers', 'h', 1)`)
	if got := readersMethod(ctx, dp, ""); got != "" {
		t.Fatalf("two card reader entries, none asked = %q, want \"\"", got)
	}
}

// Only a tap entry has the readers hook: it is still the one to ask.
func TestReadersMethod_OnlyTapEntryIsStillUsed(t *testing.T) {
	_, dp := authRig(t)
	if _, err := dp.Db.Exec(`INSERT INTO plugin_catalog (id, version, name, description, runtime, entrypoint, package_url, sha256, author, website, tags_json, is_deprecated, min_pos_version, api_version, published_at)
	          VALUES ('p.demo', '1.0.0', 'Demo', 'demo', 'wasm', 'demo.wasm', 'https://example.test/demo.wasm', 'deadbeef', 'auth', 'site', '[]', 0, '0.0.0', '1', datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugins (id, name, version, entrypoint, runtime, is_active) VALUES ('p.demo', 'Demo', '1.0.0', 'demo.wasm', 'wasm', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugin_entries (id, plugin_id, key, label, type, trigger_event, is_active, config_json, sort_order) VALUES
	      ('e1', 'p.demo', 'demo_tap', 'Tap', 'payment', 'payment.demo_tap.requested', 1, '{"tap":true,"provider":"demo"}', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES ('h1', 'p.demo', 'payment.demo_tap.readers', 'h', 1)`); err != nil {
		t.Fatal(err)
	}
	if got := readersMethod(context.Background(), dp, ""); got != "demo_tap" {
		t.Fatalf("only tap entry = %q, want demo_tap", got)
	}
}

// The manual Add reader form's Provider dropdown selects its first option, so
// the card reader entry must come first even when the tap entry sorts first.
func TestReaderSettings_ProviderDefaultsToCardReaderNotTap(t *testing.T) {
	_, dp := authRig(t)
	ctx := context.Background()
	exec := func(q string) {
		t.Helper()
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	exec(`INSERT INTO plugin_catalog (id, version, name, description, runtime, entrypoint, package_url, sha256, author, website, tags_json, is_deprecated, min_pos_version, api_version, published_at)
	          VALUES ('p.demo', '1.0.0', 'Demo', 'demo', 'wasm', 'demo.wasm', 'https://example.test/demo.wasm', 'deadbeef', 'auth', 'site', '[]', 0, '0.0.0', '1', datetime('now'))`)
	exec(`INSERT INTO plugins (id, name, version, entrypoint, runtime, is_active) VALUES ('p.demo', 'Demo', '1.0.0', 'demo.wasm', 'wasm', 1)`)
	exec(`INSERT INTO plugin_entries (id, plugin_id, key, label, type, trigger_event, is_active, config_json, sort_order) VALUES
	      ('e1', 'p.demo', 'demo_tap', 'Tap', 'payment', 'payment.demo_tap.requested', 1, '{"tap":true,"provider":"demo"}', 1),
	      ('e2', 'p.demo', 'demo', 'Card', 'payment', 'payment.demo.requested', 1, '{}', 2)`)
	exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES
	      ('h1', 'p.demo', 'payment.demo_tap.readers', 'h', 1),
	      ('h2', 'p.demo', 'payment.demo.readers', 'h', 1)`)
	view, err := buildReaderSettings(ctx, dp)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Providers) != 2 || view.Providers[0].Key != "demo" || view.Providers[1].Key != "demo_tap" {
		t.Fatalf("providers = %+v, want card reader first then tap", view.Providers)
	}
}

// ut-docs#8546: with two card plugins Find readers said that no payment plugin
// is installed, because the page never asked which one was meant.
func TestReaderSettings_FindAsksWhichProviderWhenThereAreTwo(t *testing.T) {
	mux, dp := authRig(t)
	t.Setenv("UT_AUTH", "off")
	exec := func(q string) {
		t.Helper()
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	add := func(key string) {
		exec(`INSERT INTO plugin_catalog (id, version, name, description, runtime, entrypoint, package_url, sha256, author, website, tags_json, is_deprecated, min_pos_version, api_version, published_at)
		          VALUES ('p.` + key + `', '1.0.0', '` + key + `', 'demo', 'wasm', 'demo.wasm', 'https://example.test/demo.wasm', 'deadbeef', 'auth', 'site', '[]', 0, '0.0.0', '1', datetime('now'))`)
		exec(`INSERT INTO plugins (id, name, version, entrypoint, runtime, is_active) VALUES ('p.` + key + `', '` + key + `', '1.0.0', 'demo.wasm', 'wasm', 1)`)
		exec(`INSERT INTO plugin_entries (id, plugin_id, key, label, type, trigger_event, is_active, config_json, sort_order) VALUES
		      ('e` + key + `', 'p.` + key + `', '` + key + `', 'Card ` + key + `', 'payment', 'payment.` + key + `.requested', 1, '{}', 1),
		      ('t` + key + `', 'p.` + key + `', '` + key + `_tap', 'Tap ` + key + `', 'payment', 'payment.` + key + `_tap.requested', 1, '{"tap":true}', 2)`)
		exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES
		      ('h` + key + `', 'p.` + key + `', 'payment.` + key + `.readers', 'h', 1), ('i` + key + `', 'p.` + key + `', 'payment.` + key + `_tap.readers', 'h', 1)`)
	}
	form := regexp.MustCompile(`(?s)<form id="card-reader-find-form".*?</form>`)
	find := func(method, path, body string) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d", method, path, rec.Code)
		}
		return form.FindString(rec.Body.String())
	}

	add("alpha")
	if got := find(http.MethodGet, "/settings/card-readers", ""); got == "" || strings.Contains(got, "method_key") {
		t.Fatalf("one card plugin: nothing to choose, got %q", got)
	}
	add("beta")
	got := find(http.MethodGet, "/settings/card-readers", "")
	for _, want := range []string{`name="method_key"`, `value="alpha"`, `value="beta"`} {
		if !strings.Contains(got, want) {
			t.Errorf("two card plugins: the search form has no %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, "_tap") {
		t.Errorf("the phone itself has no readers to find:\n%s", got)
	}
	if got = find(http.MethodPost, "/settings/card-readers/find", "method_key=beta"); !strings.Contains(html.UnescapeString(got), `value="beta" selected`) {
		t.Errorf("the choice is lost after a search:\n%s", got)
	}
}
