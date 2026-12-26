package marketplace

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/netaccess"
)

// Client provides HTTP/REST access to marketplace services.
// For production deployments, this can be replaced with gRPC implementations.
type Client struct {
	cfg *config.MarketplaceConfig
	// cloudClient always talks to cfg.EndpointURL, on its own transport —
	// its TLS verification is never affected by dev-override configuration
	// or activity. devClient is nil unless a syntactically valid dev
	// override URL is configured; it has its own transport (TLS bypass only
	// when the override itself is https) and is never used for cloud
	// traffic. Two separate *http.Client/transport pairs, not a shared one
	// with conditional settings — a previous version shared one transport
	// and set InsecureSkipVerify on it whenever DevMode+DevOverrideURL were
	// merely *configured*, which silently disabled TLS verification for
	// cloud requests too whenever the override existed, even if it failed
	// its health check and was never actually used.
	cloudClient *http.Client
	devClient   *http.Client
	// devOverrideActive is decided once at construction: DevMode must be on,
	// DevOverrideURL must parse as a real http(s) URL, and it must pass a
	// bounded startup health check (GET /healthz). A dev-only escape hatch
	// must never silently redirect production traffic (FR-015) — any of
	// those failing means every request uses the real cloud endpoint for
	// this Client's lifetime.
	devOverrideActive bool
}

// NewClient creates a marketplace client. The only credential it ever sends
// is the till's ADR-0116 device credential (doRequestAs, cloud endpoint
// only); the scheme-(b) OAuth merchant token is retired (ut-docs#3577).
func NewClient(cfg *config.MarketplaceConfig) *Client {
	cloudTransport := http.DefaultTransport.(*http.Transport).Clone()
	// Skip TLS verification for localhost/127.0.0.1 (development only) —
	// this is about EndpointURL itself pointing at a local dev marketplace,
	// unrelated to DevOverrideURL.
	if isLocalHTTPS(cfg.EndpointURL) {
		cloudTransport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		log.Printf("[WARN] Skipping TLS verification for development endpoint: %s", cfg.EndpointURL)
	}
	cloudClient := netaccess.NewClientWithTransport(time.Duration(cfg.RequestTimeoutSec)*time.Second, cloudTransport)

	var devClient *http.Client
	devOverrideActive := false
	if cfg.DevMode && cfg.DevOverrideURL != "" {
		switch {
		case !isValidHTTPURL(cfg.DevOverrideURL):
			log.Printf("[WARN] marketplace dev override URL is invalid, ignoring: %q", cfg.DevOverrideURL)
		default:
			devTransport := http.DefaultTransport.(*http.Transport).Clone()
			if strings.HasPrefix(cfg.DevOverrideURL, "https://") {
				// A dev override is very likely a LAN box with a self-signed
				// cert; this transport is dedicated to the override, never
				// shared with cloudClient, so bypassing verification here
				// can never affect a real cloud request.
				devTransport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
				log.Printf("[WARN] Skipping TLS verification for dev override endpoint: %s", cfg.DevOverrideURL)
			}
			devClient = netaccess.NewClientWithTransport(time.Duration(cfg.RequestTimeoutSec)*time.Second, devTransport)

			devOverrideActive = devOverrideHealthy(devClient, cfg.DevOverrideURL, healthCheckTimeout(cfg))
			if devOverrideActive {
				log.Printf("[INFO] marketplace dev override active: %s", cfg.DevOverrideURL)
			} else {
				log.Printf("[WARN] marketplace dev override %s failed its health check, using %s instead", cfg.DevOverrideURL, cfg.EndpointURL)
			}
		}
	}

	return &Client{
		cfg:               cfg,
		cloudClient:       cloudClient,
		devClient:         devClient,
		devOverrideActive: devOverrideActive,
	}
}

func isLocalHTTPS(rawURL string) bool {
	return strings.HasPrefix(rawURL, "https://localhost") || strings.HasPrefix(rawURL, "https://127.0.0.1")
}

func isValidHTTPURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
}

func healthCheckTimeout(cfg *config.MarketplaceConfig) time.Duration {
	if cfg.HealthCheckTimeoutSec <= 0 {
		return 5 * time.Second
	}
	return time.Duration(cfg.HealthCheckTimeoutSec) * time.Second
}

// devOverrideHealthy does one bounded GET /healthz against the override —
// the same health endpoint the real marketplace exposes. Uses the
// caller-supplied client so a self-signed-cert override is checked with
// the same TLS bypass its real requests will use; a bare default-transport
// client here would make an https override with a self-signed cert fail
// the health check even when it's genuinely reachable.
func devOverrideHealthy(client *http.Client, baseURL string, timeout time.Duration) bool {
	healthURL, err := url.JoinPath(baseURL, "/healthz")
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// endpoint returns the marketplace base URL to prefer for the next request.
func (c *Client) endpoint() string {
	if c.devOverrideActive {
		return c.cfg.DevOverrideURL
	}
	return c.cfg.EndpointURL
}

// fallbackTimeout bounds how long a dev-override attempt gets before
// doWithFallback retries against the real cloud endpoint.
func (c *Client) fallbackTimeout() time.Duration {
	if c.cfg.FallbackTimeoutSec <= 0 {
		return 10 * time.Second
	}
	return time.Duration(c.cfg.FallbackTimeoutSec) * time.Second
}

// doWithFallback tries send against the dev override first (bounded by
// fallbackTimeout, so a hung/dead dev server can't stall a real request,
// and on devClient — never cloudClient) when it's active, then always
// falls back to the real cloud endpoint (on cloudClient) on any transport
// error. A non-2xx HTTP response from the override is NOT treated as a
// fallback trigger here — send only returns a Go error for transport-level
// failures (connection refused, timeout); an override that responds with a
// real error status propagates that response to the caller as-is. When the
// override isn't active, it just calls the cloud endpoint once.
func (c *Client) doWithFallback(ctx context.Context, send func(ctx context.Context, endpoint string, client *http.Client) (*http.Response, error)) (*http.Response, error) {
	if !c.devOverrideActive {
		return send(ctx, c.cfg.EndpointURL, c.cloudClient)
	}

	devCtx, cancel := context.WithTimeout(ctx, c.fallbackTimeout())
	defer cancel()
	resp, err := send(devCtx, c.cfg.DevOverrideURL, c.devClient)
	if err == nil {
		return resp, nil
	}
	log.Printf("[WARN] marketplace dev override request failed (%v), falling back to %s", err, c.cfg.EndpointURL)
	return send(ctx, c.cfg.EndpointURL, c.cloudClient)
}

// doRequest performs an authenticated HTTP request with API version metadata.
func (c *Client) doRequest(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	return c.doRequestAs(ctx, method, path, body, "")
}

// doRequestAs is doRequest with cloudBearer — the till's ADR-0116 device
// credential — sent as the bearer, but only on a request to the configured
// cloud endpoint: a dev override never receives it.
func (c *Client) doRequestAs(ctx context.Context, method, path string, body io.Reader, cloudBearer string) (*http.Response, error) {
	// Buffered once so a dev-override retry against the cloud endpoint can
	// send the same body again — an io.Reader can only be consumed once.
	var bodyBytes []byte
	if body != nil {
		var err error
		bodyBytes, err = io.ReadAll(body)
		if err != nil {
			return nil, fmt.Errorf("failed to read request body: %w", err)
		}
	}

	return c.doWithFallback(ctx, func(ctx context.Context, endpoint string, client *http.Client) (*http.Response, error) {
		reqURL, err := url.JoinPath(endpoint, path)
		if err != nil {
			return nil, fmt.Errorf("invalid request URL: %w", err)
		}

		var reqBody io.Reader
		if bodyBytes != nil {
			reqBody = bytes.NewReader(bodyBytes)
		}

		log.Printf("[DEBUG] Marketplace request: %s %s", method, reqURL)

		req, err := http.NewRequestWithContext(ctx, method, reqURL, reqBody)
		if err != nil {
			return nil, fmt.Errorf("failed to create request: %w", err)
		}

		// The device credential, cloud endpoint only. Never logged.
		if cloudBearer != "" && endpoint == c.cfg.EndpointURL {
			req.Header.Set("Authorization", "Bearer "+cloudBearer)
		}
		// Add API version metadata per FR-016
		req.Header.Set("x-marketplace-api-version", c.cfg.APIVersion)
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("request failed: %w", err)
		}

		log.Printf("[DEBUG] Marketplace response: %d for %s %s", resp.StatusCode, method, reqURL)
		return resp, nil
	})
}

// ErrForeignBundleOrigin: a bundle URL names an origin other than the
// marketplace's. Plugin artifacts come only from our cloud (ut-docs#7798), so
// a filtered network that allows the marketplace can always update plugins.
var ErrForeignBundleOrigin = errors.New("bundle url is not on the marketplace origin")

// ResolveURL turns a possibly-relative marketplace URL (e.g. the bundle_url
// "/api/v1/downloads/artifact/...") into an absolute URL against the configured
// endpoint origin. An absolute input is returned unchanged only when its origin
// (scheme, host, port) is the endpoint's; with a dev override active the
// configured real endpoint is accepted too (requests fall back to it). Any
// other origin is refused with ErrForeignBundleOrigin.
func (c *Client) ResolveURL(ref string) (string, error) {
	endpoint := c.endpoint()
	base, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("invalid marketplace endpoint %q: %w", endpoint, err)
	}
	r, err := url.Parse(ref)
	if err != nil {
		return "", fmt.Errorf("invalid bundle url %q: %w", ref, err)
	}
	resolved := base.ResolveReference(r)
	if sameOrigin(resolved, base) {
		return resolved.String(), nil
	}
	if c.devOverrideActive {
		if real, err := url.Parse(c.cfg.EndpointURL); err == nil && sameOrigin(resolved, real) {
			return resolved.String(), nil
		}
	}
	return "", fmt.Errorf("%w: %s", ErrForeignBundleOrigin, resolved.Host)
}

// sameOrigin compares lower-cased scheme, hostname and effective port
// (default 80/443).
func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Hostname(), b.Hostname()) &&
		effectivePort(a) == effectivePort(b)
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

func DeviceIDFromConfig(cfg *config.MarketplaceConfig) string {
	if cfg == nil {
		return "pos-device-1"
	}
	if cfg.DeviceID != "" {
		return cfg.DeviceID
	}
	hostname, _ := os.Hostname()
	if hostname != "" {
		return hostname
	}
	return "pos-device-1"
}

// CatalogService implements catalog browsing operations.

// ListPluginsRequest matches the proto contract.
type ListPluginsRequest struct {
	Locale     string `json:"locale,omitempty"`
	DeviceArch string `json:"device_arch,omitempty"`
	// HostVersion is the till version asking, sent as given; empty → the
	// running release (hostVersion), omitted entirely on a dev build.
	HostVersion string `json:"host_version,omitempty"`
	// Capability filters by canonical plugin_type (ADR-0002 taxonomy,
	// e.g. "payment", "report") — NOT a device/runtime capability
	// filter. That's a distinct concept, see PluginSummary.Capabilities
	// below (sourced from the manifest's required_capabilities).
	Capability []string `json:"capability,omitempty"`
	// Market asks the catalogue for the listings meant for one market
	// (ISO 3166-1 alpha-2, wire key `markets`, ADR-0129 §4). The catalogue
	// treats a listing with no markets as meant for every market, so a
	// caller that must tell the two apart (ADR-0172 §2) also checks
	// PluginSummary.Markets itself.
	Market string `json:"markets,omitempty"`
	// ShopType asks for the listings built for one ADR-0026 shop type (wire
	// key `shop_type`, ut-docs#7246). A listing naming no shop type is not
	// returned: the filter says "built for", silence is not a claim.
	ShopType  string `json:"shop_type,omitempty"`
	PageToken string `json:"page_token,omitempty"`
}

// PluginSummary represents a plugin in the catalog (matches OpenAPI schema).
type PluginSummary struct {
	ID            string   `json:"id"`         // UUID
	ListingID     string   `json:"listing_id"` // For backward compatibility
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Vendor        string   `json:"vendor,omitempty"` // catalog API returns a plain name string
	PaidListing   bool     `json:"paid_listing,omitempty"`
	DeveloperID   string   `json:"developer_id"` // For backward compatibility
	Version       string   `json:"version"`
	TrustTier     string   `json:"trust_tier"`
	Capabilities  []string `json:"capabilities,omitempty"`
	Permissions   []string `json:"permissions,omitempty"` // manifest capability scopes (FR-006 permission badges)
	CanonicalType string   `json:"canonical_type"`        // For backward compatibility
	PriceFlag     string   `json:"price_flag,omitempty"`
	Architectures []string `json:"architectures,omitempty"`
	DeviceArch    string   `json:"device_arch"` // For backward compatibility
	// MinHostVersion is the oldest till version the listing runs on.
	MinHostVersion string  `json:"min_host_version,omitempty"`
	IconURL        string  `json:"icon_url,omitempty"`
	Rating         float64 `json:"rating,omitempty"`
	ReviewCount    int     `json:"review_count,omitempty"`
	DownloadCount  int     `json:"download_count,omitempty"`
	ArtifactURL    string  `json:"artifact_url"`  // For backward compatibility
	ArtifactHash   string  `json:"artifact_hash"` // For backward compatibility
	// AvailableLocales is the per-listing locale list (wire key
	// availableLocales in the live protojson schema) — a listing can serve
	// multiple locales, so this is an array, never a single value.
	AvailableLocales []string `json:"available_locales,omitempty"`
	// Markets is where the listing is meant to be used (ISO 3166-1 alpha-2,
	// upper case; wire key `markets`, ADR-0129 §3). Empty = every market.
	// ADR-0172 §2: an auto-install needs the shop's country named here
	// explicitly, never the empty "every market".
	Markets []string `json:"markets,omitempty"`
	// ShopTypes are the ADR-0026 shop types the listing is built for (wire
	// key `shopTypes` on the REST gateway, `shop_types` in snapshots;
	// ut-docs#7246). Empty = it names none. A hint for suggestions only.
	ShopTypes []string `json:"shop_types,omitempty"`
	// TestOnly marks a listing built against a fake platform (ADR-0215
	// amendment item 10). The till never lists it (dropTestOnly).
	TestOnly bool `json:"test_only,omitempty"`
	// Hosts is where the plugin runs (manifest `hosts`: "till", "cloud").
	// Absent on an older catalogue or cached snapshot: see IsCloudHosted.
	Hosts []string `json:"hosts,omitempty"`
	// ChannelKind is the channel block's kind (web_shop, marketplace, ...)
	// for a cloud-hosted channel listing; "" otherwise (ut-docs#7769).
	ChannelKind string `json:"channel_kind,omitempty"`
	ApprovedAt  string `json:"approved_at,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

// IsCloudHosted reports whether the listing runs in the Universal Till cloud
// and never on a till (ADR-0169 s3, ut-docs#7769): its hosts name "cloud"
// and not "till". A catalogue (or cached snapshot) without hosts falls back
// to the type: every channel plugin is cloud-hosted.
func (p PluginSummary) IsCloudHosted() bool {
	if len(p.Hosts) == 0 {
		return p.CanonicalType == "channel"
	}
	cloud, till := false, false
	for _, h := range p.Hosts {
		switch h {
		case "cloud":
			cloud = true
		case "till":
			till = true
		}
	}
	return cloud && !till
}

// UnmarshalJSON maps the live catalog wire format onto PluginSummary. The
// deployed marketplace returns a flattened camelCase schema (id, type,
// trustLevel, vendor as a plain string, requiredCapabilities, minHostVersion,
// paidListing); the POS historically expected a richer snake_case schema. We
// accept both so the catalog decodes regardless of which the server sends.
func (p *PluginSummary) UnmarshalJSON(data []byte) error {
	var w struct {
		ID                    string   `json:"id"`
		ListingID             string   `json:"listing_id"`
		Name                  string   `json:"name"`
		Description           string   `json:"description"`
		Vendor                string   `json:"vendor"`
		DeveloperID           string   `json:"developer_id"`
		Version               string   `json:"version"`
		Type                  string   `json:"type"`
		CanonicalType         string   `json:"canonical_type"`
		TrustLevel            string   `json:"trustLevel"`
		TrustTier             string   `json:"trust_tier"`
		RequiredCapabilities  []string `json:"requiredCapabilities"`
		Capabilities          []string `json:"capabilities"`
		Permissions           []string `json:"permissions"`
		MinHostVersion        string   `json:"minHostVersion"`
		MinHostVersionSnake   string   `json:"min_host_version"`
		PriceFlag             string   `json:"price_flag"`
		PaidListing           bool     `json:"paidListing"`
		PaidListingSnake      bool     `json:"paid_listing"`
		Architectures         []string `json:"architectures"`
		DeviceArch            string   `json:"device_arch"`
		IconURLCamel          string   `json:"iconUrl"`
		IconURL               string   `json:"icon_url"`
		Rating                float64  `json:"rating"`
		ReviewCount           int      `json:"review_count"`
		DownloadCount         int      `json:"download_count"`
		ArtifactURL           string   `json:"artifact_url"`
		ArtifactHash          string   `json:"artifact_hash"`
		AvailableLocalesCamel []string `json:"availableLocales"`
		AvailableLocales      []string `json:"available_locales"`
		Markets               []string `json:"markets"`
		ShopTypesCamel        []string `json:"shopTypes"`
		ShopTypes             []string `json:"shop_types"`
		TestOnlyCamel         bool     `json:"testOnly"`
		TestOnlySnake         bool     `json:"test_only"`
		Hosts                 []string `json:"hosts"`
		ChannelKind           string   `json:"channel_kind"`
		ChannelKindCamel      string   `json:"channelKind"`
		ApprovedAt            string   `json:"approved_at"`
		CreatedAt             string   `json:"created_at"`
		UpdatedAt             string   `json:"updated_at"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}

	// The catalog id IS the listing id used for install/download-token.
	p.ID = firstNonEmptyStr(w.ID, w.ListingID)
	p.ListingID = firstNonEmptyStr(w.ListingID, w.ID)
	p.Name = w.Name
	p.Description = w.Description
	p.Vendor = w.Vendor
	p.DeveloperID = firstNonEmptyStr(w.DeveloperID, w.Vendor)
	p.Version = w.Version
	p.CanonicalType = firstNonEmptyStr(w.CanonicalType, w.Type)
	p.TrustTier = firstNonEmptyStr(w.TrustTier, w.TrustLevel)
	p.PriceFlag = w.PriceFlag
	p.PaidListing = w.PaidListing || w.PaidListingSnake
	p.Architectures = w.Architectures
	p.DeviceArch = w.DeviceArch
	p.MinHostVersion = firstNonEmptyStr(w.MinHostVersion, w.MinHostVersionSnake)
	p.IconURL = firstNonEmptyStr(w.IconURL, w.IconURLCamel)
	p.Rating = w.Rating
	p.ReviewCount = w.ReviewCount
	p.DownloadCount = w.DownloadCount
	p.ArtifactURL = w.ArtifactURL
	p.ArtifactHash = w.ArtifactHash
	// Prefer the camelCase key — that's what the live protojson schema
	// actually sends — with the snake_case one as the canonical fallback,
	// mirroring IconURL/PaidListing above.
	p.AvailableLocales = w.AvailableLocalesCamel
	if len(p.AvailableLocales) == 0 {
		p.AvailableLocales = w.AvailableLocales
	}
	p.Markets = w.Markets
	// Same camelCase-first rule as AvailableLocales above.
	p.ShopTypes = w.ShopTypesCamel
	if len(p.ShopTypes) == 0 {
		p.ShopTypes = w.ShopTypes
	}
	p.TestOnly = w.TestOnlyCamel || w.TestOnlySnake
	p.Hosts = w.Hosts
	p.ChannelKind = firstNonEmptyStr(w.ChannelKind, w.ChannelKindCamel)
	p.ApprovedAt = w.ApprovedAt
	p.CreatedAt = w.CreatedAt
	p.UpdatedAt = w.UpdatedAt

	p.Capabilities = w.Capabilities
	if len(p.Capabilities) == 0 {
		p.Capabilities = w.RequiredCapabilities
	}
	p.Permissions = w.Permissions
	return nil
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// ListPluginsResponse contains paginated catalog results (matches OpenAPI schema).
type ListPluginsResponse struct {
	Plugins    []PluginSummary `json:"plugins"`
	Pagination *Pagination     `json:"pagination,omitempty"`
	// Legacy fields for backward compatibility
	NextPageToken   string `json:"next_page_token,omitempty"`
	SnapshotVersion int64  `json:"snapshot_version,omitempty"`
}

// UnmarshalJSON maps the live catalog wire format's pagination fields
// (protojson camelCase: nextPageToken, snapshotVersion — see
// TestPluginSummary_DecodesLiveWireFormat's fixture and ut-cloud's own
// cloudv1.ListPluginsResponse proto, which has no snake_case alternative on
// the wire at all) onto ListPluginsResponse, same reasoning and pattern as
// PluginSummary.UnmarshalJSON above. Without this, NextPageToken/
// SnapshotVersion only ever populated from a response this client encoded
// itself (tests), never from the real server — ut-docs#1108: a caller that
// loops on NextPageToken to page through the full catalog would silently
// stop after page one in production, believing there was nothing more.
//
// snapshotVersion is a STRING on the live wire, not a number: protojson
// serializes int64/uint64 fields as JSON strings (avoiding precision loss in
// JS's float64 numbers), confirmed by testdata/cloud_list_plugins_response.json
// (captured from ut-cloud's real protojson output: "snapshotVersion":"0").
// The legacy snake_case field predates protojson and has only ever appeared
// as a bare number in this client's own tests/fixtures, so it stays int64.
//
// SnapshotVersionCamel decodes into json.RawMessage, not string: a plain
// `string` field would make the WHOLE response fail to decode — including
// Plugins and NextPageTokenCamel, the fields ut-docs#1108's pagination loop
// actually depends on — if snapshotVersion ever arrived as a bare JSON
// number (e.g. a future protojson option change, or some intermediate
// gateway/proxy re-serializing the body) instead of the quoted string the
// live wire sends today: encoding/json rejects a number into a string field
// for the WHOLE struct, not just that one field. RawMessage defers parsing
// so parseSnapshotVersionCamel below can accept either shape and the rest of
// the response still decodes even if it can't.
func (r *ListPluginsResponse) UnmarshalJSON(data []byte) error {
	var w struct {
		Plugins              []PluginSummary `json:"plugins"`
		Pagination           *Pagination     `json:"pagination"`
		NextPageTokenCamel   string          `json:"nextPageToken"`
		NextPageToken        string          `json:"next_page_token"`
		SnapshotVersionCamel json.RawMessage `json:"snapshotVersion"`
		SnapshotVersion      int64           `json:"snapshot_version"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	r.Plugins = w.Plugins
	r.Pagination = w.Pagination
	r.NextPageToken = firstNonEmptyStr(w.NextPageTokenCamel, w.NextPageToken)
	r.SnapshotVersion = w.SnapshotVersion
	if v, ok := parseSnapshotVersionCamel(w.SnapshotVersionCamel); ok {
		r.SnapshotVersion = v
	}
	return nil
}

// parseSnapshotVersionCamel accepts snapshotVersion in either shape actually
// seen or plausible on the wire: a quoted string (the real, deployed
// marketplace's protojson output today) or a bare number (never observed,
// but a single intermediate proxy/gateway config change away) — see
// ListPluginsResponse.UnmarshalJSON. ok=false (value left alone, caller keeps
// the snake_case/zero fallback) covers both "field absent" and "present but
// neither shape parses", the same silent-fallback posture the snake_case
// legacy field already has.
func parseSnapshotVersionCamel(raw json.RawMessage) (v int64, ok bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if s == "" {
			return 0, false
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n, true
		}
		return 0, false
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, true
	}
	return 0, false
}

// Pagination contains pagination metadata
type Pagination struct {
	Page        int  `json:"page"`
	PageSize    int  `json:"page_size"`
	TotalItems  int  `json:"total_items"`
	TotalPages  int  `json:"total_pages"`
	HasNext     bool `json:"has_next"`
	HasPrevious bool `json:"has_previous"`
}

// releaseVersion returns v (minus a leading "v") when it is a plain dotted
// release number like "0.9.4", else "" — a dev or pre-release build has no
// version the cloud can compare, so it sends none and filters nothing.
func releaseVersion(v string) string {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" {
		return ""
	}
	for _, seg := range strings.Split(v, ".") {
		if seg == "" {
			return ""
		}
		if _, err := strconv.Atoi(seg); err != nil {
			return ""
		}
	}
	return v
}

// versionParts parses the leading number of each dot segment ("v1.2.0-beta"
// → [1 2 0]); ok is false when no segment starts with a digit.
func versionParts(v string) (parts []int, ok bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	for _, seg := range strings.Split(v, ".") {
		end := 0
		for end < len(seg) && seg[end] >= '0' && seg[end] <= '9' {
			end++
		}
		n, err := strconv.Atoi(seg[:end])
		if err == nil {
			ok = true
		}
		parts = append(parts, n)
	}
	return parts, ok
}

// hostTooOld reports whether a listing needing minHost can't run on host
// (both non-empty; an unparseable minHost is left to the cloud).
func hostTooOld(minHost, host string) bool {
	req, okR := versionParts(minHost)
	have, okH := versionParts(host)
	if !okR || !okH {
		return false
	}
	for i := 0; i < max(len(req), len(have)); i++ {
		var r, h int
		if i < len(req) {
			r = req[i]
		}
		if i < len(have) {
			h = have[i]
		}
		if r != h {
			return r > h
		}
	}
	return false
}

// dropIncompatibleHost filters out listings whose MinHostVersion is newer
// than host; an empty host (dev build) keeps everything.
func dropIncompatibleHost(plugins []PluginSummary, host string) []PluginSummary {
	if host == "" {
		return plugins
	}
	kept := plugins[:0]
	for _, p := range plugins {
		if p.MinHostVersion != "" && hostTooOld(p.MinHostVersion, host) {
			log.Printf("[DEBUG] catalog: hiding %s %s — needs till %s, running %s", p.ID, p.Version, p.MinHostVersion, host)
			continue
		}
		kept = append(kept, p)
	}
	return kept
}

// dropTestOnly removes `test_only` listings: a release till never offers one
// (ADR-0215 amendment item 10), whatever the cloud sent.
func dropTestOnly(plugins []PluginSummary) []PluginSummary {
	kept := plugins[:0]
	for _, p := range plugins {
		if !p.TestOnly {
			kept = append(kept, p)
		}
	}
	return kept
}

// hostVersion is the running till version sent as host_version; a var so
// tests can pin it.
var hostVersion = func() string { return buildinfo.Version }

// ListPlugins fetches the marketplace catalog with optional filters.
func (c *Client) ListPlugins(ctx context.Context, req *ListPluginsRequest) (*ListPluginsResponse, error) {
	// Build query parameters (matches OpenAPI spec)
	params := url.Values{}
	if req.Locale != "" {
		params.Set("locale", req.Locale)
	}
	if req.DeviceArch != "" {
		// The gateway's field is device_arch; grpc-gateway silently drops
		// unknown keys, so the old "arch" left the catalog unfiltered
		// (ut-docs#2673).
		params.Set("device_arch", req.DeviceArch)
	}
	host := strings.TrimSpace(req.HostVersion)
	if host == "" {
		host = releaseVersion(hostVersion())
	}
	if host != "" {
		params.Set("host_version", host)
	}
	for _, cap := range req.Capability {
		// Map to 'capability' parameter as per OpenAPI
		params.Add("capability", cap)
	}
	if m := strings.TrimSpace(req.Market); m != "" {
		params.Set("markets", m)
	}
	if st := strings.TrimSpace(req.ShopType); st != "" {
		params.Set("shop_type", st)
	}
	// Note: Real API uses page/page_size instead of page_token
	if req.PageToken != "" {
		params.Set("page_token", req.PageToken)
	}

	resp, err := c.doWithFallback(ctx, func(ctx context.Context, endpoint string, client *http.Client) (*http.Response, error) {
		reqURL, err := url.JoinPath(endpoint, "/v1/catalog/plugins")
		if err != nil {
			return nil, fmt.Errorf("invalid request URL: %w", err)
		}
		parsedURL, err := url.Parse(reqURL)
		if err != nil {
			return nil, fmt.Errorf("failed to parse URL: %w", err)
		}
		parsedURL.RawQuery = params.Encode()

		httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("failed to create request: %w", err)
		}
		httpReq.Header.Set("x-marketplace-api-version", c.cfg.APIVersion)

		log.Printf("[DEBUG] Marketplace request: GET %s", parsedURL.String())
		resp, err := client.Do(httpReq)
		if err != nil {
			return nil, fmt.Errorf("request failed: %w", err)
		}
		log.Printf("[DEBUG] Marketplace response: %d", resp.StatusCode)
		return resp, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("catalog request failed: status %d", resp.StatusCode)
	}

	var result ListPluginsResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode catalog response: %w", err)
	}
	// Defence in depth: an older cloud may ignore host_version, so drop
	// listings that need a newer till here too.
	result.Plugins = dropIncompatibleHost(result.Plugins, host)
	result.Plugins = dropTestOnly(result.Plugins)

	return &result, nil
}

// DownloadService implements plugin download operations.

// IssueDownloadTokenRequest matches the proto contract (legacy fields maintained for compatibility).
type IssueDownloadTokenRequest struct {
	PluginID   string `json:"listing_id"`
	Version    string `json:"version,omitempty"`
	MerchantID string `json:"merchant_id"`
	StoreID    string `json:"store_id"`
	DeviceID   string `json:"device_id"`
	DeviceArch string `json:"device_arch"`
	// HostVersion is the till version asking (ut-docs#8865): the marketplace
	// then answers with a release this till can run, or with till_too_old.
	// Empty = filled in by IssueDownloadToken; a build that is not a release
	// sends none.
	HostVersion string `json:"host_version,omitempty"`
}

type issueDownloadTokenEnvelope struct {
	Data  *IssueDownloadTokenResponse `json:"data"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// maxErrorReasonLen caps an APIError.Reason; the known reasons are short words.
const maxErrorReasonLen = 32

// errorDataReason reads data.reason from an error envelope's data object,
// trimmed and capped. Anything that is not an object with a string reason
// yields "" (a plain removal sends no data).
func errorDataReason(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var d struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return ""
	}
	r := strings.TrimSpace(d.Reason)
	if len(r) > maxErrorReasonLen {
		r = r[:maxErrorReasonLen]
	}
	return r
}

// maxErrorEnvelopeBody bounds a non-2xx body read for its error code.
const maxErrorEnvelopeBody = 4 << 10

var errorCodeRe = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// ReadErrorCode reads at most 4 KiB of r and returns the cloud error
// envelope's error.code, or "" for an empty, HTML, garbage or oversized body
// or a code outside ^[a-z0-9_]{1,64}$ (so a hostile code never reaches a log).
// It never returns or keeps the message or the body (ut-docs#7996).
func ReadErrorCode(r io.Reader) string {
	raw, err := io.ReadAll(io.LimitReader(r, maxErrorEnvelopeBody+1))
	if err != nil || len(raw) > maxErrorEnvelopeBody {
		return ""
	}
	var env struct {
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Error == nil || !errorCodeRe.MatchString(env.Error.Code) {
		return ""
	}
	return env.Error.Code
}

// APIError is a structured error decoded from a marketplace JSON envelope's
// `error` field (`{code, message}`, matching ut-cloud's `apiError` shape).
// Callers can `errors.As` it to react to a specific code (e.g. "not_entitled"
// — ut-docs#673) instead of parsing prose out of Error().
type APIError struct {
	Code    string
	Message string
	// Reason is the optional data.reason the cloud adds to a device_revoked
	// answer ("replaced" or "moved"); empty for a plain removal and for every
	// other code (ut-docs#5187). It does not appear in Error().
	Reason string
}

func (e *APIError) Error() string {
	switch {
	case e.Code != "" && e.Message != "":
		return fmt.Sprintf("marketplace: %s: %s", e.Code, e.Message)
	case e.Message != "":
		return fmt.Sprintf("marketplace: %s", e.Message)
	case e.Code != "":
		return fmt.Sprintf("marketplace: %s", e.Code)
	default:
		return "marketplace: request failed"
	}
}

// IssueDownloadTokenResponse contains download authorization.
type IssueDownloadTokenResponse struct {
	Token              string `json:"token"`
	BundleURL          string `json:"bundle_url"`
	ReleaseID          string `json:"release_id"`
	Version            string `json:"version"`
	ChecksumSHA256     string `json:"checksum_sha256"`
	Signature          string `json:"signature"`
	ExpiresAt          string `json:"expires_at"`
	ResumableSupported bool   `json:"resumable_supported"`
	ResumableURL       string `json:"resumable_url"`
}

// IssueDownloadToken requests a pre-signed download URL for a plugin.
func (c *Client) IssueDownloadToken(ctx context.Context, req *IssueDownloadTokenRequest) (*IssueDownloadTokenResponse, error) {
	asked := *req
	if strings.TrimSpace(asked.HostVersion) == "" {
		asked.HostVersion = releaseVersion(hostVersion())
	}
	body, err := json.Marshal(asked)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal download request: %w", err)
	}

	// ADR-0120 Phase 2 F1 (ut-docs#2930): the cloud issues a paid plugin
	// only to a till that sends its device credential, and takes the
	// merchant from that store, not from the body.
	resp, err := c.doRequestAs(ctx, http.MethodPost, "/v1/downloads/tokens", bytes.NewReader(body), strings.TrimSpace(c.cfg.MerchantToken))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// Decode the envelope regardless of status first — ut-cloud answers a
	// blocked download (e.g. a paid listing needing approval) with a non-200
	// status AND a structured {code, message} error body, not just a status
	// code (ut-docs#673). Bailing on status before decoding, as this used to,
	// silently threw that reason away.
	rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxDownloadTokenBody))
	var envelope issueDownloadTokenEnvelope
	decodeErr := json.Unmarshal(rawBody, &envelope)
	if readErr != nil {
		decodeErr = readErr
	}
	if envelope.Error != nil {
		// ut-docs#5187: a device_revoked answer carries data.reason.
		var errData struct {
			Data json.RawMessage `json:"data"`
		}
		_ = json.Unmarshal(rawBody, &errData)
		return nil, &APIError{Code: envelope.Error.Code, Message: envelope.Error.Message, Reason: errorDataReason(errData.Data)}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download token request failed: status %d", resp.StatusCode)
	}
	if decodeErr != nil {
		return nil, fmt.Errorf("failed to decode download token response: %w", decodeErr)
	}
	if envelope.Data == nil {
		return nil, fmt.Errorf("download token request failed: missing response data")
	}
	return envelope.Data, nil
}

// maxDownloadTokenBody caps the download-token answer read into memory.
const maxDownloadTokenBody = 1 << 20

// AckDownloadRequest reports download outcome.
type AckDownloadRequest struct {
	PluginID      string `json:"plugin_id"`
	Version       string `json:"version"`
	Token         string `json:"token"`
	Success       bool   `json:"success"`
	FailureReason string `json:"failure_reason,omitempty"`
}

// AckDownload acknowledges a completed or failed download.
//
// Called by both till-side download paths (MarketplaceInstaller.Install and
// MarketplaceInstaller.DownloadToStore, internal/plugins/
// installer_marketplace.go / installer_store.go, via the shared
// ackDownload helper) right after DownloadManager.Download returns, success
// or failure (ut-docs#2381) — best-effort, so an ack failure never affects
// the install/download's own result. ut-cloud's grpc-gateway exposes POST
// /v1/download/ack, and its downloadsvc.Service.AckDownload consumes the
// single-use token and records download-completion/checksum-mismatch
// metrics.
func (c *Client) AckDownload(ctx context.Context, req *AckDownloadRequest) error {
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("failed to marshal request: %w", err)
	}

	resp, err := c.doRequest(ctx, http.MethodPost, "/v1/download/ack", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("download ack failed: status %d", resp.StatusCode)
	}

	return nil
}

// GetRevocationsRequest requests revocation updates.
type GetRevocationsRequest struct {
	SinceVersion int64 `json:"since_version"`
}

// Revocation represents a plugin revocation action.
//
// Tags match ut-cloud's real wire format (camelCase), not this till's own
// snake_case API convention — same correction ut-docs#2380 made to
// plugins.RevocationEntry, the live equivalent of this struct.
type Revocation struct {
	PluginID   string `json:"pluginId"` // marketplace listing UUID (ut-docs#5653)
	ManifestID string `json:"manifestId,omitempty"`
	Version    string `json:"version,omitempty"` // Empty means all versions
	Action     string `json:"action"`            // disable | delete
	Reason     string `json:"reason"`
}

// GetRevocationsResponse contains revocation feed.
//
// LatestVersion is a string, not a number: ut-cloud's protojson encoder
// serializes it as a JSON string (e.g. "43"), so int64 here would fail
// json.Unmarshal outright on the first real response, not just decode it
// as empty (ut-docs#2386).
type GetRevocationsResponse struct {
	Revocations   []Revocation `json:"revocations"`
	LatestVersion string       `json:"latestVersion,omitempty"`
}

// GetRevocations fetches plugin revocations since a given version.
//
// No production caller (ut-docs#1566): superseded by
// plugins.RevocationChecker.SyncRevocations (internal/plugins/
// revocation.go), which is the live mechanism — internal/server's
// BackgroundJobs runs it on a 30-minute ticker whenever a marketplace
// endpoint is configured, and it fetches GET /v1/revocations over its own
// http.Client and disables each revoked plugin directly. That
// implementation never adopted this client method (or its since_version
// cursor — it re-reads the full feed every tick), so this remains only a
// typed accessor over the same endpoint, exercised by TestGetRevocations
// and TestGetRevocationsServerError. Left in place rather than deleted
// because the two implementations of the same feed are a consolidation
// question, not a mechanical cleanup.
func (c *Client) GetRevocations(ctx context.Context, req *GetRevocationsRequest) (*GetRevocationsResponse, error) {
	reqURL, err := url.JoinPath(c.endpoint(), "/v1/revocations")
	if err != nil {
		return nil, fmt.Errorf("invalid request URL: %w", err)
	}

	parsedURL, err := url.Parse(reqURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse URL: %w", err)
	}

	query := parsedURL.Query()
	query.Set("since_version", fmt.Sprintf("%d", req.SinceVersion))
	parsedURL.RawQuery = query.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	httpReq.Header.Set("x-marketplace-api-version", c.cfg.APIVersion)

	// Dead code today (zero callers — revocation checking uses a separate
	// implementation), so this intentionally isn't wired through
	// doWithFallback; cloudClient is the safe default if that ever changes.
	resp, err := c.cloudClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("revocations request failed: status %d", resp.StatusCode)
	}

	var result GetRevocationsResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode revocations response: %w", err)
	}

	return &result, nil
}
