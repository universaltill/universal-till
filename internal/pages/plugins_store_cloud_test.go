package pages

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/netreach"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

// ut-docs#7769: cloud-hosted listings on the till Plugin Store.

const cloudNoteText = "Runs in the Universal Till cloud, not on this till. Paid shops add it in my. (Plugins > Add to my shop)"

var cloudListing = marketplace.PluginSummary{ID: "cloud-1", Name: "Web shop sync", Version: "1.0.0",
	CanonicalType: "channel", Hosts: []string{"cloud"}, ChannelKind: "webshop", Vendor: "unassigned", TrustTier: "official"}

var tillListing = marketplace.PluginSummary{ID: "till-1", Name: "Dark theme", Version: "1.0.0", CanonicalType: "theme"}

func getStorePage(t *testing.T, mux *http.ServeMux, path string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %.500s", path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func pairTill(t *testing.T, d *common.Deps, plan string) {
	t.Helper()
	d.Cfg.Marketplace.EndpointURL = "https://cloud.example.test/api"
	d.Cfg.Marketplace.StoreID = "store-7"
	d.Cfg.Marketplace.MerchantToken = "tok"
	d.Cfg.Marketplace.ClientID = "merchant-1"
	for k, v := range map[string]string{
		entitlement.KeyPlan: plan, entitlement.KeySubscriptionStatus: "active",
		entitlement.KeyLastConfirmedAt: time.Now().UTC().Format(time.RFC3339),
	} {
		if err := d.Settings.Set(t.Context(), k, v); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStoreCloudTileAndGrid(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newStoreDetailMuxDeps(t, cloudListing, tillListing)
	body := getStorePage(t, mux, "/plugins/store")
	for _, want := range []string{
		`data-cat="cloud"`, // the Cloud filter chip
		`data-cloud="1"`,   // tile marker the filter uses
		`data-testid="store-cloud-badge"`,
		">Cloud<",       // badge text, not colour only
		"Sales channel", // type label, no raw key
	} {
		if !strings.Contains(body, want) {
			t.Errorf("store grid missing %q", want)
		}
	}
	if strings.Contains(body, "plugins.type.") || strings.Contains(body, "unassigned") {
		t.Error("grid leaks a raw key or the unassigned placeholder")
	}
	if strings.Contains(strings.ToLower(body), "not compatible") {
		t.Error("a cloud listing must never read as not compatible")
	}
}

func TestStoreCloudItemIgnoresStaleFailedStatusAndHidesVendorPlaceholder(t *testing.T) {
	it := storeItemFrom(&common.Deps{}, cloudListing, "", nil, map[string]plugins.InstallStatusRecord{
		"cloud-1": {ListingID: "cloud-1", State: plugins.InstallStateFailed, MessageKey: "plugins.install.error.incompatible"},
	})
	if !it.Cloud || it.ChannelKind != "webshop" {
		t.Fatalf("item = %+v", it)
	}
	if it.StatusState != "" || it.StatusMessageKey != "" || it.Retryable {
		t.Errorf("stale failed status leaked into a cloud item: %+v", it)
	}
	if it.Vendor != "" {
		t.Errorf("vendor = %q, want the placeholder hidden", it.Vendor)
	}
	for _, v := range []string{"unassigned", " Unassigned "} {
		if got := storeVendor(v); got != "" {
			t.Errorf("storeVendor(%q) = %q", v, got)
		}
	}
	if storeVendor("Acme") != "Acme" {
		t.Error("real vendor must be kept")
	}
}

func TestStoreCategoriesAddsCloud(t *testing.T) {
	cats := storeCategories([]storeItem{{Type: "channel", Cloud: true}, {Type: "channel", Cloud: true}, {Type: "theme"}})
	var n int
	for _, c := range cats {
		if c.Type == "cloud" {
			n = c.Count
		}
	}
	if n != 2 {
		t.Fatalf("cloud chip count = %d, want 2 (%v)", n, cats)
	}
	if len(storeCategories([]storeItem{{Type: "theme"}})) != 1 {
		t.Error("no Cloud chip when nothing is cloud-hosted")
	}
	if got := storeActiveCategory("cloud", cats); got != "cloud" {
		t.Errorf("?type=cloud opens on %q", got)
	}
}

func detailBody(t *testing.T, mutate func(d *common.Deps)) string {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	mux, d := newStoreDetailMuxDeps(t, cloudListing)
	if mutate != nil {
		mutate(d)
	}
	return getStorePage(t, mux, "/plugins/store/cloud-1")
}

var anchorRE = regexp.MustCompile(`(?i)<a\s[^>]*href="([^"]*)"`)

func contentLinks(body string) []string {
	// Only links inside the cloud panel matter; it is delimited by markers.
	i := strings.Index(body, `data-testid="store-cloud-panel"`)
	if i < 0 {
		return nil
	}
	seg := body[i:]
	if j := strings.Index(seg, `</section>`); j > 0 {
		seg = seg[:j]
	}
	var out []string
	for _, m := range anchorRE.FindAllStringSubmatch(seg, -1) {
		out = append(out, m[1])
	}
	return out
}

const (
	cloudNeutralText  = "Runs in the Universal Till cloud, not on this till. Sign in to my. on a phone or computer to add it."
	cloudPlanLackText = "Your plan does not include this plugin."
)

// assertCloudDetailBasics: whatever the variant, a cloud listing's page has
// the Cloud badge and nothing that cannot work (no Download/Install, no
// manager-approval notice), no raw key, and never reads as "not compatible".
func assertCloudDetailBasics(t *testing.T, body string) {
	t.Helper()
	for _, bad := range []string{`data-store-action`, "Installing requires manager approval", ">Download<", ">Install<", "compatible", "plugins.store.", "plugins.type.", "unassigned"} {
		if strings.Contains(body, bad) {
			t.Errorf("cloud detail must not contain %q", bad)
		}
	}
	if !strings.Contains(body, `data-testid="store-cloud-badge"`) || !strings.Contains(body, ">Cloud<") || !strings.Contains(body, `aria-label="Cloud plugin"`) {
		t.Error("detail lacks the Cloud badge (text and accessible name)")
	}
}

func hasCloudNote(body string) bool {
	return strings.Contains(body, strings.ReplaceAll(cloudNoteText, ">", "&gt;"))
}

// assertNeutralOnly: variant 3 (ux-notes B.3) is the neutral sentence alone:
// no link, no QR, no plan talk.
func assertNeutralOnly(t *testing.T, body string) {
	t.Helper()
	assertCloudDetailBasics(t, body)
	if !strings.Contains(body, cloudNeutralText) {
		t.Errorf("missing the neutral text %q", cloudNeutralText)
	}
	if hasCloudNote(body) || strings.Contains(body, cloudPlanLackText) {
		t.Error("neutral variant must show only the neutral text")
	}
	if l := contentLinks(body); len(l) != 0 {
		t.Errorf("neutral variant must show no links, got %v", l)
	}
	if strings.Contains(body, `class="store-cloud-qr"`) {
		t.Error("neutral variant must show no QR")
	}
}

func TestStoreCloudDetail_Unpaired_NeutralNoLink(t *testing.T) {
	assertNeutralOnly(t, detailBody(t, nil))
}

func TestStoreCloudDetail_PaidPlanIncludes_LinksToMy(t *testing.T) {
	body := detailBody(t, func(d *common.Deps) { pairTill(t, d, "shop") })
	assertCloudDetailBasics(t, body)
	if !hasCloudNote(body) {
		t.Errorf("detail lacks the exact cloud text %q", cloudNoteText)
	}
	want := enroll.MyShopPluginsURL("https://cloud.example.test/api", "store-7", "en")
	links := contentLinks(body)
	if len(links) != 1 || links[0] != strings.ReplaceAll(want, "&", "&amp;") {
		t.Errorf("links = %v, want [%s]", links, want)
	}
	if !strings.Contains(body, ">Open in my.<") {
		t.Error("missing the my. link text")
	}
	if !strings.Contains(body, `class="store-cloud-qr" src="data:image/png;base64,`) {
		t.Error("missing the QR of the my. link (a kiosk till hands it to a phone)")
	}
}

func TestStoreCloudDetail_PlanLacks_BillingLink(t *testing.T) {
	body := detailBody(t, func(d *common.Deps) { pairTill(t, d, "local_plus") })
	assertCloudDetailBasics(t, body)
	want := enroll.PlansURL("https://cloud.example.test/api", "store-7", "change", "en")
	links := contentLinks(body)
	if len(links) != 1 || links[0] != strings.ReplaceAll(want, "&", "&amp;") {
		t.Errorf("links = %v, want [%s]", links, want)
	}
	if !strings.Contains(body, cloudPlanLackText) || !strings.Contains(body, ">See plans and billing<") {
		t.Error("missing the plan-lacks text or its billing link")
	}
	if strings.Contains(body, ">Open in my.<") {
		t.Error("a plan that lacks the plugin must not get the my. link")
	}
}

// A lapsed subscription is a known plan that does not include it (unpaid).
func TestStoreCloudDetail_Lapsed_BillingLink(t *testing.T) {
	body := detailBody(t, func(d *common.Deps) {
		pairTill(t, d, "shop")
		if err := d.Settings.Set(t.Context(), entitlement.KeySubscriptionStatus, entitlement.StatusLapsed); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(body, cloudPlanLackText) || len(contentLinks(body)) != 1 {
		t.Errorf("lapsed shop: want the plan text and one billing link, links=%v", contentLinks(body))
	}
}

// Paired, but the plan is unknown (never confirmed, or confirmed longer ago
// than the grace period): not "your plan lacks it", just the neutral text.
func TestStoreCloudDetail_PlanUnknown_Neutral(t *testing.T) {
	for name, confirmed := range map[string]string{
		"never confirmed": "",
		"stale":           time.Now().Add(-entitlement.Grace - time.Hour).UTC().Format(time.RFC3339),
		"unparsable":      "yesterday",
	} {
		t.Run(name, func(t *testing.T) {
			assertNeutralOnly(t, detailBody(t, func(d *common.Deps) {
				pairTill(t, d, "shop")
				if err := d.Settings.Set(t.Context(), entitlement.KeyLastConfirmedAt, confirmed); err != nil {
					t.Fatal(err)
				}
			}))
		})
	}
}

// Offline: the cloud is known unreachable, so no link is offered at all.
func TestStoreCloudDetail_Offline_Neutral(t *testing.T) {
	noNetwork := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Err: errors.New("network is unreachable")}
	})}
	assertNeutralOnly(t, detailBody(t, func(d *common.Deps) {
		pairTill(t, d, "shop")
		d.NetReach = netreach.New(netreach.Options{Endpoint: "https://cloud.example.test/api", Ctx: t.Context(), Client: noNetwork})
		d.NetReach.Status() // starts the first probe
		deadline := time.Now().Add(5 * time.Second)
		for d.NetReach.Status() != netreach.Unreachable {
			if time.Now().After(deadline) {
				t.Fatal("probe never reported unreachable")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}))
}

func TestStoreCloudDetail_NoLinkOutPlatform_NoLinks(t *testing.T) {
	orig := planPurchasePlatform
	planPurchasePlatform = "ios"
	t.Cleanup(func() { planPurchasePlatform = orig })
	for _, plan := range []string{"shop", "local_plus"} {
		assertNeutralOnly(t, detailBody(t, func(d *common.Deps) { pairTill(t, d, plan) }))
	}
}

func TestStoreCloudDetail_KindPicksThePlanRung(t *testing.T) {
	cases := []struct {
		kind, plan string
		wantLink   bool
	}{
		{"webshop", "shop", true},
		{"marketplace", "shop", false}, // a marketplace channel needs Pro
		{"marketplace", "pro", true},
		{"delivery", "shop", false},
		// The catalogue does not say the kind: the lowest rung, so a Shop
		// plan is never told it lacks a web shop plugin it does include.
		{"", "shop", true},
		{"", "local_plus", false},
	}
	for _, c := range cases {
		t.Run(c.kind+"/"+c.plan, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			l := cloudListing
			l.ChannelKind = c.kind
			mux, d := newStoreDetailMuxDeps(t, l)
			pairTill(t, d, c.plan)
			body := getStorePage(t, mux, "/plugins/store/cloud-1")
			if got := strings.Contains(body, ">Open in my.<"); got != c.wantLink {
				t.Errorf("my. link shown = %v, want %v", got, c.wantLink)
			}
			if got := strings.Contains(body, cloudPlanLackText); got == c.wantLink {
				t.Errorf("plan-lacks text shown = %v, want %v", got, !c.wantLink)
			}
		})
	}
}

// A listing that runs on the till keeps Download and gets no cloud panel.
func TestStoreDetail_TillListingUnchanged(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, d := newStoreDetailMuxDeps(t, tillListing)
	pairTill(t, d, "shop")
	body := getStorePage(t, mux, "/plugins/store/till-1")
	if strings.Contains(body, `data-testid="store-cloud-panel"`) || strings.Contains(body, `data-testid="store-cloud-badge"`) {
		t.Error("a till listing must not get the cloud panel or badge")
	}
	if !strings.Contains(body, `data-store-action`) {
		t.Error("a till listing keeps its Download action")
	}
}

func TestStoreCloudDownloadAPI_409AndNoStatusRow(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, d := newStoreAPIMux(t, config.MarketplaceConfig{EndpointURL: "http://127.0.0.1:1", PublicKey: validStorePublicKey(t)})
	d.CatalogRepo = newCatalogRepoWithSnapshot(t, marketplace.CatalogSnapshot{
		Locale: "en-US", DeviceArch: marketplace.DeviceArch(), Plugins: []marketplace.PluginSummary{cloudListing}})
	for _, ep := range []string{"download", "install"} {
		rec := postForm(mux, "/api/plugins/store/"+ep, url.Values{"listing_id": {"cloud-1"}, "accept_terms": {"on"}}, nil)
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s = %d, want 409 (%s)", ep, rec.Code, rec.Body.String())
		}
		_, msg := storeRespOf(t, rec)
		if msg != "plugins.store.cloud_neutral" {
			t.Fatalf("%s message = %q", ep, msg)
		}
		if strings.Contains(strings.ToLower(rec.Body.String()), "compatible") {
			t.Fatalf("%s body reads as a compatibility failure: %s", ep, rec.Body.String())
		}
	}
	if _, found, _ := plugins.NewInstallStatusStore(d.Db).Get(t.Context(), "cloud-1"); found {
		t.Error("a cloud refusal must not record an install failure")
	}
}

func TestStoreCloudDetailAndGridRenderEveryType_NoRawKey(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	var all []marketplace.PluginSummary
	for i, ty := range plugins.CanonicalTypes {
		all = append(all, marketplace.PluginSummary{ID: "id-" + ty, Name: "N" + ty, Version: "1", CanonicalType: ty, TrustTier: "official"})
		_ = i
	}
	mux, _ := newStoreDetailMuxDeps(t, all...)
	pages := []string{getStorePage(t, mux, "/plugins/store")}
	for _, ty := range plugins.CanonicalTypes {
		pages = append(pages, getStorePage(t, mux, "/plugins/store/id-"+ty))
	}
	raw := regexp.MustCompile(`\bplugins\.[a-z_]+\.[a-z_.]+`)
	for _, b := range pages {
		for _, m := range raw.FindAllString(visibleText(b), -1) {
			t.Errorf("raw i18n key rendered: %s", m)
		}
	}
}

// visibleText drops script and style blocks, where keys legitimately appear
// as lookup table names.
func visibleText(b string) string {
	b = regexp.MustCompile(`(?s)<script.*?</script>`).ReplaceAllString(b, "")
	b = regexp.MustCompile(`(?s)<style.*?</style>`).ReplaceAllString(b, "")
	return regexp.MustCompile(`<[^>]*>`).ReplaceAllString(b, " ")
}
