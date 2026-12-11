// Package addresslookup is the till's side of "Find address" on Settings >
// Shop details: given a country and a postcode it asks a free, keyless
// public service which town or city that postcode belongs to. The till's
// server makes the call, never the browser.
//
// Rules (security first, offline-first):
//   - Only the country code and the postcode leave the till: no shop name,
//     contact, position or credential. Nothing is stored or logged.
//   - https only, with TLS verified (the default transport); a redirect is
//     refused; a connection to a private, loopback or link-local address is
//     refused at dial time (so a poisoned DNS answer cannot aim the call at
//     the shop's own network); 6 s timeout; the answer is capped at 32 KiB.
//   - The lookup is an aid. Every failure is an error the caller turns into
//     "type the address yourself"; nothing here blocks a sale or a save.
//
// Provider (fixed, no user-supplied host): zippopotam.us, which answers by
// country code and postcode for most countries. There is no country-specific
// code here (core neutrality): when a full postcode is not found, the lookup
// retries once with its first block (what the old "outward code" or
// "sector" rule gives), which is how the service stores several formats.
// The service returns place names, not streets or house numbers: a true
// house-level list needs a paid API, which this package deliberately does
// not use.
package addresslookup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/countries"
	"github.com/universaltill/universal-till/internal/netaccess"
)

// Errors the caller maps to a message.
var (
	ErrInvalid     = errors.New("addresslookup: not a postcode")
	ErrUnsupported = errors.New("addresslookup: no lookup for this country")
	ErrNotFound    = errors.New("addresslookup: postcode not found")
	ErrUnavailable = errors.New("addresslookup: lookup unavailable")
)

const (
	maxBody  = 32 << 10
	timeout  = 6 * time.Second
	maxPlace = 8 // candidates returned
)

// Candidate is one town or city the postcode belongs to.
type Candidate struct {
	City   string `json:"city"`
	Region string `json:"region,omitempty"`
}

var postcodeRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 -]{1,14}[A-Za-z0-9]$`)

// Client looks postcodes up. The zero value is not usable: use New.
type Client struct {
	http *http.Client
	// base URLs, https only (tests override them with a fake server).
	zipBase      string
	insecureTest bool
}

// New returns the production client.
func New() *Client {
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 4 * time.Second, Control: refusePrivate}).DialContext,
		TLSHandshakeTimeout: 4 * time.Second,
		MaxIdleConns:        2,
		IdleConnTimeout:     30 * time.Second,
	}
	c := netaccess.NewClientWithTransport(timeout, tr)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{http: c, zipBase: "https://api.zippopotam.us"}
}

// refusePrivate is the dialer's Control hook: it runs on the resolved IP.
func refusePrivate(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrUnavailable
	}
	if !publicIP(net.ParseIP(host)) {
		return ErrUnavailable
	}
	return nil
}

// publicIP is true only for a globally routable unicast address.
func publicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() &&
		!ip.IsLinkLocalMulticast() && !ip.IsUnspecified() && !ip.IsMulticast()
}

// Lookup returns the towns for postcode in country.
func (c *Client) Lookup(ctx context.Context, country, postcode string) ([]Candidate, error) {
	country = strings.ToUpper(strings.TrimSpace(country))
	postcode = strings.TrimSpace(postcode)
	if !postcodeRE.MatchString(postcode) {
		return nil, ErrInvalid
	}
	if !countries.Known(country) {
		return nil, ErrUnsupported
	}
	out, err := c.zip(ctx, country, postcode)
	if errors.Is(err, ErrNotFound) {
		// "M1 1AE" -> "M1": the service keeps some countries by first block.
		if f := strings.Fields(postcode); len(f) > 1 {
			out, err = c.zip(ctx, country, f[0])
		}
	}
	return out, err
}

func (c *Client) zip(ctx context.Context, country, postcode string) ([]Candidate, error) {
	u := c.zipBase + "/" + strings.ToLower(country) + "/" + url.PathEscape(strings.ToUpper(postcode))
	body, status, err := c.get(ctx, u)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if status != http.StatusOK {
		return nil, ErrUnavailable
	}
	out, err := parseZip(body)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, nil
}

func (c *Client) get(ctx context.Context, u string) ([]byte, int, error) {
	pu, err := url.Parse(u)
	if err != nil || (pu.Scheme != "https" && !c.insecureTest) || pu.Host == "" || pu.User != nil {
		return nil, 0, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, ErrUnavailable
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "UniversalTill")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, ErrUnavailable // a transport error's text carries the URL (the postcode)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, 0, ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return nil, 0, ErrUnavailable
	}
	return raw, resp.StatusCode, nil
}

func parseZip(b []byte) ([]Candidate, error) {
	var v struct {
		Places []struct {
			Name  string `json:"place name"`
			State string `json:"state"`
		} `json:"places"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, ErrUnavailable
	}
	var out []Candidate
	seen := map[string]bool{}
	for _, p := range v.Places {
		n := clean(p.Name, 80)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, Candidate{City: n, Region: clean(p.State, 80)})
		if len(out) == maxPlace {
			break
		}
	}
	return out, nil
}

// clean trims s, drops control characters and cuts to max runes; invalid
// UTF-8 gives "".
func clean(s string, max int) string {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) {
		return ""
	}
	r := make([]rune, 0, len(s))
	for _, x := range s {
		if x < 0x20 || x == 0x7f || (x >= 0x200b && x <= 0x200f) || (x >= 0x202a && x <= 0x202e) || (x >= 0x2066 && x <= 0x2069) {
			continue
		}
		r = append(r, x)
	}
	if len(r) > max {
		r = r[:max]
	}
	return strings.TrimSpace(string(r))
}
