// Package refdata downloads the reference data packs (countries, regions,
// cities, postcodes) from the cloud in the background (contract: reference
// data packs, 2026-12-12). Nothing here is embedded in the binary, nothing
// runs on the sale path, and without a pack every address field is free text.
package refdata

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// MaxPackBytes: a till refuses any pack over this (the cloud never publishes more).
const MaxPackBytes = 10 << 20

// Pack is one entry of the manifest.
type Pack struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Country       string `json:"country"`
	Size          int64  `json:"size"`
	SHA256        string `json:"sha256"`
	RegionLevel   int    `json:"region_level"`
	HasRegions    bool   `json:"has_regions"`
	PostcodeScope string `json:"postcode_scope"`
}

// Manifest is the cloud's list of packs.
type Manifest struct {
	SchemaVersion      int    `json:"schema_version"`
	Version            string `json:"version"`
	Attribution        string `json:"attribution"`
	MinIntervalSeconds int    `json:"min_interval_seconds"`
	RetryAfterSeconds  int    `json:"retry_after_seconds"`
	Packs              []Pack `json:"packs"`
}

// Pack returns the manifest entry with this id (case-insensitive).
func (m Manifest) Pack(id string) (Pack, bool) {
	for _, p := range m.Packs {
		if strings.EqualFold(p.ID, id) {
			return p, true
		}
	}
	return Pack{}, false
}

// Error is a failed request: Status 0 = transport error. Code is the cloud's
// error code, RetryAfter the server's Retry-After (0 = none).
type Error struct {
	Status     int
	Code       string
	RetryAfter time.Duration
}

func (e *Error) Error() string { return fmt.Sprintf("refdata: status %d %s", e.Status, e.Code) }

// ErrBadPack: a download that does not match the manifest (size, sha256).
var ErrBadPack = errors.New("refdata: download does not match the manifest")

// Client talks to <Endpoint>/v1/refdata with the till's own device credential.
// The token never appears in an error or a log line.
type Client struct {
	HTTP                     *http.Client
	Endpoint, StoreID, Token string
}

func (c *Client) req(ctx context.Context, path string) (*http.Request, error) {
	if c == nil || c.HTTP == nil || strings.TrimSpace(c.Endpoint) == "" || c.StoreID == "" || c.Token == "" {
		return nil, &Error{Code: "not_connected"}
	}
	u := strings.TrimRight(c.Endpoint, "/") + "/v1/refdata/" + path + "?store_id=" + url.QueryEscape(c.StoreID)
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, &Error{Code: "bad_request"}
	}
	r.Header.Set("Authorization", "Bearer "+c.Token)
	return r, nil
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

// FetchManifest asks for the manifest; etag is the one stored last time
// (notModified true and a zero Manifest on a 304).
func (c *Client) FetchManifest(ctx context.Context, etag string) (m Manifest, newETag string, notModified bool, err error) {
	r, err := c.req(ctx, "manifest")
	if err != nil {
		return m, "", false, err
	}
	r.Header.Set("Accept", "application/json")
	if etag != "" {
		r.Header.Set("If-None-Match", etag)
	}
	resp, err := c.HTTP.Do(r)
	if err != nil {
		return m, "", false, &Error{Code: "transport"} // a transport error's text carries the URL: ours carries nothing
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return m, etag, true, nil
	case http.StatusOK:
	default:
		return m, "", false, fail(resp)
	}
	var env struct {
		Data *Manifest `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env); err != nil || env.Data == nil {
		return m, "", false, &Error{Status: resp.StatusCode, Code: "bad_manifest"}
	}
	if env.Data.SchemaVersion != 1 {
		return m, "", false, &Error{Status: resp.StatusCode, Code: "unknown_manifest_schema"}
	}
	return *env.Data, resp.Header.Get("ETag"), false, nil
}

// Download fetches pack p into part (a .part file), resuming a partial file
// with Range + If-Range, and returns once part holds exactly p.Size bytes whose
// sha256 equals p.SHA256. A mismatch removes the file and returns ErrBadPack.
func (c *Client) Download(ctx context.Context, p Pack, part string) error {
	if p.Size <= 0 || p.Size > MaxPackBytes || len(p.SHA256) != 64 {
		return ErrBadPack
	}
	have := int64(0)
	if st, err := os.Stat(part); err == nil {
		have = st.Size()
	}
	if have > p.Size {
		_ = os.Remove(part)
		have = 0
	}
	if have < p.Size {
		if err := c.fetchInto(ctx, p, part, have); err != nil {
			return err
		}
	}
	return verifyFile(part, p)
}

func (c *Client) fetchInto(ctx context.Context, p Pack, part string, have int64) error {
	r, err := c.req(ctx, "packs/"+url.PathEscape(p.ID))
	if err != nil {
		return err
	}
	etag := `"` + p.SHA256 + `"`
	if have > 0 {
		r.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
		r.Header.Set("If-Range", etag)
	}
	r.Header.Set("Accept-Encoding", "identity") // the body IS the .gz: never let the client decompress
	resp, err := c.HTTP.Do(r)
	if err != nil {
		return &Error{Code: "transport"}
	}
	defer resp.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusOK:
		have = 0
		flags |= os.O_TRUNC
	case http.StatusPartialContent:
		if !strings.HasPrefix(resp.Header.Get("Content-Range"), "bytes "+strconv.FormatInt(have, 10)+"-") {
			_ = os.Remove(part)
			return ErrBadPack
		}
		flags |= os.O_APPEND
	case http.StatusRequestedRangeNotSatisfiable:
		return nil // the file we hold is complete: the caller verifies it
	default:
		return fail(resp)
	}
	if resp.ContentLength > 0 && have+resp.ContentLength != p.Size {
		return ErrBadPack
	}
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return err
	}
	_, cerr := io.Copy(f, io.LimitReader(resp.Body, MaxPackBytes+1-have))
	if err := f.Close(); err != nil && cerr == nil {
		cerr = err
	}
	if cerr != nil {
		return &Error{Code: "transport"} // keep the part file: the next try resumes it
	}
	return nil
}

func verifyFile(path string, p Pack) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return err
	}
	if n != p.Size || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), p.SHA256) {
		_ = os.Remove(path)
		return ErrBadPack
	}
	return nil
}
