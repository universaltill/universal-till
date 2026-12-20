package pages

import (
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
		">Cloud<",          // badge text, not colour only
		"Sales channel",    // type label, no raw key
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

func assertCloudDetailBasics(t *testing.T, body string) {
	t.Helper()
	if !strings.Contains(body, strings.ReplaceAll(cloudNoteText, ">", "&gt;")) {
		t.Errorf("detail lacks the exact cloud text %q", cloudNoteText)
	}
	for _, bad := range []string{`data-store-action`, "Installing requires manager approval", ">Download<", "not compatible", "plugins.store.", "plugins.type.", "unassigned"} {
		if strings.Contains(visibleText(body)+body[:strings.Index(body, "<script")], bad) {
			t.Errorf("cloud detail must not contain %q", bad)
		}
	}
	if !strings.Contains(body, ">Cloud<") {
		t.Error("detail lacks the Cloud badge")
	}
}

func TestStoreCloudDetail_Unpaired_NoLinks(t *testing.T) {
	body := detailBody(t, nil)
	assertCloudDetailBasics(t, body)
	if !strings.Contains(body, "Connect this till to your shop to add it.") {
		t.Error("unpaired till lacks the neutral connect text")
	}
	if l := contentLinks(body); len(l) != 0 {
		t.Errorf("unpaired till must show no links, got %v", l)
	}
}

func TestStoreCloudDetail_PaidPlanIncludes_LinksToMy(t *testing.T) {
	body := detailBody(t, func(d *common.Deps) { pairTill(t, d, "shop") })
	assertCloudDetailBasics(t, body)
	want := enroll.MyShopPluginsURL("https://cloud.example.test/api", "store-7", "en")
	links := contentLinks(body)
	if len(links) != 1 || links[0] != strings.ReplaceAll(want, "&", "&amp;") {
		t.Errorf("links = %v, want [%s]", links, want)
	}
	if !strings.Contains(body, "Open Plugins in my.") {
		t.Error("missing the my. link text")
	}
}

func TestStoreCloudDetail_PlanLacks_PlansLink(t *testing.T) {
	body := detailBody(t, func(d *common.Deps) { pairTill(t, d, "local_plus") })
	assertCloudDetailBasics(t, body)
	want := enroll.PlansURL("https://cloud.example.test/api", "store-7", "change", "en")
	links := contentLinks(body)
	if len(links) != 1 || links[0] != strings.ReplaceAll(want, "&", "&amp;") {
		t.Errorf("links = %v, want [%s]", links, want)
	}
	if !strings.Contains(body, "Your plan does not include this.") {
		t.Error("missing the plan-lacks text")
	}
}

func TestStoreCloudDetail_NoLinkOutPlatform_NoLinks(t *testing.T) {
	orig := planPurchasePlatform
	planPurchasePlatform = "ios"
	t.Cleanup(func() { planPurchasePlatform = orig })
	for _, plan := range []string{"shop", "local_plus"} {
		body := detailBody(t, func(d *common.Deps) { pairTill(t, d, plan) })
		assertCloudDetailBasics(t, body)
		if l := contentLinks(body); len(l) != 0 {
			t.Errorf("plan %s on iOS: links %v, want none", plan, l)
		}
	}
}

func TestStoreCloudDetail_MarketplaceKindNeedsPro(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	l := cloudListing
	l.ChannelKind = "marketplace"
	mux, d := newStoreDetailMuxDeps(t, l)
	pairTill(t, d, "shop")
	body := getStorePage(t, mux, "/plugins/store/cloud-1")
	if !strings.Contains(body, "Your plan does not include this.") {
		t.Error("a marketplace channel needs Pro, Shop must be told the plan lacks it")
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
		if _, msg := storeRespOf(t, rec); msg != "plugins.store.cloud_only" {
			t.Fatalf("%s message = %q", ep, msg)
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
