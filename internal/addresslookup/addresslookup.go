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
// Providers (fixed, no user-supplied host): postcodes.io for GB (full
// postcodes, Office for National Statistics data) and zippopotam.us for the
// countries it covers. Neither returns street names or house numbers: a true
// house-level list needs a paid API, which this package deliberately does not
// use.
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
	gbBase, zipBase string
	insecureTest    bool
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
	return &Client{http: c, gbBase: "https://api.postcodes.io", zipBase: "https://api.zippopotam.us"}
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

// Supported reports whether a lookup exists for the country code. The UI
// uses it to show "Find address" only where it can work.
func Supported(country string) bool {
	c := strings.ToUpper(strings.TrimSpace(country))
	return countries.Known(c) && zipCountries[c]
}

// zipCountries are the countries zippopotam.us serves by postcode (GB is
// served by postcodes.io instead and is listed here for Supported).
var zipCountries = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range strings.Fields("GB AD AR AS AT AU AX BD BE BG BM BR BY CA CH CO CR CZ DE DK DO DZ ES FI FM FO FR GF GG GL GP GT GU HR HU IE IM IN IS IT JE JP LI LK LT LU LV MC MD MH MK MP MQ MT MX MY NC NL NO NZ PH PK PL PM PR PT PW RE RO RU SE SG SI SJ SK SM TH TR UA US UY VA VI WF YT ZA") {
		m[c] = true
	}
	return m
}()

// Lookup returns the towns for postcode in country.
func (c *Client) Lookup(ctx context.Context, country, postcode string) ([]Candidate, error) {
	country = strings.ToUpper(strings.TrimSpace(country))
	postcode = strings.TrimSpace(postcode)
	if !postcodeRE.MatchString(postcode) {
		return nil, ErrInvalid
	}
	if !Supported(country) {
		return nil, ErrUnsupported
	}
	var u string
	if country == "GB" {
		u = c.gbBase + "/postcodes/" + url.PathEscape(strings.ReplaceAll(postcode, " ", ""))
	} else {
		u = c.zipBase + "/" + strings.ToLower(country) + "/" + url.PathEscape(zipPostcode(country, postcode))
	}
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
	var out []Candidate
	if country == "GB" {
		out, err = parseGB(body)
	} else {
		out, err = parseZip(body)
	}
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, nil
}

// zipPostcode: zippopotam.us takes the first block for countries whose
// codes it stores that way (GB outward code, CA forward sortation area,
// IE routing key, NL digits).
func zipPostcode(country, pc string) string {
	pc = strings.ToUpper(strings.TrimSpace(pc))
	switch country {
	case "CA", "IE":
		f := strings.Fields(pc)
		if len(f) > 0 {
			return f[0]
		}
	case "NL":
		return pc[:min(4, len(pc))]
	}
	return pc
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

func parseGB(b []byte) ([]Candidate, error) {
	var v struct {
		Result *struct {
			District string `json:"admin_district"`
			Region   string `json:"region"`
			Country  string `json:"country"`
		} `json:"result"`
	}
	if err := json.Unmarshal(b, &v); err != nil || v.Result == nil {
		return nil, ErrUnavailable
	}
	city := clean(v.Result.District, 80)
	if city == "" {
		return nil, ErrNotFound
	}
	return []Candidate{{City: city, Region: clean(v.Result.Region, 80)}}, nil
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
