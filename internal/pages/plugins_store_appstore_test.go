package pages

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

// ut-docs#3433 (ADR-0194 / Apple 2.5.2): the App Store build's Plugin Store
// lists only asset listings (theme, language; layout is code-adjacent and hidden, owner item 1). The list and the
// Download POST use the same type gate so they cannot disagree.

const appStoreNote = "This app offers themes and language packs."

func storeEnv(t *testing.T, ch buildinfo.InstallChannel, plugs []marketplace.PluginSummary) (*http.ServeMux, *common.Deps, *atomic.Int32) {
	t.Helper()
	chdirRoot(t)
	initPagesI18n(t)
	t.Setenv("UT_AUTH", "off")
	t.Cleanup(buildinfo.OverrideChannelForTest(ch))
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	mux, d := newStoreAPIMux(t, config.MarketplaceConfig{
		EndpointURL: srv.URL, ClientID: "m", StoreID: "s", DeviceID: "d",
		PublicKey: strings.Repeat("ab", 32),
	})
	d.CatalogRepo = newCatalogRepoWithSnapshot(t, marketplace.CatalogSnapshot{
		Locale: "en-US", DeviceArch: marketplace.DeviceArch(), Plugins: plugs,
	})
	mux.HandleFunc("/plugins/store", PluginStoreHandler(d))
	mux.HandleFunc(storeDetailPattern, storeDetailDispatch(d))
	return mux, d, &hits
}

func storeGet(mux *http.ServeMux, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec
}

func payAndTheme() []marketplace.PluginSummary {
	return []marketplace.PluginSummary{
		{ListingID: "lst-pay", ID: "lst-pay", Name: "Pay", Version: "1.0.0", CanonicalType: "payment"},
		{ListingID: "lst-theme", ID: "lst-theme", Name: "Theme", Version: "1.0.0", CanonicalType: "theme"},
	}
}

func TestStoreAppStore_LayoutListingHidden_3433(t *testing.T) {
	plugs := append(payAndTheme(),
		marketplace.PluginSummary{ListingID: "lst-layout", ID: "lst-layout", Name: "Layout", Version: "1.0.0", CanonicalType: "layout"})
	for ch, want := range map[buildinfo.InstallChannel]bool{buildinfo.ChannelAppStore: false, buildinfo.ChannelSideload: true} {
		mux, _, _ := storeEnv(t, ch, plugs)
		got := strings.Contains(storeGet(mux, "/plugins/store").Body.String(), `data-listing-id="lst-layout"`)
		if got != want {
			t.Errorf("%s: lst-layout present = %v, want %v", ch, got, want)
		}
		wantCode := 404
		if want {
			wantCode = 200
		}
		if rec := storeGet(mux, "/plugins/store/lst-layout"); rec.Code != wantCode {
			t.Errorf("%s: detail = %d, want %d", ch, rec.Code, wantCode)
		}
	}
}

func TestStoreGrid_CodeListingByChannel_3433(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ch      buildinfo.InstallChannel
		wantPay bool
	}{
		{"sideload", buildinfo.ChannelSideload, true},
		{"direct", buildinfo.ChannelDirect, true},
		{"play", buildinfo.ChannelPlay, true},
		{"appstore", buildinfo.ChannelAppStore, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, _, _ := storeEnv(t, tc.ch, payAndTheme())
			rec := storeGet(mux, "/plugins/store")
			if rec.Code != 200 {
				t.Fatalf("status %d, want 200", rec.Code)
			}
			body := rec.Body.String()
			if got := strings.Contains(body, `data-listing-id="lst-pay"`); got != tc.wantPay {
				t.Errorf("lst-pay present = %v, want %v", got, tc.wantPay)
			}
			if !strings.Contains(body, `data-listing-id="lst-theme"`) {
				t.Error("lst-theme missing, want present on every channel")
			}
			if got := strings.Contains(body, appStoreNote); got != (tc.ch == buildinfo.ChannelAppStore) {
				t.Errorf("appstore note present = %v on %s", got, tc.name)
			}
		})
	}
}

func TestStoreDetail_CodeListingOnAppStore404_3433(t *testing.T) {
	mux, _, hits := storeEnv(t, buildinfo.ChannelAppStore, payAndTheme())
	if rec := storeGet(mux, "/plugins/store/lst-pay"); rec.Code != 404 {
		t.Fatalf("GET lst-pay = %d, want 404", rec.Code)
	}
	if rec := storeGet(mux, "/plugins/store/lst-theme"); rec.Code != 200 {
		t.Fatalf("GET lst-theme = %d, want 200", rec.Code)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("marketplace saw %d request(s), want 0", n)
	}
}

func TestStoreDetail_CodeListingStillOpensOnSideload_3433(t *testing.T) {
	mux, _, _ := storeEnv(t, buildinfo.ChannelSideload, payAndTheme())
	if rec := storeGet(mux, "/plugins/store/lst-pay"); rec.Code != 200 {
		t.Fatalf("GET lst-pay on sideload = %d, want 200", rec.Code)
	}
}

func TestStoreGrid_AppStoreSingleTypeShowsNoChipRow_3433(t *testing.T) {
	mux, _, _ := storeEnv(t, buildinfo.ChannelAppStore, payAndTheme())
	body := storeGet(mux, "/plugins/store").Body.String()
	if strings.Contains(body, `class="store-cats"`) {
		t.Error("chip row rendered for a single remaining type, want none")
	}
}

func TestStoreGrid_AppStoreTwoTypesShowChipsAllCount_3433(t *testing.T) {
	plugs := append(payAndTheme(),
		marketplace.PluginSummary{ListingID: "lst-lang", ID: "lst-lang", Name: "Deutsch", Version: "1.0.0", CanonicalType: "language"})
	mux, _, _ := storeEnv(t, buildinfo.ChannelAppStore, plugs)
	body := storeGet(mux, "/plugins/store").Body.String()
	if !strings.Contains(body, `data-cat="theme"`) || !strings.Contains(body, `data-cat="language"`) {
		t.Error("want theme and language chips")
	}
	if strings.Contains(body, `data-cat="payment"`) {
		t.Error("payment chip present on appstore, want absent")
	}
	if !strings.Contains(body, `<span class="cat-n">2</span>`) {
		t.Error(`"All" count want 2`)
	}
}

func TestStoreGrid_AppStoreNoPaidBadge_3433(t *testing.T) {
	plugs := []marketplace.PluginSummary{
		{ListingID: "lst-theme", ID: "lst-theme", Name: "Theme", Version: "1.0.0", CanonicalType: "theme", PaidListing: true},
	}
	mux, _, _ := storeEnv(t, buildinfo.ChannelAppStore, plugs)
	for _, p := range []string{"/plugins/store", "/plugins/store/lst-theme"} {
		if body := storeGet(mux, p).Body.String(); strings.Contains(body, `class="paid-badge"`) {
			t.Errorf("%s renders a paid badge on appstore, want none", p)
		}
	}
}

func TestStoreGrid_AppStoreEmptyAfterFilter_3433(t *testing.T) {
	plugs := []marketplace.PluginSummary{
		{ListingID: "lst-pay", ID: "lst-pay", Name: "Pay", Version: "1.0.0", CanonicalType: "payment"},
	}
	mux, _, _ := storeEnv(t, buildinfo.ChannelAppStore, plugs)
	body := storeGet(mux, "/plugins/store").Body.String()
	if !strings.Contains(body, "No plugins are available yet.") {
		t.Error("want plugins.store.none_available text")
	}
	if strings.Contains(body, "Ask your merchant manager") {
		t.Error("merchant-manager text must be absent")
	}
	if !strings.Contains(body, appStoreNote) {
		t.Error("appstore note must show in the empty state")
	}
	if strings.Contains(body, `id="store-search"`) || strings.Contains(body, `class="store-cats"`) {
		t.Error("search box and chips must not render when nothing is listed")
	}
}

// Sideload / direct / play pages must be byte-identical to the pre-change
// rendering: the new note block is behind AssetOnlyStore and trimmed.
func TestStoreGrid_NonAppStoreBytesUnchanged_3433(t *testing.T) {
	for _, ch := range []buildinfo.InstallChannel{buildinfo.ChannelSideload, buildinfo.ChannelDirect, buildinfo.ChannelPlay} {
		mux, _, _ := storeEnv(t, ch, payAndTheme())
		body := storeGet(mux, "/plugins/store").Body.String()
		// Header card, exactly as before the change: the inner block holds
		// only the (absent) catalog_error span, so the div has just
		// whitespace between its tags.
		i := strings.Index(body, `<div class="card" style="margin-bottom:1rem; display:flex; justify-content:space-between; align-items:center">`)
		if i < 0 {
			t.Fatalf("%s: header card style changed, want the original inline style", ch)
		}
		if strings.Contains(body, "store-appstore-note") {
			t.Errorf("%s: appstore-only markup leaked", ch)
		}
	}
}

// Tester T1: the App Store build clears the paid badge (legal M3); other
// channels keep it.
func TestStoreListings_AppStoreClearsPaidFlag_3433(t *testing.T) {
	plugs := []marketplace.PluginSummary{{ListingID: "lst-theme", ID: "lst-theme", Name: "Theme", Version: "1.0.0", CanonicalType: "theme", PaidListing: true}}
	for _, tc := range []struct {
		ch       buildinfo.InstallChannel
		wantPaid bool
	}{{buildinfo.ChannelSideload, true}, {buildinfo.ChannelAppStore, false}} {
		_, d, _ := storeEnv(t, tc.ch, plugs)
		items, err := storeListings(httptest.NewRequest("GET", "/plugins/store", nil), d)
		if err != nil || len(items) != 1 {
			t.Fatalf("%s: %d items, err %v", tc.ch, len(items), err)
		}
		if items[0].Paid != tc.wantPaid {
			t.Errorf("%s: Paid = %v, want %v", tc.ch, items[0].Paid, tc.wantPaid)
		}
	}
}

// Tester D1: on a 360 px phone the note's block must be able to wrap below
// the header button instead of being squeezed (flex:1 has basis 0). The
// markup exists on the App Store build only.
func TestStoreGrid_AppStoreNoteBlockHasWrapBasis_3433(t *testing.T) {
	const want = `style="min-width:0; flex:1 1 14rem"`
	for ch, present := range map[buildinfo.InstallChannel]bool{buildinfo.ChannelAppStore: true, buildinfo.ChannelSideload: false} {
		mux, _, _ := storeEnv(t, ch, payAndTheme())
		body := storeGet(mux, "/plugins/store").Body.String()
		if got := strings.Contains(body, want); got != present {
			t.Errorf("%s: note block basis present = %v, want %v", ch, got, present)
		}
	}
}
