// Package addresslookup is the till's side of "Find address" on Settings >
// Shop details: given a country and a postcode it returns a list of
// addresses in or next to that postcode for the manager to pick from. The
// till's server makes the calls, never the browser.
//
// Rules (security first, offline-first):
//   - Only the country code and what the person typed (postcode or address text) leave the till: no shop name,
//     contact, position or credential. Nothing is stored or logged.
//   - https only, TLS verified (the default transport); redirects refused;
//     a connection to a private, loopback or link-local address is refused
//     at dial time (a poisoned DNS answer cannot aim the call at the shop's
//     own network); per-request timeout; answers capped at 256 KiB; at most
//     one request per second to each service and a short in-memory cache,
//     as their usage policies ask; a User-Agent that names the product.
//   - The lookup is an aid. Every failure is an error the caller turns into
//     "type the address yourself"; nothing here blocks a sale or a save.
//
// Provider (OpenStreetMap data, free, no key; fixed hosts, no user-supplied
// host): the Nominatim search turns the postcode into a position and the
// postcode's canonical spelling ("n32sg" -> "N3 2SG", as the country writes
// it, so there is no per-country formatting table here); the Photon reverse
// search returns the mapped addresses around that position, street and house
// number where OpenStreetMap has them. Coverage is whatever volunteers have
// mapped: it is not a complete address file. A licensed per-postcode address
// list is a paid product and is not used here; Provider is the seam a paid
// implementation (behind the cloud, which holds its key) would plug into.
// The position is used for that one request and never kept.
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
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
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
	// ErrBusy: the cloud says this till asks too often; retry in a minute.
	ErrBusy = errors.New("addresslookup: lookup rate limited")
)

const (
	maxBody    = 256 << 10
	reqTimeout = 8 * time.Second
	maxRows    = 40
	cacheTTL   = 10 * time.Minute
	cacheMax   = 64
	minGap     = 1100 * time.Millisecond
	userAgent  = "UniversalTill-POS (address lookup; https://universaltill.com)"
)

// Address is one row of the list. Street and Number may be empty (a town-only
// answer); Postcode is the canonical spelling.
type Address struct {
	// Line is a ready display line from a search source ("92 St. Faiths Lane,
	// Norwich NR1 1NE"); empty for rows built from the parts.
	Line string `json:"line,omitempty"`
	// The standard address (ut-docs standard-address contract): line1..line4,
	// region, country. Street and Number stay for sorting and older callers;
	// FillStandard keeps the two views consistent.
	Line1    string `json:"line1"`
	Line2    string `json:"line2,omitempty"`
	Line3    string `json:"line3,omitempty"`
	Line4    string `json:"line4,omitempty"`
	Region   string `json:"region,omitempty"`
	Country  string `json:"country,omitempty"`
	Street   string `json:"street"`
	Number   string `json:"number"`
	City     string `json:"city"`
	Postcode string `json:"postcode"`
}

// Result is what a lookup returns. Exact is true when every row carries the
// searched postcode; false means the rows are the nearest mapped addresses.
type Result struct {
	Postcode  string    `json:"postcode"`
	Exact     bool      `json:"exact"`
	Addresses []Address `json:"addresses"`
	// Attribution and Source come ready from the cloud's source (show the
	// attribution under the list, unaltered); empty for OpenStreetMap rows.
	Attribution string `json:"attribution,omitempty"`
	Source      string `json:"source,omitempty"`
	// Fallback is true when only the free OpenStreetMap lookup answered (the
	// cloud had no address service for this country or was not reachable): the
	// list can then be shorter than the licensed one, and the page says so.
	Fallback bool `json:"fallback,omitempty"`
	// StreetOnly: no row carries a house number (France lists streets, the
	// free map may know only the street): the page shows a House number / flat
	// box so a cashier can finish the address. NumberAfter is set by a source
	// that knows the country writes the number after the street ("Hauptstrasse
	// 12"); the default is the number first, as the till always wrote it.
	StreetOnly bool `json:"street_only,omitempty"`
	// Searched: the answer to a one-box search (rows keep the source's order).
	Searched    bool `json:"searched,omitempty"`
	NumberAfter bool `json:"number_after,omitempty"`
}

// Provider is the seam for any address source (free or licensed).
type Provider interface {
	Lookup(ctx context.Context, country, postcode string) (Result, error)
}

var postcodeRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 -]{1,14}[A-Za-z0-9]$`)

// Client is the OpenStreetMap provider. Use New.
type Client struct {
	http                      *http.Client
	nominatimBase, photonBase string
	insecureTest              bool
	gap                       time.Duration

	searchSlot chan struct{} // one free-text search in flight at a time

	mu    sync.Mutex
	last  map[string]time.Time
	cache map[string]cached
}

type cached struct {
	at  time.Time
	res Result
}

// New returns the production client.
func New() *Client {
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 4 * time.Second, Control: refusePrivate}).DialContext, // netaccess:allow Control hook must refuse private IPs; the client is built by netaccess.NewClientWithTransport below, which denies in demo
		TLSHandshakeTimeout: 4 * time.Second,
		MaxIdleConns:        2,
		IdleConnTimeout:     30 * time.Second,
	}
	c := netaccess.NewClientWithTransport(reqTimeout, tr)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return newClient(c, "https://nominatim.openstreetmap.org", "https://photon.komoot.io", minGap)
}

func newClient(h *http.Client, nominatim, photon string, gap time.Duration) *Client {
	return &Client{http: h, nominatimBase: nominatim, photonBase: photon, gap: gap,
		last: map[string]time.Time{}, cache: map[string]cached{}, searchSlot: make(chan struct{}, 1)}
}

// refusePrivate is the dialer's Control hook: it runs on the resolved IP.
func refusePrivate(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil || !publicIP(net.ParseIP(host)) {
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

// Normalize is the offline tidy-up of a typed postcode: trim, collapse inner
// whitespace to one space, upper-case. The canonical spelling (where the
// space goes) comes from the service's answer.
func Normalize(pc string) string {
	return strings.ToUpper(strings.Join(strings.Fields(pc), " "))
}

// compact removes spaces and hyphens, for comparing postcodes.
func compact(pc string) string {
	return strings.ToUpper(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '-' {
			return -1
		}
		return r
	}, pc))
}

// Lookup returns the address list for postcode in country.
func (c *Client) Lookup(ctx context.Context, country, postcode string) (Result, error) {
	country = strings.ToUpper(strings.TrimSpace(country))
	postcode = Normalize(postcode)
	if !postcodeRE.MatchString(postcode) {
		return Result{}, ErrInvalid
	}
	if !countries.Known(country) {
		return Result{}, ErrUnsupported
	}
	key := country + "|" + compact(postcode)
	if r, ok := c.fromCache(key); ok {
		return r, nil
	}
	// Spelling first as typed with the space removed ("n32sg"), then as typed.
	var place *nominatimPlace
	var err error
	for _, q := range uniq(compact(postcode), postcode) {
		place, err = c.nominatim(ctx, country, q)
		if err == nil || !errors.Is(err, ErrNotFound) {
			break
		}
	}
	if err != nil {
		return Result{}, err
	}
	res := Result{Postcode: place.postcode, Exact: true}
	rows, nearby := c.photon(ctx, place)
	for _, r := range rows {
		res.Addresses = append(res.Addresses, r)
	}
	if len(res.Addresses) == 0 {
		res.Exact = false
		res.Addresses = nearby
	}
	if len(res.Addresses) == 0 && place.city != "" {
		res.Addresses = []Address{{City: place.city, Postcode: place.postcode}}
		res.Exact = true
	}
	for i := range res.Addresses {
		if res.Addresses[i].City == "" {
			res.Addresses[i].City = place.city
		}
	}
	if len(res.Addresses) == 0 {
		return Result{}, ErrNotFound
	}
	c.toCache(key, res)
	return res, nil
}

func uniq(a, b string) []string {
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}

func (c *Client) fromCache(key string) (Result, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.cache[key]
	if !ok || time.Since(e.at) > cacheTTL {
		return Result{}, false
	}
	return e.res, true
}

func (c *Client) toCache(key string, r Result) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cache) >= cacheMax {
		c.cache = map[string]cached{}
	}
	c.cache[key] = cached{time.Now(), r}
}

// wait enforces the per-host spacing (one request per second).
func (c *Client) wait(ctx context.Context, host string) error {
	if c.gap <= 0 {
		return nil
	}
	c.mu.Lock()
	next := c.last[host].Add(c.gap)
	now := time.Now()
	if next.Before(now) {
		next = now
	}
	c.last[host] = next
	c.mu.Unlock()
	if d := time.Until(next); d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return ErrUnavailable
		}
	}
	return nil
}

type nominatimPlace struct {
	lat, lon, postcode, city string
}

func (c *Client) nominatim(ctx context.Context, country, pc string) (*nominatimPlace, error) {
	q := url.Values{"postalcode": {pc}, "country": {strings.ToLower(country)}, "format": {"jsonv2"}, "addressdetails": {"1"}, "limit": {"1"}}
	body, status, err := c.get(ctx, c.nominatimBase+"/search?"+q.Encode())
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, ErrUnavailable
	}
	var v []struct {
		Lat     string            `json:"lat"`
		Lon     string            `json:"lon"`
		Address map[string]string `json:"address"`
	}
	if json.Unmarshal(body, &v) != nil {
		return nil, ErrUnavailable
	}
	if len(v) == 0 {
		return nil, ErrNotFound
	}
	a := v[0].Address
	p := &nominatimPlace{lat: v[0].Lat, lon: v[0].Lon, postcode: clean(a["postcode"], 20), city: placeName(a)}
	if p.postcode == "" {
		p.postcode = Normalize(pc)
	}
	if _, e1 := strconv.ParseFloat(p.lat, 64); e1 != nil {
		return nil, ErrUnavailable
	}
	if _, e2 := strconv.ParseFloat(p.lon, 64); e2 != nil {
		return nil, ErrUnavailable
	}
	return p, nil
}

// placeName is the town or city of an address, the most local named place.
func placeName(a map[string]string) string {
	for _, k := range []string{"city", "town", "village", "municipality", "suburb", "city_district", "county"} {
		if v := clean(a[k], 80); v != "" {
			return v
		}
	}
	return ""
}

// photon returns (rows carrying the postcode, nearby rows when none do).
func (c *Client) photon(ctx context.Context, p *nominatimPlace) (exact, nearby []Address) {
	q := url.Values{"lat": {p.lat}, "lon": {p.lon}, "radius": {"0.25"}, "limit": {"50"}, "lang": {"en"}}
	body, status, err := c.get(ctx, c.photonBase+"/reverse?"+q.Encode())
	if err != nil || status != http.StatusOK {
		return nil, nil // the town-only answer still stands
	}
	var v struct {
		Features []struct {
			Properties struct {
				Key         string `json:"osm_key"`
				Type        string `json:"type"`
				Name        string `json:"name"`
				Street      string `json:"street"`
				HouseNumber string `json:"housenumber"`
				City        string `json:"city"`
				District    string `json:"district"`
				Postcode    string `json:"postcode"`
			} `json:"properties"`
		} `json:"features"`
	}
	if json.Unmarshal(body, &v) != nil {
		return nil, nil
	}
	want := compact(p.postcode)
	seen := map[string]bool{}
	streetSeen := map[string]bool{}
	for _, f := range v.Features {
		pr := f.Properties
		street, num := clean(pr.Street, 120), clean(pr.HouseNumber, 40)
		if street == "" && pr.Key == "highway" {
			street = clean(pr.Name, 120)
		}
		if street == "" {
			continue
		}
		city := clean(pr.City, 80)
		if city == "" {
			city = clean(pr.District, 80)
		}
		a := Address{Street: street, Number: num, City: city, Postcode: clean(pr.Postcode, 20)}
		if compact(a.Postcode) == want {
			a.Postcode = p.postcode
			k := a.Street + "\x00" + a.Number
			if !seen[k] {
				seen[k] = true
				exact = append(exact, a)
			}
		} else if num == "" && !streetSeen[street] && len(nearby) < 10 {
			streetSeen[street] = true
			a.Postcode = p.postcode
			nearby = append(nearby, a)
		}
	}
	sort.SliceStable(exact, func(i, j int) bool {
		if exact[i].Street != exact[j].Street {
			return exact[i].Street < exact[j].Street
		}
		return numKey(exact[i].Number) < numKey(exact[j].Number)
	})
	if len(exact) > maxRows {
		exact = exact[:maxRows]
	}
	return exact, nearby
}

// numKey orders house numbers naturally: 2, 10, 10a, 132b.
func numKey(n string) string {
	i := 0
	for i < len(n) && n[i] >= '0' && n[i] <= '9' {
		i++
	}
	return strings.Repeat("0", max(0, 8-i)) + n
}

func (c *Client) get(ctx context.Context, u string) ([]byte, int, error) {
	pu, err := url.Parse(u)
	if err != nil || (pu.Scheme != "https" && !c.insecureTest) || pu.Host == "" || pu.User != nil {
		return nil, 0, ErrUnavailable
	}
	if err := c.wait(ctx, pu.Host); err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, reqTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, ErrUnavailable
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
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

// clean trims s, drops control and bidi/invisible characters and cuts to max
// runes; invalid UTF-8 gives "".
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

// FillStandard makes the standard fields and the street/number view agree:
// line1 is built from number and street (number first unless numberAfter)
// when the source gave none, and a source that gave only line1 gets a street
// and number split off it (a leading digit run is the number). country is the
// searched country when a row carries none.
func (a *Address) FillStandard(numberAfter bool, country string) {
	if a.Line1 == "" {
		parts := []string{strings.TrimSpace(a.Number), strings.TrimSpace(a.Street)}
		if numberAfter {
			parts[0], parts[1] = parts[1], parts[0]
		}
		a.Line1 = strings.TrimSpace(strings.Join(parts, " "))
	}
	if a.Street == "" && a.Number == "" && a.Line1 != "" {
		i := 0
		for i < len(a.Line1) && a.Line1[i] >= '0' && a.Line1[i] <= '9' {
			i++
		}
		for i < len(a.Line1) && ((a.Line1[i] >= 'A' && a.Line1[i] <= 'Z' && (i+1 == len(a.Line1) || a.Line1[i+1] == ' ')) || (a.Line1[i] >= 'a' && a.Line1[i] <= 'z' && (i+1 == len(a.Line1) || a.Line1[i+1] == ' '))) {
			i++
		}
		if i > 0 && i < len(a.Line1) {
			a.Number, a.Street = strings.TrimSpace(a.Line1[:i]), strings.TrimSpace(a.Line1[i:])
		} else {
			a.Street = a.Line1
		}
	}
	if a.Country == "" {
		a.Country = strings.ToUpper(strings.TrimSpace(country))
	}
}

// Photon free-text search (type-ahead). photon.komoot.io allows type-ahead;
// Nominatim does not, so a postcode-shaped text still goes to Lookup. Bounded:
// one request in flight (a second returns ErrBusy), the per-host spacing, a
// 4 second timeout, 5 results, and no retry.
const (
	searchTimeout = 4 * time.Second
	searchLimit   = 5
)

// Search answers the one-box search from the free map service.
func (c *Client) Search(ctx context.Context, country, q string) (Result, error) {
	q = strings.TrimSpace(q)
	if n := len([]rune(q)); n < MinSearchRunes || n > maxSearchRunes {
		return Result{}, ErrInvalid
	}
	if looksLikePostcode(Normalize(q)) {
		return c.Lookup(ctx, country, Normalize(q))
	}
	select {
	case c.searchSlot <- struct{}{}:
		defer func() { <-c.searchSlot }()
	default:
		return Result{}, ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	cc := strings.ToUpper(strings.TrimSpace(country))
	v := url.Values{"q": {q}, "limit": {"10"}, "lang": {"en"}, "layer": {"house", "street"}}
	body, status, err := c.get(ctx, c.photonBase+"/api?"+v.Encode())
	if err != nil {
		return Result{}, ErrUnavailable
	}
	if status != http.StatusOK {
		return Result{}, ErrUnavailable
	}
	var out struct {
		Features []struct {
			Properties struct {
				Name        string `json:"name"`
				Street      string `json:"street"`
				HouseNumber string `json:"housenumber"`
				City        string `json:"city"`
				District    string `json:"district"`
				County      string `json:"county"`
				State       string `json:"state"`
				Postcode    string `json:"postcode"`
				CountryCode string `json:"countrycode"`
			} `json:"properties"`
		} `json:"features"`
	}
	if json.Unmarshal(body, &out) != nil {
		return Result{}, ErrUnavailable
	}
	res := Result{Searched: true, Attribution: "Address data: OpenStreetMap contributors (Photon)", Fallback: true}
	seen := map[string]bool{}
	for _, f := range out.Features {
		pr := f.Properties
		if cc != "" && pr.CountryCode != "" && !strings.EqualFold(pr.CountryCode, cc) {
			continue
		}
		street, num := clean(pr.Street, 120), clean(pr.HouseNumber, 40)
		if street == "" {
			street = clean(pr.Name, 120) // a street result carries its name
		}
		if street == "" {
			continue
		}
		city := clean(pr.City, 80)
		if city == "" {
			city = clean(pr.District, 80)
		}
		region := clean(pr.State, 80)
		if region == "" {
			region = clean(pr.County, 80)
		}
		a := Address{Street: street, Number: num, City: city, Region: region, Postcode: clean(pr.Postcode, 20), Country: strings.ToUpper(pr.CountryCode)}
		a.FillStandard(false, cc)
		a.Line = strings.Join(nonEmpty(a.Line1, a.City, a.Postcode), ", ")
		k := a.Line
		if seen[k] {
			continue
		}
		seen[k] = true
		res.Addresses = append(res.Addresses, a)
		if len(res.Addresses) == searchLimit {
			break
		}
	}
	if len(res.Addresses) == 0 {
		return Result{}, ErrNotFound
	}
	return res, nil
}

func nonEmpty(v ...string) []string {
	var o []string
	for _, s := range v {
		if s != "" {
			o = append(o, s)
		}
	}
	return o
}
