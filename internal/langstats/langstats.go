// Package langstats reads how much of the till's text each language has
// translated, from the public statistics of the translation project
// (Weblate project "universal-till", ADR-0160). It is read by Settings >
// Languages shown to staff so the manager sees the percentage next to every
// language before choosing it.
//
// One anonymous GET to a fixed https host, nothing sent about the shop, a
// 256 KiB answer cap, a short timeout, a TTL cache with a stale fallback.
// Offline, or on any error, there is simply no percentage: the card falls back
// to the installed languages and nothing else changes.
package langstats

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/universaltill/universal-till/internal/logging"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// URL is the project's language statistics (public, no key).
const URL = "https://translate.universaltill.com/api/projects/universal-till/languages/"

const (
	maxBody  = 256 << 10
	maxLangs = 200
	// TTL is how long one answer is reused; a failed fetch is retried after RetryAfter.
	TTL        = 10 * time.Minute
	RetryAfter = 30 * time.Second
)

// Lang is one language of the project.
type Lang struct {
	Code    string  `json:"code"`    // Weblate code, e.g. "de", "en_GB", "zh_Hans"
	Name    string  `json:"name"`    // English name from Weblate
	Percent float64 `json:"percent"` // translated strings, 0..100
}

// Parse reads the Weblate answer (a JSON array of language statistics).
func Parse(body []byte) ([]Lang, error) {
	var raw []struct {
		Code    string  `json:"code"`
		Name    string  `json:"name"`
		Percent float64 `json:"translated_percent"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	var out []Lang
	for _, r := range raw {
		code := strings.TrimSpace(r.Code)
		if code == "" || len(code) > 20 || strings.ContainsAny(code, " /\\?#") || r.Percent < 0 || r.Percent > 100 {
			continue
		}
		name := strings.TrimSpace(r.Name)
		if len(name) > 80 {
			name = name[:80]
		}
		out = append(out, Lang{Code: code, Name: name, Percent: r.Percent})
		if len(out) >= maxLangs {
			break
		}
	}
	if len(out) == 0 {
		return nil, errors.New("langstats: no languages")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, nil
}

// Fetch asks url (URL in production) with client.
func Fetch(ctx context.Context, client *http.Client, url string) ([]Lang, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.New("langstats: bad request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "UniversalTill-POS (language statistics; https://universaltill.com)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("langstats: unavailable") // the transport error text holds the URL
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("langstats: unavailable")
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	return Parse(body)
}

// Cache keeps the last good answer. Get never blocks on the network: it
// returns what it has and starts one background refresh when that is stale.
type Cache struct {
	Fetch func(ctx context.Context) ([]Lang, error)

	mu       sync.Mutex
	langs    []Lang
	at       time.Time // last success
	lastTry  time.Time
	inFlight bool
}

// Get returns the cached languages (nil when none yet) and, when they are
// older than TTL (or missing and the last try was long enough ago), refreshes
// in the background. track, if non-nil, is called before the refresh
// goroutine starts and returns the func the goroutine calls when it ends (a
// caller's sync.WaitGroup Add/Done).
func (c *Cache) Get(now time.Time, track func() (done func())) []Lang {
	c.mu.Lock()
	defer c.mu.Unlock()
	langs := c.langs
	stale := c.at.IsZero() || now.Sub(c.at) >= TTL
	if stale && !c.inFlight && now.Sub(c.lastTry) >= RetryAfter {
		c.inFlight, c.lastTry = true, now
		end := func() {}
		if track != nil {
			end = track()
		}
		run := func() {
			defer end()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			got, err := c.Fetch(ctx)
			c.mu.Lock()
			c.inFlight = false
			if err == nil {
				c.langs, c.at = got, time.Now()
			}
			c.mu.Unlock()
		}
		go func() { defer logging.RecoverAndLog("langstats.fetch"); run() }()
	}
	return langs
}
