package addresslookup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

// CloudClient asks ut-cloud's address-lookup route with this till's own device
// credential (POST <endpoint>/v1/stores/address-lookup, endpoint already ends
// in /api). The country and the typed postcode or address text leave the till (the store id and
// the credential identify the till, the credential travels in a header). The
// postcode is in the POST body, never a URL; it is never logged or put in an
// error, and neither is the token.
type CloudClient struct {
	HTTP                     *http.Client
	Endpoint, StoreID, Token string
}

// ErrFallback means the cloud has no answer for this lookup (offline, no
// source for the country, switched off, daily cap, upstream down, bad
// credential): the caller asks OpenStreetMap instead.
var ErrFallback = errors.New("addresslookup: cloud has no answer, use OpenStreetMap")

const (
	cloudMaxRows = 20000 // effectively uncapped; a hard bound only against a runaway answer
	cloudMaxBody = 4 << 20
)

// Lookup returns the cloud's rows for a postcode. ErrInvalid and ErrNotFound
// are the cloud's real answers (no fallback); a rate limit is ErrBusy.
func (c *CloudClient) Lookup(ctx context.Context, country, postcode string) (Result, error) {
	return c.post(ctx, map[string]string{"country": country, "postcode": postcode})
}

// Search is the one-box mode: free text (an address or a postcode, at least
// three characters) answered with ready lines to pick from (the cloud route's
// mode "search"). Same errors as Lookup.
func (c *CloudClient) Search(ctx context.Context, country, q string) (Result, error) {
	q = strings.TrimSpace(q)
	if utf8.RuneCountInString(q) < MinSearchRunes || utf8.RuneCountInString(q) > maxSearchRunes {
		return Result{}, ErrInvalid
	}
	return c.post(ctx, map[string]string{"mode": "search", "country": country, "q": q})
}

// Search limits: type-ahead starts at three characters.
const (
	MinSearchRunes = 3
	maxSearchRunes = 120
)

func (c *CloudClient) post(ctx context.Context, fields map[string]string) (Result, error) {
	if c == nil || c.HTTP == nil || strings.TrimSpace(c.Endpoint) == "" || c.StoreID == "" || c.Token == "" {
		return Result{}, ErrFallback
	}
	fields["store_id"] = c.StoreID
	body, err := json.Marshal(fields)
	if err != nil {
		return Result{}, ErrFallback
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.Endpoint, "/")+"/v1/stores/address-lookup", bytes.NewReader(body))
	if err != nil {
		return Result{}, ErrFallback
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		// A transport error's text carries the URL: ours carries nothing.
		return Result{}, ErrFallback
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, cloudMaxBody))
	var env struct {
		Data *struct {
			Rows []struct {
				Line     string `json:"line"`
				Line1    string `json:"line1"`
				Line2    string `json:"line2"`
				Line3    string `json:"line3"`
				Line4    string `json:"line4"`
				Region   string `json:"region"`
				Country  string `json:"country"`
				Street   string `json:"street"`
				Building string `json:"building"`
				Number   string `json:"number"` // search rows name the building "number"
				Town     string `json:"town"`
				City     string `json:"city"`
				Postcode string `json:"postcode"`
			} `json:"rows"`
			Attribution string `json:"attribution"`
			Source      string `json:"source"`
			NumberAfter bool   `json:"number_after"`
		} `json:"data"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	jsonErr := json.Unmarshal(raw, &env)
	switch {
	case resp.StatusCode == http.StatusOK:
		if jsonErr != nil || env.Data == nil || len(env.Data.Rows) == 0 {
			if fields["mode"] == "search" && jsonErr == nil && env.Data != nil {
				return Result{}, ErrNotFound // a search that matches nothing is an answer, not a failure
			}
			return Result{}, ErrFallback
		}
	case resp.StatusCode == http.StatusBadRequest && env.Error.Code == "invalid_request":
		return Result{}, ErrInvalid
	case resp.StatusCode == http.StatusNotFound && env.Error.Code == "postcode_not_found":
		return Result{}, ErrNotFound
	case resp.StatusCode == http.StatusTooManyRequests && env.Error.Code == "rate_limited":
		return Result{}, ErrBusy
	default:
		return Result{}, ErrFallback
	}
	res := Result{Exact: true, Attribution: cleanText(env.Data.Attribution, 300), Source: cleanText(env.Data.Source, 40), NumberAfter: env.Data.NumberAfter}
	for i, row := range env.Data.Rows {
		if i >= cloudMaxRows {
			break
		}
		num := row.Building
		if num == "" {
			num = row.Number
		}
		town := row.Town
		if town == "" {
			town = row.City
		}
		a := Address{Line1: cleanText(row.Line1, 200), Line2: cleanText(row.Line2, 200), Line3: cleanText(row.Line3, 200), Line4: cleanText(row.Line4, 200),
			Region: cleanText(row.Region, 80), Country: strings.ToUpper(cleanText(row.Country, 2)), Line: cleanText(row.Line, 200), Street: cleanText(row.Street, 120), Number: cleanText(num, 30), City: cleanText(town, 80), Postcode: cleanText(row.Postcode, 16)}
		if res.Postcode == "" {
			res.Postcode = a.Postcode
		}
		res.Addresses = append(res.Addresses, a)
	}
	return res, nil
}

func cleanText(s string, max int) string {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) || strings.ContainsAny(s, "\r\n\x00") {
		return ""
	}
	if r := []rune(s); len(r) > max {
		return strings.TrimSpace(string(r[:max]))
	}
	return s
}

// Chain asks the cloud first and falls back to OpenStreetMap only on
// ErrFallback; the cloud's own "not found", "invalid" and "busy" are final.
type Chain struct {
	Cloud *CloudClient
	OSM   Provider
}

func (c Chain) Lookup(ctx context.Context, country, postcode string) (Result, error) {
	res, err := c.Cloud.Lookup(ctx, country, postcode)
	if !errors.Is(err, ErrFallback) {
		return res, err
	}
	res, err = c.OSM.Lookup(ctx, country, postcode)
	res.Fallback = err == nil
	return res, err
}

// Searcher is a source that answers the one-box search.
type Searcher interface {
	Search(ctx context.Context, country, q string) (Result, error)
}

// Search asks the cloud first; when the cloud has no answer (offline, no
// credential, no source for the country) the free OpenStreetMap lookup answers
// only if the text is a postcode (the public OSM services forbid type-ahead on
// street text); anything else is "nothing found", which the page turns into
// the normal fill-it-in-yourself path.
func (c Chain) Search(ctx context.Context, country, q string) (Result, error) {
	res, err := c.Cloud.Search(ctx, country, q)
	// A cloud that cannot answer a search (offline, no credential, an older
	// cloud that does not know mode "search" and refuses it as invalid, rate
	// limited, or nothing found) hands over to the free map service: Photon
	// answers free text, Nominatim stays postcode-shaped only.
	if err == nil || !(errors.Is(err, ErrFallback) || errors.Is(err, ErrInvalid) || errors.Is(err, ErrBusy) || errors.Is(err, ErrNotFound)) {
		return res, err
	}
	return osmSearch(ctx, c.OSM, country, q)
}

// OSMSearch is the OpenStreetMap-only search (a till that may not use the
// cloud): same rule as the chain's fallback.
func OSMSearch(ctx context.Context, p Provider, country, q string) (Result, error) {
	return osmSearch(ctx, p, country, q)
}

func osmSearch(ctx context.Context, p Provider, country, q string) (Result, error) {
	if s, ok := p.(Searcher); ok {
		res, err := s.Search(ctx, country, q)
		if err == nil {
			res.Fallback = true
		}
		return res, err
	}
	pc := Normalize(q)
	if !looksLikePostcode(pc) {
		return Result{}, ErrNotFound
	}
	res, err := p.Lookup(ctx, country, pc)
	if err != nil {
		if errors.Is(err, ErrInvalid) {
			return Result{}, ErrNotFound
		}
		return Result{}, err
	}
	res.Fallback = true
	return res, nil
}

// looksLikePostcode: a postcode-shaped string has a digit and no more than two
// words ("N3 2SG", "75001", "1011 AB"); a street address has letters-only words.
func looksLikePostcode(s string) bool {
	if !postcodeRE.MatchString(s) {
		return false
	}
	digit := false
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digit = true
		}
	}
	return digit && len(strings.Fields(s)) <= 2
}
