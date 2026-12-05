package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ADR-0247 (ut-docs#7913), entry point 2: Settings > Tills & devices > Pair
// with a shop on an installed, enrolled till. The stub cloud follows the
// CONTRACT in its own handler: no rejoin_device_id -> 409
// rejoin_confirm_required; with it -> 200 naming the target.

type rejoinSettingsCloud struct {
	mu     sync.Mutex
	bodies []map[string]any
}

func (c *rejoinSettingsCloud) sent() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]map[string]any(nil), c.bodies...)
}

func newRejoinSettingsCloud(t *testing.T, d *common.Deps) *rejoinSettingsCloud {
	t.Helper()
	c := &rejoinSettingsCloud{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/stores/pair", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		c.mu.Lock()
		c.bodies = append(c.bodies, b)
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if b["rejoin_device_id"] == nil {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(rejoinConfirmReply))
			return
		}
		if b["rejoin_device_id"] != rejoinTillID {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"data":null,"error":{"code":"rejoin_target_changed","message":"x"}}`))
			return
		}
		_, _ = w.Write([]byte(rejoinDoneReply))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	enroll.Init(t.Context(), &config.Config{}, d.Settings, &sync.WaitGroup{})
	t.Cleanup(func() { enroll.Init(t.Context(), &config.Config{}, newMemKV(), &sync.WaitGroup{}) })
	d.Cfg.Marketplace.EndpointURL = srv.URL + "/api"
	return c
}

func enrolledAs(t *testing.T, d *common.Deps) {
	t.Helper()
	for k, v := range map[string]string{
		"marketplace.store_id": "store-old", "marketplace.merchant_id": "store-old", "marketplace.token": strings.Repeat("ab", 32),
		"marketplace.device_id": "till-this-one", "till.name": "Counter 2", "store.name": "Old Shop",
	} {
		if err := d.Settings.Set(t.Context(), k, v); err != nil { // settings-write:allow test
			t.Fatal(err)
		}
	}
}

func TestEnrolPairRejoinCodeAsksToConfirmNamingBothIdentitiesAndChangesNothing(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	c := newRejoinSettingsCloud(t, d)
	enrolledAs(t, d)

	// Already enrolled: the existing "replace the connection" question comes
	// first; confirming it sends the code.
	rec := postForm(mux, "/api/enrol/pair", url.Values{"code": {pairPageCode}, "confirm_replace": {"1"}, "override_pin": {"555222"}}, &mgrUser)
	body := rec.Body.String()
	for _, want := range []string{
		"Rejoin as",
		"Tablet &lt;b&gt;one&lt;/b&gt;", // the cloud's name, escaped
		"main till", "Cloud Cafe",
		"Counter 2", "Old Shop", // what this till gives up
		`name="confirm_rejoin"`, `name="rejoin_device_id"`, rejoinTillID,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("confirm lacks %q:\n%s", want, body)
		}
	}
	if rec.Header().Get("X-UT-Response") != "confirm-prompt" {
		t.Fatalf("X-UT-Response = %q, want confirm-prompt: %s", rec.Header().Get("X-UT-Response"), body)
	}
	if strings.Contains(body, "<b>one</b>") {
		t.Fatal("the cloud's till name was rendered as HTML")
	}
	if len(c.sent()) != 1 || c.sent()[0]["rejoin_device_id"] != nil {
		t.Fatalf("requests = %v, want one without rejoin_device_id", c.sent())
	}
	get := func(k string) string { v, _, _ := d.Settings.Get(t.Context(), k); return v }
	if get("marketplace.device_id") != "till-this-one" || get("marketplace.store_id") != "store-old" || get("till.name") != "Counter 2" {
		t.Fatal("nothing may change before the confirm")
	}
}

func TestEnrolPairRejoinConfirmRequiresElevationThenTakesOver(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	mgrID, cashierID := seedElevationUsers(t, d)
	c := newRejoinSettingsCloud(t, d)
	enrolledAs(t, d)
	cashier := auth.User{ID: cashierID, Role: "cashier"}
	confirm := url.Values{"code": {pairPageCode}, "confirm_rejoin": {"1"}, "rejoin_device_id": {rejoinTillID}}

	// A cashier without a manager PIN gets the elevation prompt, carrying the
	// confirmation; nothing reaches the cloud.
	rec := postForm(mux, "/api/enrol/pair", confirm, &cashier)
	assertElevationPrompt(t, "/api/enrol/pair", rec.Code, rec.Body.String())
	for _, want := range []string{`name="confirm_rejoin"`, `name="rejoin_device_id"`, rejoinTillID, pairPageCode} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("elevation prompt drops %q", want)
		}
	}
	if len(c.sent()) != 0 {
		t.Fatal("an unelevated takeover reached the cloud")
	}

	confirm.Set("override_pin", "555222")
	rec = postForm(mux, "/api/enrol/pair", confirm, &cashier)
	body := rec.Body.String()
	if !strings.Contains(body, "✅") || !strings.Contains(body, "Tablet") {
		t.Fatalf("takeover = %d %s", rec.Code, body)
	}
	sent := c.sent()
	if len(sent) != 1 || sent[0]["rejoin_device_id"] != rejoinTillID {
		t.Fatalf("requests = %v", sent)
	}
	get := func(k string) string { v, _, _ := d.Settings.Get(t.Context(), k); return v }
	if get("marketplace.device_id") != rejoinTillID || get("marketplace.store_id") != pairPageStore || get("till.name") != "Tablet" {
		t.Fatalf("identity after takeover: device=%q store=%q name=%q", get("marketplace.device_id"), get("marketplace.store_id"), get("till.name"))
	}
	assertElevatedAudit(t, d, "rejoined", mgrID, cashierID)
	var payload string
	if err := d.Db.QueryRow(`SELECT COALESCE(data_json,'') FROM audit_log WHERE action='rejoined'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(payload, pairPageCode) || strings.Contains(payload, pairPageToken) {
		t.Fatalf("audit payload leaks a secret: %q", payload)
	}
}

func TestEnrolPairRejoinStaleFieldWithoutButtonSendsNoTarget(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	c := newRejoinSettingsCloud(t, d)
	enrolledAs(t, d)
	rec := postForm(mux, "/api/enrol/pair", url.Values{"code": {pairPageCode}, "confirm_replace": {"1"}, "rejoin_device_id": {rejoinTillID}, "override_pin": {"555222"}}, &mgrUser)
	if rec.Header().Get("X-UT-Response") != "confirm-prompt" {
		t.Fatalf("want the confirm prompt: %s", rec.Body.String())
	}
	if c.sent()[0]["rejoin_device_id"] != nil {
		t.Fatal("a stale rejoin_device_id travelled without confirm_rejoin=1")
	}
}

func TestEnrolPairRejoinRefusalsAndReplica(t *testing.T) {
	t.Run("cloud refuses the confirmed takeover", func(t *testing.T) {
		mux, _, d := newFullAuthDeps(t)
		newRejoinSettingsCloud(t, d)
		enrolledAs(t, d)
		rec := postForm(mux, "/api/enrol/pair", url.Values{"code": {pairPageCode}, "confirm_rejoin": {"1"}, "rejoin_device_id": {"till-someone-else"}, "override_pin": {"555222"}}, &mgrUser)
		if !strings.Contains(rec.Body.String(), "has changed since") {
			t.Fatalf("refusal text: %s", rec.Body.String())
		}
		if v, _, _ := d.Settings.Get(t.Context(), "marketplace.device_id"); v != "till-this-one" {
			t.Fatalf("device id = %q after a refused takeover", v)
		}
	})
	t.Run("replica is refused", func(t *testing.T) {
		mux, _, d := newFullAuthDeps(t)
		c := newRejoinSettingsCloud(t, d)
		enrolledAs(t, d)
		for k, v := range map[string]string{"sync.primary_url": "http://127.0.0.1:1", "marketplace.store_id": "store-of-main-till"} {
			if err := d.Settings.Set(t.Context(), k, v); err != nil { // settings-write:allow test
				t.Fatal(err)
			}
		}
		rec := postForm(mux, "/api/enrol/pair", url.Values{"code": {pairPageCode}, "confirm_rejoin": {"1"}, "rejoin_device_id": {rejoinTillID}, "override_pin": {"555222"}}, &mgrUser)
		if !strings.Contains(rec.Body.String(), "cannot take over the main till") {
			t.Fatalf("replica text: %s", rec.Body.String())
		}
		if len(c.sent()) != 0 {
			t.Fatal("a replica's takeover reached the cloud")
		}
	})
}
