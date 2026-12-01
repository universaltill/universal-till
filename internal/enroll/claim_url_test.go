package enroll

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
)

// ut-docs#6786: the cloud may answer with an absolute claim_url on my.; the
// till takes it only when it is a plain, safe claim link, else it falls back
// to WebBase(endpoint)+claim_path exactly as before.
func TestChooseClaimURL(t *testing.T) {
	const code = "ABCD-1234"
	const https = "https://cloud.example.test/api"
	const httpEP = "http://localhost:8080/api"
	const fallbackHTTPS = "https://cloud.example.test/ui/claim?store=s1"
	const fallbackHTTP = "http://localhost:8080/ui/claim?store=s1"
	good := "https://my.example.test/en/claim?store=store-abc"

	tests := []struct {
		name, endpoint, claimURL, want string
	}{
		{"valid https on another host", https, good, good},
		{"valid no query", https, "https://my.example.test/en/claim", "https://my.example.test/en/claim"},
		{"http accepted when endpoint is http", httpEP, "http://localhost:3000/en/claim?store=store-abc", "http://localhost:3000/en/claim?store=store-abc"},
		{"http rejected when endpoint is https", https, "http://my.example.test/en/claim?store=store-abc", fallbackHTTPS},
		{"empty", https, "", fallbackHTTPS},
		{"relative", https, "/en/claim?store=store-abc", fallbackHTTPS},
		{"javascript scheme", https, "javascript:alert(1)//claim", fallbackHTTPS},
		{"data scheme", https, "data:text/html,x/claim", fallbackHTTPS},
		{"ftp scheme with host", https, "ftp://my.example.test/claim?store=x", fallbackHTTPS},
		{"no host", https, "https:///en/claim?store=store-abc", fallbackHTTPS},
		{"userinfo", https, "https://user:pw@my.example.test/en/claim?store=store-abc", fallbackHTTPS},
		{"fragment", https, "https://my.example.test/en/claim?store=store-abc#x", fallbackHTTPS},
		{"wrong path", https, "https://my.example.test/en/login?store=store-abc", fallbackHTTPS},
		{"path claim prefix only", https, "https://my.example.test/en/claimed?store=store-abc", fallbackHTTPS},
		{"extra query key", https, "https://my.example.test/en/claim?store=store-abc&next=http://evil", fallbackHTTPS},
		{"other query key only", https, "https://my.example.test/en/claim?foo=s1", fallbackHTTPS},
		{"contains the code in query", https, "https://my.example.test/en/claim?store=" + code, fallbackHTTPS},
		{"contains the code in path", https, "https://my.example.test/" + code + "/claim", fallbackHTTPS},
		{"unparseable", https, "https://my.example.test/%zz/claim", fallbackHTTPS},
		{"contains the code lower-cased", https, "https://my.example.test/abcd-1234/claim", fallbackHTTPS},
		{"contains the code percent-encoded", https, "https://my.example.test/en/claim?store=ABCD%2D1234", fallbackHTTPS},
		{"another shop's id", https, "https://my.example.test/en/claim?store=someone-else", fallbackHTTPS},
		{"two store values", https, "https://my.example.test/en/claim?store=store-abc&store=x", fallbackHTTPS},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := chooseClaimURL(tc.endpoint, tc.claimURL, "/ui/claim?store=s1", code, "store-abc")
			want := tc.want
			if tc.endpoint == httpEP && want == fallbackHTTPS {
				want = fallbackHTTP
			}
			if got != want {
				t.Fatalf("chooseClaimURL(%q) = %q, want %q", tc.claimURL, got, want)
			}
		})
	}
}

func claimURLServer(t *testing.T, claimURL string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := map[string]string{
			"code":       "WXYZ-9876",
			"expires_at": time.Now().UTC().Add(15 * time.Minute).Format(time.RFC3339),
			"claim_path": "/ui/claim?store=store-abc",
		}
		if claimURL != "" {
			data["claim_url"] = claimURL
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func resetClaimCache() {
	claimCodeCache.Lock()
	claimCodeCache.storeID, claimCodeCache.info, claimCodeCache.until = "", ClaimInfo{}, time.Time{}
	claimCodeCache.Unlock()
}

func claimCfg(endpoint string) *config.Config {
	return &config.Config{Marketplace: config.MarketplaceConfig{
		EndpointURL: endpoint, StoreID: "store-abc", MerchantToken: "tok-123",
	}}
}

func TestClaimCodeUsesValidClaimURLAndCachesIt(t *testing.T) {
	resetState()
	resetClaimCache()
	// http endpoint (httptest) so an http claim_url is acceptable here.
	srv := claimURLServer(t, "http://my.local.test/en/claim?store=store-abc")
	cfg := claimCfg(srv.URL + "/api")
	first, err := ClaimCode(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	const want = "http://my.local.test/en/claim?store=store-abc"
	if first.ClaimURL != want {
		t.Fatalf("ClaimURL = %q, want %q", first.ClaimURL, want)
	}
	claimCodeCache.Lock()
	cached := claimCodeCache.info.ClaimURL
	claimCodeCache.Unlock()
	if cached != want {
		t.Fatalf("cache stores %q, want the chosen %q", cached, want)
	}
	again, _ := ClaimCode(context.Background(), cfg)
	if again.ClaimURL != want {
		t.Fatalf("cached answer = %q", again.ClaimURL)
	}
}

func TestClaimCodeRejectedClaimURLFallsBack(t *testing.T) {
	resetState()
	resetClaimCache()
	srv := claimURLServer(t, "javascript:alert(1)//claim")
	info, err := ClaimCode(context.Background(), claimCfg(srv.URL+"/api"))
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/ui/claim?store=store-abc"; info.ClaimURL != want {
		t.Fatalf("ClaimURL = %q, want fallback %q", info.ClaimURL, want)
	}
}
