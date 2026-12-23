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
	"sort"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/reportspec"
)

// The report feed (ADR-0280 §3.3, ut-docs#7947): on the sync tick a claimed
// till asks its cloud for the shop's own reports (made in my., "Show on my
// tills") and for the report plugins the cloud wants on it, and keeps the
// last good answer. There is no till-side switch: the cloud's
// dynamic_reports_enabled answers 404 while off, and 403 below Local Plus;
// both keep what the till has.
const (
	// KeyFeedETag is the last feed answer's ETag.
	KeyFeedETag = "reports.feed_etag"
	// KeyFeedSyncedAt is when the feed last answered (200 or 304), RFC 3339.
	KeyFeedSyncedAt = "reports.feed_synced_at"
	// KeyFeedPlugins is the last answer's wanted report plugins (JSON), so a
	// failed install is retried on a 304 tick too.
	KeyFeedPlugins = "reports.feed_plugins"
	// KeyAutoPlugins lists the plugin ids this till installed because the
	// feed asked (JSON). Only those are ever uninstalled by the feed.
	KeyAutoPlugins = "reports.auto_plugins"
	// FeedPath is the feed under the marketplace endpoint.
	FeedPath = "/v1/stores/report-feed"

	maxFeedBytes     = 1 << 20
	maxFeedEntries   = 200
	maxFeedPlugins   = 50
	maxInstallsATick = 5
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

// FeedPlugin is one report plugin the cloud wants on this till (installed
// automatically, through the normal verified marketplace install).
type FeedPlugin struct {
	ListingID string `json:"listing_id"`
	PluginID  string `json:"plugin_id"`
	Version   string `json:"version"`
}

// FeedAnswer is the feed's data: always the full set.
type FeedAnswer struct {
	Definitions []FeedEntry  `json:"definitions"`
	Plugins     []FeedPlugin `json:"plugins"`
}

// PluginHost installs and removes the feed's report plugins. Install is the
// till's normal marketplace install (download token, checksum, Ed25519,
// content digest, compatibility, plan): nothing is skipped.
type PluginHost interface {
	InstalledVersion(ctx context.Context, pluginID string) (version string, installed bool, err error)
	Install(ctx context.Context, p FeedPlugin) error
	Uninstall(ctx context.Context, pluginID string) error
}

// SettingsStore is what the feed reads and writes in the settings KV.
type SettingsStore interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string) error
}

// Feed fetches and applies the report feed.
type Feed struct {
	URL      string // full feed URL
	Token    string // the till's device credential
	Client   *http.Client
	Defs     *data.ReportDefinitionsRepo
	Settings SettingsStore
	// Host installs the wanted report plugins; nil = none (an additional
	// till gets them through the plugin sync from its main till).
	Host PluginHost
	Now  func() time.Time
}

func (f Feed) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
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
	case resp.StatusCode == http.StatusNotModified:
		f.succeeded(ctx)
		f.applyPlugins(ctx)
		return 0, nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden:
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
	if len(env.Data.Definitions) > maxFeedEntries || len(env.Data.Plugins) > maxFeedPlugins {
		return 0, errors.New("report feed: too many entries")
	}
	rows := Verify(env.Data)
	if err := f.Defs.ReplaceShop(ctx, rows); err != nil {
		return 0, err
	}
	wanted, _ := json.Marshal(validPlugins(env.Data.Plugins))
	if err := f.Settings.Set(ctx, KeyFeedPlugins, string(wanted)); err != nil {
		return len(rows), err
	}
	if etag := resp.Header.Get("ETag"); etag != "" {
		_ = f.Settings.Set(ctx, KeyFeedETag, etag)
	}
	f.succeeded(ctx)
	f.applyPlugins(ctx)
	return len(rows), nil
}

func (f Feed) succeeded(ctx context.Context) {
	_ = f.Settings.Set(ctx, KeyFeedSyncedAt, f.now().UTC().Format(time.RFC3339))
}

// validPlugins drops entries a report plugin could never have: an empty
// listing, a malformed plugin id or version (logged).
func validPlugins(ps []FeedPlugin) []FeedPlugin {
	out := make([]FeedPlugin, 0, len(ps))
	seen := map[string]bool{}
	for _, p := range ps {
		if p.ListingID == "" || len(p.ListingID) > 64 || !validPluginID(p.PluginID) || !validVersion(p.Version) || seen[p.PluginID] {
			logging.L().Warnf("reports: feed plugin %q dropped: malformed", p.PluginID)
			continue
		}
		seen[p.PluginID] = true
		out = append(out, p)
	}
	return out
}

func validPluginID(id string) bool {
	if id == "" || len(id) > 128 || strings.Contains(id, "..") || id[0] == '.' || id[0] == '-' {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func validVersion(v string) bool {
	if v == "" || len(v) > 32 {
		return false
	}
	for _, r := range v {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '.' || r == '-' || r == '+') {
			return false
		}
	}
	return true
}

func (f Feed) stringList(ctx context.Context, key string, into any) {
	if v, _, err := f.Settings.Get(ctx, key); err == nil && v != "" {
		_ = json.Unmarshal([]byte(v), into)
	}
}

// applyPlugins brings the installed report plugins to the last answer's
// list: at most maxInstallsATick installs per tick, each through the normal
// verified install; a plugin the feed installed and no longer wants is
// uninstalled. A plugin the shop installed itself is never touched. A
// failure is logged and retried next tick; it never fails the sync.
func (f Feed) applyPlugins(ctx context.Context) {
	if f.Host == nil {
		return
	}
	if g, ok := f.Host.(interface{ AutoInstallAllowed(context.Context) bool }); ok && !g.AutoInstallAllowed(ctx) {
		return
	}
	var wanted []FeedPlugin
	f.stringList(ctx, KeyFeedPlugins, &wanted)
	wanted = validPlugins(wanted)
	var autoIDs []string
	f.stringList(ctx, KeyAutoPlugins, &autoIDs)
	auto := map[string]bool{}
	for _, id := range autoIDs {
		auto[id] = true
	}
	want := map[string]bool{}
	installs := 0
	for _, p := range wanted {
		want[p.PluginID] = true
		v, installed, err := f.Host.InstalledVersion(ctx, p.PluginID)
		if err != nil {
			logging.L().Warnf("reports: report plugin %s: %v", p.PluginID, err)
			continue
		}
		if installed && !auto[p.PluginID] {
			continue // the shop's own install: never touched
		}
		if installed && v == p.Version {
			continue
		}
		if installs >= maxInstallsATick {
			continue
		}
		installs++
		if err := f.Host.Install(ctx, p); err != nil {
			logging.L().Warnf("reports: report plugin %s@%s not installed (retried next sync): %v", p.PluginID, p.Version, err)
			continue
		}
		auto[p.PluginID] = true
	}
	for id := range auto {
		if want[id] {
			continue
		}
		if _, installed, err := f.Host.InstalledVersion(ctx, id); err == nil && installed {
			if err := f.Host.Uninstall(ctx, id); err != nil {
				logging.L().Warnf("reports: report plugin %s not removed (retried next sync): %v", id, err)
				continue
			}
		}
		delete(auto, id)
	}
	ids := make([]string, 0, len(auto))
	for id := range auto {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	raw, _ := json.Marshal(ids)
	_ = f.Settings.Set(ctx, KeyAutoPlugins, string(raw))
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
			Print: printJSON(d.Print), SHA256: hex.EncodeToString(sum[:])}, nil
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
