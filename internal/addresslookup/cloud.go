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
// in /api). Only the country and the postcode leave the till (the store id and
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

// Lookup returns the cloud's rows. ErrInvalid and ErrNotFound are the cloud's
// real answers (no fallback); a rate limit is ErrBusy.
func (c *CloudClient) Lookup(ctx context.Context, country, postcode string) (Result, error) {
	if c == nil || c.HTTP == nil || strings.TrimSpace(c.Endpoint) == "" || c.StoreID == "" || c.Token == "" {
		return Result{}, ErrFallback
	}
	body, err := json.Marshal(struct {
		StoreID  string `json:"store_id"`
		Country  string `json:"country"`
		Postcode string `json:"postcode"`
	}{c.StoreID, country, postcode})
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
				Street   string `json:"street"`
				Building string `json:"building"`
				Town     string `json:"town"`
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
		a := Address{Street: cleanText(row.Street, 120), Number: cleanText(row.Building, 30), City: cleanText(row.Town, 80), Postcode: cleanText(row.Postcode, 16)}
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
