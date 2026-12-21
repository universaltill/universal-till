package pages

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paybroker"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Core's backend of payment_connect (ADR-0260 amendment 2b): who may connect,
// the credential source setting, the audit row and the token prefetch.

type connCloud struct {
	mu   sync.Mutex
	hits []string
	mgr  string
}

func (c *connCloud) count(prefix string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, h := range c.hits {
		if strings.HasPrefix(h, prefix) {
			n++
		}
	}
	return n
}

func connRig(t *testing.T) (*common.Deps, *connCloud) {
	t.Helper()
	_, dp := authRig(t)
	c := &connCloud{mgr: seedDataAPIManager(t, dp.Db)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.hits = append(c.hits, r.Method+" "+r.URL.Path)
		c.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/credential") {
			exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
			fmt.Fprintf(w, `{"token":"app_tok_SECRET","expires_at":%q,"livemode":false,"account_label":"Cafe Ltd"}`, exp)
			return
		}
		w.WriteHeader(404)
	}))
	t.Cleanup(srv.Close)
	paybroker.SetTargetResolver(func(context.Context) (paybroker.Target, bool) {
		return paybroker.Target{BaseURL: srv.URL + "/api", Bearer: "dev-1"}, true
	})
	wireCredentialGate(dp)
	wireProviderSource(dp)
	wireProviderConnect(dp)
	t.Cleanup(func() {
		paybroker.SetTargetResolver(nil)
		paybroker.SetCredentialGate(nil)
		paybroker.SetProviderSource(testProviderSource)
		plugins.SetConnectBackend(nil)
		data.SetSettingWriteHook("payments.stripe.credential_source", nil)
	})
	return dp, c
}

func TestPrefetchTick_OnlyForAnAppShopOnAMainTill(t *testing.T) {
	dp, cloud := connRig(t)
	ctx := context.Background()
	seedConnectPlugin(t, dp, "com.test.stripepay", "stripe", `{"connect":{"source_setting":"credential_source","legacy_source_key":"payments.stripe.credential_source"}}`)
	tokenPrefetchTick(ctx, dp) // own key / unset: nothing
	if cloud.count("POST /api/v1/integrations/stripe/credential") != 0 {
		t.Fatalf("a shop without the app must never pull: %v", cloud.hits)
	}
	_ = dp.Settings.Set(ctx, "payments.stripe.credential_source", credentialSourceApp)
	tokenPrefetchTick(ctx, dp)
	if !paybroker.CredentialHealth("stripe").Held {
		t.Fatalf("an app shop's token must be loaded by the tick")
	}
	tokenPrefetchTick(ctx, dp)
	if cloud.count("POST /api/v1/integrations/stripe/credential") != 1 {
		t.Errorf("a fresh token is not pulled again: %v", cloud.hits)
	}
	paybroker.ForgetHostCredential("stripe")
	_ = dp.Settings.Set(ctx, "sync.primary_url", "http://main.local:8080")
	tokenPrefetchTick(ctx, dp)
	if cloud.count("POST /api/v1/integrations/stripe/credential") != 1 {
		t.Errorf("an additional till never pulls: %v", cloud.hits)
	}
}

func TestConnectBackend_AvailableOnlyOnAMainOrStandaloneTill(t *testing.T) {
	dp, _ := connRig(t)
	be := providerConnectBackend{d: dp}
	ctx := context.Background()
	if !be.Available(ctx) {
		t.Fatal("a standalone till may connect")
	}
	func() {
		defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
		if be.Available(ctx) {
			t.Error("the reader app never connects")
		}
	}()
	_ = dp.Settings.Set(ctx, "sync.primary_url", "http://main.local:8080")
	_ = dp.Settings.Set(ctx, tillRoleSettingsKey, data.TillRoleSatellite)
	if be.Available(ctx) {
		t.Error("an additional till or kiosk never connects")
	}
}

func seedConnectPlugin(t *testing.T, dp *common.Deps, id, key, config string) {
	t.Helper()
	seedTestPlugin(t, dp.Db, id, "Pay "+key, "1.0.0")
	if _, err := dp.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,route,label,is_active,config_json) VALUES(?,?,'payment',?,'',?,1,?)`, "pe-"+id+key, id, key, key, config); err != nil {
		t.Fatal(err)
	}
}

func TestConnectBackend_SourceLivesInTheDeclaringPluginsOwnSettingsAndDropsTheToken(t *testing.T) {
	dp, _ := connRig(t)
	be := providerConnectBackend{d: dp}
	ctx := context.Background()
	seedConnectPlugin(t, dp, "com.test.demopay", "demo", `{"connect":{"source_setting":"credential_source"}}`)
	if got := be.CredentialSource(ctx, "com.test.demopay", "demo"); got != "" {
		t.Fatalf("fresh source %q", got)
	}
	if _, err := paybroker.HostCredential(ctx, "demo"); err == nil && !paybroker.CredentialHealth("demo").Held {
		t.Fatal("token not loaded")
	}
	if err := be.SetCredentialSource(ctx, "com.test.demopay", "demo", "app"); err != nil {
		t.Fatal(err)
	}
	if got := be.CredentialSource(ctx, "com.test.demopay", "demo"); got != "app" {
		t.Fatalf("source %q", got)
	}
	if raw, ok, _ := data.NewPluginRepo(dp.Db).GetPluginSetting(ctx, "com.test.demopay", "credential_source"); !ok || raw != `"app"` {
		t.Errorf("plugin setting %q %v", raw, ok)
	}
	if paybroker.CredentialHealth("demo").Held {
		t.Error("a change of source must drop the held token")
	}
	if !appCredentialSource(ctx, dp, "demo") {
		t.Error("a plugin-declared source of app counts as the app credential")
	}
}

func TestConnectBackend_OnlyTheOwningPluginAndOnlyWhenItDeclaresAFlow(t *testing.T) {
	dp, _ := connRig(t)
	be := providerConnectBackend{d: dp}
	ctx := context.Background()
	seedConnectPlugin(t, dp, "com.test.demopay", "demo", `{"connect":{"source_setting":"credential_source"}}`)
	seedConnectPlugin(t, dp, "com.test.plain", "plain", `{}`)
	seedConnectPlugin(t, dp, "com.test.badname", "badname", `{"connect":{"source_setting":"../x"}}`)
	if !be.OwnsProvider(ctx, "com.test.demopay", "demo") || !be.Declared(ctx, "com.test.demopay", "demo") {
		t.Error("owner with a declaration")
	}
	if be.OwnsProvider(ctx, "com.test.other", "demo") || be.OwnsProvider(ctx, "com.test.demopay", "plain") || be.OwnsProvider(ctx, "", "demo") {
		t.Error("a plugin must not own another plugin's or an undeclared provider")
	}
	if !be.OwnsProvider(ctx, "com.test.plain", "plain") || be.Declared(ctx, "com.test.plain", "plain") {
		t.Error("an owner with no connect declaration has no flow")
	}
	if be.Declared(ctx, "com.test.badname", "badname") {
		t.Error("a setting name outside the plugin's own key shape is refused")
	}
	if err := be.SetCredentialSource(ctx, "com.test.plain", "plain", "app"); err == nil {
		t.Error("nothing is written for a plugin that declares no flow")
	}
}

func TestConnectBackend_AuditNamesTheApproverOrSystem(t *testing.T) {
	dp, c := connRig(t)
	be := providerConnectBackend{d: dp}
	ctx := context.Background()
	be.Audit(ctx, plugins.ConnectApproval{By: c.mgr, Actor: c.mgr, Role: "manager"}, "stripe", "connection_made", map[string]any{"mode": "test"})
	be.Audit(ctx, plugins.ConnectApproval{By: "system"}, "stripe", "connection_made", map[string]any{"recovered": true})
	rows, err := dp.Db.QueryContext(ctx, `SELECT actor_id, action FROM audit_log WHERE entity_type='payment_connection' ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var a, act string
		_ = rows.Scan(&a, &act)
		got = append(got, a+"/"+act)
	}
	if len(got) != 2 || got[0] != c.mgr+"/connection_made" || got[1] != "system/connection_made" {
		t.Errorf("audit rows %v", got)
	}
}
