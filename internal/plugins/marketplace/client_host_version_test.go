package marketplace

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
)

// The download names the till's version, like the plugin list does, so the
// marketplace can choose a release this till can run (ut-docs#8865).
func TestIssueDownloadToken_SendsTheTillVersion(t *testing.T) {
	orig := hostVersion
	t.Cleanup(func() { hostVersion = orig })
	for _, c := range []struct {
		running string
		want    any // nil = not sent
	}{{"v0.47.0", "0.47.0"}, {"0.47.0", "0.47.0"}, {"dev", nil}, {"0.47.0-rc1", nil}, {"", nil}} {
		hostVersion = func() string { return c.running }
		var got map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &got)
			_, _ = w.Write([]byte(`{"data":{"token":"t"},"error":null}`))
		}))
		cl := NewClient(&config.MarketplaceConfig{EndpointURL: srv.URL, APIVersion: "1.0.0", RequestTimeoutSec: 5})
		_, err := cl.IssueDownloadToken(context.Background(), &IssueDownloadTokenRequest{PluginID: "l", StoreID: "s", MerchantID: "m", DeviceID: "d"})
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		v, sent := got["host_version"]
		if (c.want == nil) == sent || c.want != nil && v != c.want {
			t.Errorf("running %q: sent %v (%v), want %v", c.running, v, sent, c.want)
		}
	}
}
