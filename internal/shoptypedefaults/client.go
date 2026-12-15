// Package shoptypedefaults keeps the till's shop-type defaults in step with the
// cloud (ADR-0254, ut-docs#8124): a background, ETag-conditional fetch of the
// defaults the admin edits, and, for a paid shop's main till, a batched upload
// of the setting history. It is never on the sale path, never an error chip,
// and a cloud that has the feature off ("not_enabled") changes nothing: the
// code-embedded templates and the cache stay as they are.
package shoptypedefaults

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Error is a failed request: Status 0 = transport error. The text never holds
// the URL or the token.
type Error struct {
	Status     int
	Code       string
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	return fmt.Sprintf("shoptypedefaults: status %d %s", e.Status, e.Code)
}

// Client talks to <Endpoint>/v1/stores/... with the till's own device credential.
type Client struct {
	HTTP                     *http.Client
	Endpoint, StoreID, Token string
}

// CloudType is one active shop type of the snapshot.
type CloudType struct {
	Key      string         `json:"key"`
	Defaults []CloudDefault `json:"defaults"`
}

// CloudDefault is one default row. Value stays raw: a string for seed and class
// rows, an object for layout rows.
type CloudDefault struct {
	Kind    string          `json:"kind"`
	Key     string          `json:"key"`
	Value   json.RawMessage `json:"value"`
	Version int             `json:"version"`
}

// Snapshot is the cloud's answer.
type Snapshot struct {
	Version string      `json:"version"`
	Types   []CloudType `json:"types"`
}

func (c *Client) ready() bool {
	return c != nil && c.HTTP != nil && strings.TrimSpace(c.Endpoint) != "" && c.StoreID != "" && c.Token != ""
}

func (c *Client) url(path string) string {
	return strings.TrimRight(c.Endpoint, "/") + "/v1/stores/" + path
}

func fail(resp *http.Response) *Error {
	e := &Error{Status: resp.StatusCode}
	if n, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && n > 0 {
		e.RetryAfter = time.Duration(n) * time.Second
	}
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	if json.Unmarshal(b, &env) == nil {
		e.Code = env.Error.Code
	}
	return e
}

// Fetch asks for the defaults. etag is the one stored last time; on 304 it
// returns notModified. A 404 not_enabled is an *Error the caller treats as "off".
func (c *Client) Fetch(ctx context.Context, etag string) (snap Snapshot, newETag string, notModified bool, err error) {
	if !c.ready() {
		return snap, "", false, &Error{Code: "not_connected"}
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("shop-type-defaults")+"?store_id="+url.QueryEscape(c.StoreID), nil)
	if err != nil {
		return snap, "", false, &Error{Code: "bad_request"}
	}
	r.Header.Set("Authorization", "Bearer "+c.Token)
	r.Header.Set("Accept", "application/json")
	if etag != "" {
		r.Header.Set("If-None-Match", etag)
	}
	resp, err := c.HTTP.Do(r)
	if err != nil {
		return snap, "", false, &Error{Code: "transport"}
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return snap, etag, true, nil
	case http.StatusOK:
	default:
		return snap, "", false, fail(resp)
	}
	var env struct {
		Data *Snapshot `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&env); err != nil || env.Data == nil {
		return snap, "", false, &Error{Status: resp.StatusCode, Code: "bad_response"}
	}
	return *env.Data, resp.Header.Get("ETag"), false, nil
}

// ChangeRow is one history row on the wire.
type ChangeRow struct {
	EntryID    string `json:"entry_id"`
	Kind       string `json:"kind"`
	SettingKey string `json:"setting_key"`
	Old        string `json:"old"`
	New        string `json:"new"`
	Redacted   bool   `json:"redacted"`
	Source     string `json:"source"`
	Detail     string `json:"detail"`
	GroupID    string `json:"group_id"`
	Actor      string `json:"actor"`
	At         string `json:"at"`
}

// Counts is the cloud's answer to an upload.
type Counts struct {
	Accepted  int `json:"accepted"`
	Duplicate int `json:"duplicate"`
	Expired   int `json:"expired"`
}

// Post uploads up to 200 rows (oldest first).
func (c *Client) Post(ctx context.Context, rows []ChangeRow) (Counts, error) {
	if !c.ready() {
		return Counts{}, &Error{Code: "not_connected"}
	}
	body, err := json.Marshal(map[string]any{"store_id": c.StoreID, "rows": rows})
	if err != nil || len(body) > 256<<10 {
		return Counts{}, &Error{Code: "too_large"}
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("setting-changes"), bytes.NewReader(body))
	if err != nil {
		return Counts{}, &Error{Code: "bad_request"}
	}
	r.Header.Set("Authorization", "Bearer "+c.Token)
	r.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(r)
	if err != nil {
		return Counts{}, &Error{Code: "transport"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Counts{}, fail(resp)
	}
	var env struct {
		Data Counts `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&env); err != nil {
		return Counts{}, &Error{Status: resp.StatusCode, Code: "bad_response"}
	}
	return env.Data, nil
}
