// Package geolocate is the till's side of "Use my current location"
// (ut-docs#7722, ADR-0238 decision 6): it asks ut-cloud's reverse-geocoding
// route, with this till's own device credential, which address is at a
// position the browser just read.
//
// The position is used for exactly one request. It travels in the POST body
// (never a URL), is never stored, never logged and never put in an error;
// the answer carries address fields only. The till never talks to a
// geocoding provider itself.
package geolocate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/shopdetails"
)

// Errors: ErrNoAddress and ErrBusy are the cloud's own answers; everything
// else (offline, refused, off, malformed) is ErrUnavailable and falls back to
// typing the address.
var (
	ErrUnavailable = errors.New("geolocate: address lookup unavailable")
	ErrNoAddress   = errors.New("geolocate: no address at that position")
	ErrBusy        = errors.New("geolocate: address lookup rate limited")
)

const maxAnswerBody = 16 << 10

// Address is what the lookup fills into the shop details form.
type Address struct {
	Street   string
	Number   string
	Postcode string
	City     string
}

// Reverse asks <endpoint>/v1/stores/geo/reverse (endpoint already ends in
// /api). token is a secret and never reaches an error.
func Reverse(ctx context.Context, client *http.Client, endpoint, storeID, token string, lat, lon float64, lang string) (*Address, error) {
	if strings.TrimSpace(endpoint) == "" || storeID == "" || token == "" {
		return nil, ErrUnavailable
	}
	body, err := json.Marshal(struct {
		StoreID string  `json:"store_id"`
		Lat     float64 `json:"lat"`
		Lon     float64 `json:"lon"`
		Lang    string  `json:"lang,omitempty"`
	}{storeID, lat, lon, lang})
	if err != nil {
		return nil, ErrUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/v1/stores/geo/reverse", bytes.NewReader(body))
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		// A transport error's text carries the URL; ours carries nothing.
		return nil, ErrUnavailable
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBody))
	var env struct {
		Data *struct {
			Street      string `json:"street"`
			HouseNumber string `json:"house_number"`
			Postcode    string `json:"postcode"`
			City        string `json:"city"`
		} `json:"data"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	jsonErr := json.Unmarshal(raw, &env)
	if resp.StatusCode != http.StatusOK {
		switch {
		case resp.StatusCode == http.StatusNotFound && env.Error.Code == "no_address":
			return nil, ErrNoAddress
		case resp.StatusCode == http.StatusTooManyRequests:
			return nil, ErrBusy
		}
		return nil, ErrUnavailable
	}
	if jsonErr != nil || env.Data == nil {
		return nil, ErrUnavailable
	}
	return &Address{
		Street:   clean(env.Data.Street, shopdetails.MaxAddressRunes),
		Number:   clean(env.Data.HouseNumber, shopdetails.MaxAddressRunes),
		Postcode: clean(env.Data.Postcode, shopdetails.MaxAddressRunes),
		City:     clean(env.Data.City, 80),
	}, nil
}

// clean trims s and cuts it to max runes (valid UTF-8 only).
func clean(s string, max int) string {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) {
		return ""
	}
	if r := []rune(s); len(r) > max {
		return strings.TrimSpace(string(r[:max]))
	}
	return s
}
