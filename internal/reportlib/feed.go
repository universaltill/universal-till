package reportlib

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/reportspec"
)

// The cloud report feed (ut-docs#7947 D-C3, slice 2's cloud side): the till
// asks for its definitions on the sync tick and keeps the last good copy.
// Built dark: nothing is fetched unless KeyCloudFeed is "on".
const (
	// KeyCloudFeed switches the fetch on ("on"); absent or anything else = off.
	KeyCloudFeed = "reports.cloud_feed"
	// KeyFeedETag is the last feed answer's ETag.
	KeyFeedETag = "reports.feed_etag"
	// FeedPath is the feed under the marketplace endpoint.
	FeedPath = "/v1/stores/report-feed"

	maxFeedBytes   = 1 << 20
	maxFeedEntries = 200
)

// FeedEntry is one of the shop's own reports in the feed (ADR-0280): source
// "shop", the definition's exact bytes and their SHA-256 (hex). Signed
// content (staff and library reports) never comes this way: it comes as
// report plugins through the marketplace; any other source is dropped.
type FeedEntry struct {
	Source     string          `json:"source"`
	Definition json.RawMessage `json:"definition"`
	SHA256     string          `json:"sha256,omitempty"`
}

// FeedAnswer is the feed's data: the full set of the shop's own reports.
type FeedAnswer struct {
	Definitions []FeedEntry `json:"definitions"`
}

// SettingsStore is what the feed reads and writes in the settings KV.
type SettingsStore interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string) error
}

// Feed fetches and applies the report feed.
type Feed struct {
	URL      string // full feed URL
	Token    string // the till's bearer token
	Client   *http.Client
	Defs     *data.ReportDefinitionsRepo
	Settings SettingsStore
}

// SyncIfEnabled is Sync when KeyCloudFeed is "on", else nothing.
func (f Feed) SyncIfEnabled(ctx context.Context) (int, error) {
	if v, _, err := f.Settings.Get(ctx, KeyCloudFeed); err != nil || strings.TrimSpace(v) != "on" {
		return 0, nil
	}
	return f.Sync(ctx)
}

// Sync fetches the feed and makes the entries that verify and validate the
// shop's full set, in one transaction. 304, 403 (plan) and 404 (switched off
// in the cloud) change nothing; any failure keeps the cache (the error is for
// the log only: it never reaches a sale or the UI).
func (f Feed) Sync(ctx context.Context) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+f.Token)
	if etag, _, _ := f.Settings.Get(ctx, KeyFeedETag); etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	client := f.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("report feed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	if err != nil {
		return 0, fmt.Errorf("report feed: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusNotModified || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden:
		return 0, nil
	case resp.StatusCode != http.StatusOK:
		return 0, fmt.Errorf("report feed: status %d", resp.StatusCode)
	case len(body) > maxFeedBytes:
		return 0, errors.New("report feed: answer too large")
	}
	var env struct {
		Data FeedAnswer `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return 0, fmt.Errorf("report feed: %w", err)
	}
	if len(env.Data.Definitions) > maxFeedEntries {
		return 0, errors.New("report feed: too many entries")
	}
	rows := Verify(env.Data)
	if err := f.Defs.ReplaceShop(ctx, rows); err != nil {
		return 0, err
	}
	if etag := resp.Header.Get("ETag"); etag != "" {
		_ = f.Settings.Set(ctx, KeyFeedETag, etag)
	}
	return len(rows), nil
}

// Verify keeps the shop entries whose hash matches and whose definition
// validates at this build's catalogue (a newer catalogue is kept, to be
// listed as needing a till update). Every dropped entry is logged.
func Verify(ans FeedAnswer) []data.ReportDefinition {
	var out []data.ReportDefinition
	seen := map[string]bool{}
	for i, e := range ans.Definitions {
		if err := verifyEntry(e); err != nil {
			logging.L().Warnf("reports: feed entry %d dropped: %v", i, err)
			continue
		}
		row, err := entryRow(e)
		if err != nil {
			logging.L().Warnf("reports: feed entry %d dropped: %v", i, err)
			continue
		}
		if seen[row.ID] {
			logging.L().Warnf("reports: feed entry %d dropped: duplicate id %q", i, row.ID)
			continue
		}
		seen[row.ID] = true
		out = append(out, row)
	}
	return out
}

func verifyEntry(e FeedEntry) error {
	if e.Source != SourceShop {
		return fmt.Errorf("source %q is not carried by the feed", e.Source)
	}
	sum := sha256.Sum256(e.Definition)
	want, err := hex.DecodeString(e.SHA256)
	if err != nil || !bytes.Equal(want, sum[:]) {
		return errors.New("hash mismatch")
	}
	return nil
}

func entryRow(e FeedEntry) (data.ReportDefinition, error) {
	d, err := reportspec.DecodeDefinition(e.Definition)
	sum := sha256.Sum256(e.Definition)
	if errors.Is(err, reportspec.ErrNeedsNewerCatalogue) {
		// Keep the header and the raw spec; it is listed, never run.
		var raw struct {
			Spec json.RawMessage `json:"spec"`
		}
		_ = json.Unmarshal(e.Definition, &raw)
		if !reportspec.ValidID(d.ID) || d.Title == "" || d.Version < 1 {
			return data.ReportDefinition{}, errors.New("newer-catalogue entry without a usable header")
		}
		st, _ := json.Marshal(d.ShopTypes)
		if len(d.ShopTypes) == 0 {
			st = []byte(`["all"]`)
		}
		return data.ReportDefinition{ID: d.ID, Source: e.Source, Version: d.Version, Title: d.Title, Description: d.Description,
			SpecJSON: string(raw.Spec), Plans: d.Plans, ShopTypes: string(st), CatalogueVersion: d.CatalogueVersion,
			SHA256: hex.EncodeToString(sum[:])}, nil
	}
	if err != nil {
		return data.ReportDefinition{}, err
	}
	row, err := toRow(d, e.Source)
	if err != nil {
		return data.ReportDefinition{}, err
	}
	row.SHA256 = hex.EncodeToString(sum[:])
	return row, nil
}
