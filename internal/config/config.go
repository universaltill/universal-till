package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/universaltill/universal-till/catimport/catalogrules"
	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/taxrate"
)

type Locales struct {
	Currency string
	// CurrencyDisplay is store.currency_display: auto|symbol|code
	// (ut-docs#5410). Loaded from the settings store at boot; there is no
	// env override.
	CurrencyDisplay string
	Locale          string
	// TaxRateBP is the shop's default VAT rate in basis points (810 = 8.1 %),
	// ut-docs#3259. UT_TAX_RATE and the stored store.tax_rate setting stay
	// percent strings; internal/taxrate.ParsePercent/FormatPercent convert.
	TaxRateBP    int
	TaxInclusive bool

	// CurrencySymbol was removed (ut-docs#1172): it was a dead, drift-prone
	// setting that nothing but its own load/save round-trip ever touched —
	// the wizard writes Currency (a code) but never this, so a shop that
	// changed currency kept whatever symbol booted with it. Every live
	// symbol display, receipts included, already derives the symbol from
	// Currency alone via httpx's currency registry (internal/httpx/currency.go),
	// so this second, independently-driftable copy just needed deleting.

	// add more fields as needed (DB, SB, etc.)
}

type MarketplaceConfig struct {
	// Production/Staging/Custom endpoint (FR-015)
	EndpointURL string
	StoreID     string
	DeviceID    string
	PublicKey   string
	// UploadToken authenticates the install-intent status-report endpoint.
	UploadToken string
	// MerchantToken is this till's cloud credential (ADR-0116 per-device
	// token since rotation; read it through enroll.Effective). Sent as the
	// bearer on till-facing cloud routes, including the plugin
	// download-token request (ut-docs#2930).
	MerchantToken string

	// ClientID is the merchant id the till names in marketplace requests.
	// (Its old OAuth2 ClientSecret partner is gone with the retired
	// scheme-(b) merchant token, ut-docs#3577.)
	ClientID string

	// API version pinning (FR-016)
	APIVersion string // semver format: "1.2.3"

	// DevMode mirrors Config.DevMode, co-located here because the
	// marketplace Client only holds *MarketplaceConfig, not the full
	// Config — this is what actually gates DevOverrideURL (FR-015).
	DevMode bool

	// Dev-mode local override (FR-015, only honored when DevMode is true)
	DevOverrideURL string

	// Health check timeout for endpoint validation (FR-015)
	HealthCheckTimeoutSec int

	// Fallback timeout for dev override (FR-015)
	FallbackTimeoutSec int

	// Request timeout for marketplace HTTP calls
	RequestTimeoutSec int
}

// DefaultStoreName is the name a till has before its owner names it: the
// UT_STORE_NAME fallback, and the value migration 001 seeds into store.name.
// It is a placeholder, never a real shop name (ut-docs#3096).
const DefaultStoreName = "My Store"

// cloudDefaultStoreName is what the cloud's /api/v1/stores/register names a
// shop that registered with a blank name (ut-cloud handlers/stores.go).
const cloudDefaultStoreName = "Universal Till store"

// IsPlaceholderStoreName reports whether name is blank or one of the
// defaults the till or the cloud fills in for an unnamed shop, compared
// trimmed and case-insensitively. The setup wizard refuses such a name, and
// registration never sends one (ut-docs#3096).
func IsPlaceholderStoreName(name string) bool {
	name = strings.TrimSpace(name)
	return name == "" || strings.EqualFold(name, DefaultStoreName) || strings.EqualFold(name, cloudDefaultStoreName)
}

// MaxStoreNameRunes bounds a shop name after trimming — the same limit
// ut-cloud's claims.MaxStoreNameRunes puts on a rename from my. (ut-docs#3115).
const MaxStoreNameRunes = 80

// Reasons NormalizeStoreName refuses a name; compare with errors.Is.
var (
	// ErrStoreNameRequired: blank (after trimming, or only invisible
	// joiners) or a placeholder (IsPlaceholderStoreName).
	ErrStoreNameRequired = errors.New("store name required")
	// ErrStoreNameTooLong: more than MaxStoreNameRunes characters.
	ErrStoreNameTooLong = errors.New("store name too long")
	// ErrStoreNameInvalidChars: invalid UTF-8, control characters (line
	// breaks and tabs included), bidi override/isolate characters or
	// invisible format characters other than ZWNJ/ZWJ.
	ErrStoreNameInvalidChars = errors.New("store name has invalid characters")
)

// isBidiControl reports the explicit bidi embedding/override (U+202A–U+202E)
// and isolate (U+2066–U+2069) characters: they can make a name render as
// something other than what it stores on a receipt.
func isBidiControl(r rune) bool {
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069)
}

// isInvisibleFormat reports a Unicode format (Cf) character other than
// ZWNJ (U+200C) and ZWJ (U+200D), which Persian words and emoji sequences
// need.
func isInvisibleFormat(r rune) bool {
	return unicode.Is(unicode.Cf, r) && r != 0x200C && r != 0x200D
}

// NormalizeStoreName trims s and checks it as a shop name (ut-docs#3115).
// It mirrors ut-cloud's claims.NormalizeStoreName — valid UTF-8, 1 to
// MaxStoreNameRunes runes, no control, bidi-control or invisible format
// characters (ZWNJ/ZWJ allowed, but not on their own) — so a name the
// till accepts is one the cloud would accept too, and additionally refuses
// the placeholders IsPlaceholderStoreName knows. A refusal wraps one of
// ErrStoreNameRequired, ErrStoreNameTooLong or ErrStoreNameInvalidChars.
func NormalizeStoreName(s string) (string, error) {
	s, err := NormalizePlaceName(s)
	if err != nil {
		return "", err
	}
	if IsPlaceholderStoreName(s) {
		return "", ErrStoreNameRequired
	}
	return s, nil
}

// NormalizePlaceName is NormalizeStoreName without the placeholder refusal
// (ut-docs#7717, ADR-0238 d1): the one rule for a town or city, a till name
// sent to the cloud and a shop-details contact name. Same errors.
func NormalizePlaceName(s string) (string, error) { return NormalizeLine(s, MaxStoreNameRunes) }

// NormalizeLine is the shared body of NormalizePlaceName with its own rune
// cap: trimmed, valid UTF-8, 1 to maxRunes runes, no control, bidi-control or
// invisible format characters (ZWNJ/ZWJ allowed, not on their own). The
// shop-details address fields use it with 200 (ut-docs#7720).
func NormalizeLine(s string, maxRunes int) (string, error) {
	if !utf8.ValidString(s) {
		return "", ErrStoreNameInvalidChars
	}
	s = strings.TrimSpace(s)
	switch n := utf8.RuneCountInString(s); {
	case n == 0:
		return "", ErrStoreNameRequired
	case n > maxRunes:
		return "", ErrStoreNameTooLong
	}
	if strings.ContainsFunc(s, unicode.IsControl) ||
		strings.ContainsFunc(s, isBidiControl) ||
		strings.ContainsFunc(s, isInvisibleFormat) {
		return "", ErrStoreNameInvalidChars
	}
	if !strings.ContainsFunc(s, func(r rune) bool { return !unicode.Is(unicode.Cf, r) }) {
		return "", ErrStoreNameRequired
	}
	return s, nil
}

// CheckStoreName is the one shop-name check every till writer of store.name
// runs (ut-docs#5894): catalogrules.CheckSingleLineName (which also refuses
// U+2028/U+2029 and U+E0100-E01EF), then NormalizeStoreName, the order
// ut-docs#5874 used. It returns the trimmed name, or an error wrapping
// exactly one of ErrStoreNameRequired, ErrStoreNameTooLong or
// ErrStoreNameInvalidChars; a single-line refusal wraps
// ErrStoreNameInvalidChars too, so callers map errors one way. The error
// text never contains the value, so it is safe to log.
func CheckStoreName(s string) (string, error) {
	norm, err := catalogrules.CheckSingleLineName(s)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrStoreNameInvalidChars, err)
	}
	return NormalizeStoreName(norm)
}

// CheckRemoteStoreName is CheckStoreName without the placeholder refusal
// (ut-docs#6747): the cloud set_setting store.name directive. my.'s rename
// accepts a placeholder ("My Store") and the till must not refuse what my.
// accepted (#5860); a placeholder still shows the till's "Name your shop"
// notice. Same errors as CheckStoreName (never the value).
func CheckRemoteStoreName(s string) (string, error) {
	norm, err := catalogrules.CheckSingleLineName(s)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrStoreNameInvalidChars, err)
	}
	return NormalizePlaceName(norm)
}

type Config struct {
	StoreName     string
	ListenAddr    string
	Env           string
	DataDir       string
	DBPath        string
	Locales       Locales
	LogLevel      string
	Theme         string
	Marketplace   MarketplaceConfig
	DevMode       bool
	DefaultLocale string // BCP 47 format: en-US, fr-CA, es-MX, etc.
	// CompiledDefaultLocale is UT_DEFAULT_LOCALE's resolved value (or its
	// "en-US" fallback), captured once here and never touched again —
	// unlike Locales.Locale, which internal/settings.Store.LoadRuntimeConfig
	// overwrites with the shop's persisted store.locale on every boot after
	// the first (see that function's own doc comment). A caller that needs
	// "what did this till boot with before any shop ever touched its
	// locale" (ut-docs#1892's backfill is exactly this) must read THIS
	// field, not Locales.Locale, which is live-mutable state by the time
	// pages.Init ever sees it. Also distinct from the top-level
	// DefaultLocale field above, which is UT_MARKETPLACE_LOCALE — the
	// marketplace/catalog locale, an unrelated concept (ut-docs#863 review).
	CompiledDefaultLocale string
	// Demo is UT_DEMO (ADR-0113 §1.1, ut-docs#2687): the public "try the
	// till" demo mode. Read here once; nothing else reads UT_DEMO
	// (scripts/ci/guard-demo-env.sh). On its own it switches nothing on —
	// internal/app's start gate also needs DemoToken, the paths.Data("demo")
	// marker file and the database's demo_instance flag, and refuses to
	// start when any of them is missing.
	Demo bool
	// DemoToken is UT_DEMO_TOKEN: the per-till secret the demo broker sends
	// in X-UT-Demo-Token on every proxied request (ADR-0113 §1.3).
	DemoToken string
	// AuthDisabled is UT_AUTH=off (auth.Disabled), the CI/dev escape hatch
	// that turns the session middleware off. Read here once at boot so
	// pages.Init and the demo start gate (which refuses Demo with auth off,
	// ADR-0113 §1.9) see the same value.
	AuthDisabled bool
	// CSPReportOnly is UT_CSP_REPORT_ONLY (ut-docs#2913, slice 1): when on,
	// every response carries a Content-Security-Policy-Report-Only header
	// and POST /csp-report collects the violations browsers report, so the
	// policy can be inventoried before a later slice enforces it. Default
	// off; an unparseable value is off too, like UT_DEV_MODE — a typo never
	// changes what a production till sends.
	CSPReportOnly bool
	// LANDiscovery is UT_LAN_DISCOVERY (ut-docs#3814): when off, the till
	// neither advertises over mDNS nor browses it (join/primary watch, manual
	// and printer search). Default on; an unparseable value is on too — a
	// typo never turns discovery off on a production till. The e2e/docs-shots
	// harness sets it to 0 so throwaway tills stay invisible to real ones.
	LANDiscovery bool
	// UIAllowCIDRs is UT_UI_ALLOW_CIDRS (ADR-0157, ut-docs#4261): extra
	// networks, comma-separated CIDRs or IPs, whose browsers may open the
	// till UI. By default only the till's own machine can; the LAN reaches
	// only the till-to-till sync surface. For a Docker host bridge or a dev
	// laptop. Parsed by internal/languard in pages.Init; an invalid entry
	// drops the whole list (stricter, never wider).
	UIAllowCIDRs string
	// HostID is UT_HOST_ID: pin or turn off the host check of a copied data
	// folder (ut-docs#6907). "off" skips the check; any other value is used
	// as this till's host id instead of the machine's (Docker, volatile /etc).
	HostID string
	// NeverRegister is UT_NEVER_REGISTER (ADR-0200, ut-docs#6559): a till that
	// must never register itself in the cloud or send change events. Every CI,
	// e2e, docs-shots and device-test harness sets it so throwaway tills do not
	// inflate the fleet count (scripts/ci/guard-never-register.sh). Read here
	// once; fails safe: any set value except an explicit false/0 means "never".
	NeverRegister bool
	// E2EAutoRegister is UT_E2E_AUTO_REGISTER (ADR-0200): a TEST-ONLY seam for
	// the e2e tills that must really register against their in-process fake
	// cloud. True only when the flag is truthy AND the marketplace endpoint is
	// a loopback address; internal/enroll additionally honours it only on a
	// source (non-release) build, and it waives only the dev-build and
	// never-register guards, never demo/stopped/notice/country. See
	// e2e/run-till-diagnostics.sh, the only launcher that sets it.
	E2EAutoRegister bool
	// DETSEProviderChoice is DE_TSE_PROVIDER_CHOICE_ENABLED (default true; false/0/no/off turns it off): the
	// second of the three switches (build tag, this flag, the shop's
	// fiscal.signing_provider.de) that must all be on before a hardware TSE is
	// touched (ADR-0226 Decision 10, ADR-0229 Decision 2).
	DETSEProviderChoice bool
	// UnsignedSalesSend is UNSIGNED_SALES_SEND_ENABLED (default false): the whole
	// "send the unsigned-sales list to a destination" feature (settings, Send now,
	// background worker). The export itself does not depend on it. Turn it on only
	// after the recipient and format are confirmed in writing.
	UnsignedSalesSend bool
	// add more fields as needed (DB, SB, etc.)
}

func Init() (*Config, error) {
	// Resolve the stable data directory FIRST so every data path (DB, backups,
	// plugins, caches) hangs off it. Defaults to a per-user OS location so data
	// survives version upgrades; override with UT_DATA_DIR (the .deb uses
	// /opt/unitill/data). paths.Init makes it available to the plugin subsystem.
	dataDir := getenv("UT_DATA_DIR", paths.Default())
	paths.Init(dataDir)

	devMode, _ := strconv.ParseBool(getenv("UT_DEV_MODE", "false"))
	// Unlike the other flags, an unparseable UT_DEMO is a refusal to start
	// rather than a silent "false" (ADR-0113 §1.2: demo mode never guesses).
	demo, err := strconv.ParseBool(getenv("UT_DEMO", "false"))
	if err != nil {
		return nil, fmt.Errorf("UT_DEMO=%q is not a boolean: %w", os.Getenv("UT_DEMO"), err)
	}
	cspReportOnly, _ := strconv.ParseBool(getenv("UT_CSP_REPORT_ONLY", "false"))
	lanDiscovery, err := strconv.ParseBool(getenv("UT_LAN_DISCOVERY", "true"))
	if err != nil {
		lanDiscovery = true
	}
	neverRegister := false
	if v := strings.TrimSpace(os.Getenv("UT_NEVER_REGISTER")); v != "" {
		b, perr := strconv.ParseBool(v)
		neverRegister = perr != nil || b // unparseable: fail safe
	}
	endpointURL := getenv("UT_MARKETPLACE_ENDPOINT_URL", "http://127.0.0.1:8081/api")
	e2eAuto := false
	if b, perr := strconv.ParseBool(strings.TrimSpace(os.Getenv("UT_E2E_AUTO_REGISTER"))); perr == nil && b {
		e2eAuto = isLoopbackURL(endpointURL)
	}
	healthCheckTimeout, _ := strconv.Atoi(getenv("UT_MARKETPLACE_HEALTH_CHECK_TIMEOUT_SEC", "5"))
	fallbackTimeout, _ := strconv.Atoi(getenv("UT_MARKETPLACE_FALLBACK_TIMEOUT_SEC", "30"))

	// Default ON (owner 2026-12-11: a tablet cannot set env). Only an explicit
	// off value (false, 0, no, off) turns it off.
	deChoice := true
	switch strings.ToLower(strings.TrimSpace(os.Getenv("DE_TSE_PROVIDER_CHOICE_ENABLED"))) {
	case "0", "f", "false", "n", "no", "off":
		deChoice = false
	}

	unsignedSend, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("UNSIGNED_SALES_SEND_ENABLED")))

	cfg := &Config{
		DETSEProviderChoice: deChoice,
		UnsignedSalesSend:   unsignedSend,
		StoreName:           getenv("UT_STORE_NAME", DefaultStoreName),
		ListenAddr:          getenv("UT_LISTEN_ADDR", ":8080"),
		// Env:        getenv("UT_ENV", "local"),
		DataDir:         dataDir,
		DBPath:          getenv("UT_DB_PATH", filepath.Join(dataDir, "unitill-pos.db")),
		LogLevel:        getenv("UT_LOG_LEVEL", "info"),
		Theme:           getenv("UT_THEME", "monarch"),
		DevMode:         devMode,
		Demo:            demo,
		DemoToken:       os.Getenv("UT_DEMO_TOKEN"),
		AuthDisabled:    auth.Disabled(os.Getenv("UT_AUTH")),
		CSPReportOnly:   cspReportOnly,
		LANDiscovery:    lanDiscovery,
		UIAllowCIDRs:    os.Getenv("UT_UI_ALLOW_CIDRS"),
		HostID:          strings.TrimSpace(os.Getenv("UT_HOST_ID")),
		NeverRegister:   neverRegister,
		E2EAutoRegister: e2eAuto,
		Marketplace: MarketplaceConfig{
			EndpointURL:           endpointURL,
			StoreID:               getenv("UT_MARKETPLACE_STORE_ID", getenv("UT_STORE_NAME", DefaultStoreName)),
			DeviceID:              getenv("UT_MARKETPLACE_DEVICE_ID", ""),
			PublicKey:             getenv("UT_MARKETPLACE_PUBLIC_KEY", ""),
			UploadToken:           getenv("UT_MARKETPLACE_UPLOAD_TOKEN", ""),
			MerchantToken:         getenv("UT_MARKETPLACE_MERCHANT_TOKEN", ""),
			ClientID:              getenv("UT_MARKETPLACE_CLIENT_ID", ""),
			APIVersion:            getenv("UT_MARKETPLACE_API_VERSION", "1.0.0"),
			DevMode:               devMode,
			DevOverrideURL:        getenv("UT_MARKETPLACE_DEV_OVERRIDE_URL", ""),
			HealthCheckTimeoutSec: healthCheckTimeout,
			FallbackTimeoutSec:    fallbackTimeout,
			RequestTimeoutSec:     30,
		},
	}

	// ut-docs#5894: a UT_STORE_NAME the shop-name check refuses (hidden or
	// line-break characters) is ignored, like a placeholder: cfg.StoreName is
	// the fallback the kiosk and enrolment read while store.name is blank.
	// Blank/placeholder values keep the silent path; the value is not logged.
	if _, err := CheckStoreName(cfg.StoreName); err != nil && !errors.Is(err, ErrStoreNameRequired) {
		logging.L().Warnf("config: UT_STORE_NAME is not usable as a shop name (%v); ignoring it", err)
		cfg.StoreName = DefaultStoreName
	}

	// ADR-0158: a release binary carries the marketplace key; it is then
	// the only key, and UT_MARKETPLACE_PUBLIC_KEY is ignored.
	if compiled := buildinfo.MarketplacePublicKey; compiled != "" {
		if env := cfg.Marketplace.PublicKey; env != "" && !strings.EqualFold(env, compiled) {
			logging.L().Warnf("config: UT_MARKETPLACE_PUBLIC_KEY differs from the key compiled into this build; using the compiled key (ADR-0158)")
		}
		cfg.Marketplace.PublicKey = compiled
	}

	// UT_TAX_RATE is a percent string, fractional allowed ("8.1"); an
	// unreadable value falls back to 20 % (ut-docs#3259).
	taxRateBP, ok := taxrate.ParsePercent(getenv("UT_TAX_RATE", "20"))
	if !ok {
		taxRateBP = 2000
	}
	tax_inclusive, _ := strconv.ParseBool(getenv("UT_TAX_INCLUSIVE", "true"))

	locales := Locales{
		Currency:        getenv("UT_CURRENCY", "GBP"),
		CurrencyDisplay: "auto",
		Locale:          getenv("UT_DEFAULT_LOCALE", "en-US"),
		TaxRateBP:       taxRateBP,
		TaxInclusive:    tax_inclusive,
	}
	cfg.Locales = locales
	cfg.DefaultLocale = getenv("UT_MARKETPLACE_LOCALE", "en-US") // BCP 47 format for marketplace
	// Snapshot locales.Locale into its own immutable field (ut-docs#1892) —
	// see CompiledDefaultLocale's own doc comment on the struct for why this
	// can't just be cfg.Locales.Locale read later.
	cfg.CompiledDefaultLocale = locales.Locale
	// if you need validation, do it here and return an error
	return cfg, nil
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// isLoopbackURL reports whether raw is an http(s) URL whose host is exactly a
// loopback name or address (never a lookalike or a LAN host).
func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
