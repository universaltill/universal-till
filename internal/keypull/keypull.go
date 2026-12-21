// Package keypull is the till's side of the paid-shop provider key pull
// (ADR-0258, ut-docs#8173; cards #8179-#8181). A till with no value for a
// provider secret setting, or a version below the cloud's, asks the cloud
// (POST /api/v1/stores/plugin-secrets/pull, device credential as Bearer) and
// applies the HPKE-sealed answer through internal/pluginsecretapply as a
// cloud-origin write. A key typed on the till is uploaded the same way
// (/upload). The package lives outside internal/cloudsync on purpose (ADR-0082,
// TestCloudSyncNeverTouchesPluginSettings).
//
// It never blocks a sale: every trigger is asynchronous or runs on the
// check-in goroutine, every call has its own timeout, and a failure is only a
// short status label (Status*), never an error shown in the sale. A key, a
// blob and a pull id are never logged: the log carries plugin id, setting key
// and a reason code only.
package keypull

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/pluginsecretapply"
)

// Wanted is one provider secret a till may pull: the plugin manifest id and
// the secret setting key the plugin reads.
type Wanted struct{ PluginID, SettingKey string }

// MaxItems is the most items one pull may ask for (the cloud's bound).
const MaxItems = 20

// Core compiles in no provider key list (owner ruling 2026-12-16): which
// secrets a till may pull is the caller's WantedFn, derived from the
// installed plugins' verified manifests. Aux values a provider sends with a
// key (an account code) are written to the plugin's own settings by the
// apply.

// Status labels (one short word each; the settings page maps them to a chip).
const (
	StatusApplied      = "applied"
	StatusUpToDate     = "up_to_date"
	StatusNotSet       = "not_set"
	StatusRevoked      = "revoked"
	StatusUploaded     = "uploaded"
	StatusNewerInCloud = "newer_in_cloud"
	StatusNotEnabled   = "not_enabled"
	StatusPlanRequired = "plan_required"
	StatusOffline      = "offline"
	StatusRateLimited  = "rate_limited"
	StatusRefused      = "refused"
	StatusNoTillKey    = "no_till_key"
	StatusNotEnrolled  = "not_enrolled"
	// StatusNotHeld: the secret is past the MaxItems cap, so the cloud does
	// not hold it and the till does not pull it (ADR-0266 E266-2).
	StatusNotHeld = "not_held"
)

// Trigger is why a pull runs; each has its own minimum gap.
type Trigger int

const (
	TriggerStart   Trigger = iota // process start
	TriggerCheckIn                // after a check-in that reached the cloud
	TriggerDecline                // a payment plugin declined with no_secret_key
)

var minGap = map[Trigger]time.Duration{
	TriggerStart:   0,
	TriggerCheckIn: 10 * time.Minute,
	TriggerDecline: 2 * time.Minute,
}

const (
	pullPath     = "/v1/stores/plugin-secrets/pull"
	uploadPath   = "/v1/stores/plugin-secrets/upload"
	callTimeout  = 15 * time.Second
	maxAnswer    = 64 << 10
	maxValue     = 1024
	offBlock     = 6 * time.Hour // not_enabled / plan_required: ask again much later
	offlineBlock = 5 * time.Minute
	noKeyBlock   = 10 * time.Minute
	refusedBlock = 30 * time.Minute
	defaultRetry = time.Minute
	maxRetry     = 6 * time.Hour
)

// Local is the till's own plugin settings, read for the version/origin and
// (upload only) the typed value.
type Local interface {
	LocalMeta(ctx context.Context, pluginID, key string) (ver int64, origin string, err error)
	// Value is the opened value of the global row; ok=false when unset.
	Value(ctx context.Context, pluginID, key string) (value string, ok bool, err error)
}

// Config wires the client.
type Config struct {
	// Target is the cloud endpoint and this till's device credential, read per
	// call; ok=false when the till is not enrolled.
	Target func(ctx context.Context) (baseURL, bearer string, ok bool)
	// Applier opens and applies sealed answers (Keys, Settings, Manifest).
	Applier *pluginsecretapply.Applier
	Local   Local
	// Paid reports a paid shop (cloud_shop_data). A free shop never pulls.
	Paid func(ctx context.Context) bool
	// UploadOptIn is the owner's opt-in for a free shop to upload a typed key.
	UploadOptIn func(ctx context.Context) bool
	// Wanted is a fixed list (tests); WantedFn, when set, is asked instead on
	// every pull so a newly installed plugin's declared secret is included.
	Wanted   []Wanted
	WantedFn func(ctx context.Context) []Wanted
	HTTP     *http.Client
	Now      func() time.Time
}

// Client is the pull/upload client.
type Client struct {
	cfg Config

	run chan struct{} // 1-slot: one pull at a time

	mu      sync.Mutex
	last    map[Trigger]time.Time
	blocked time.Time
	// cloudOn: the cloud answered a pull with 200 in this process, so the key
	// pull is switched on for this shop. A paid shop's typed key is uploaded
	// only then: while the switch is off (it ships off until Legal signs,
	// ADR-0258) a key never leaves the till, not even to be refused.
	cloudOn  bool
	status   map[string]string
	uploaded map[string]int64
}

// New builds a client.
func New(cfg Config) *Client {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.HTTP == nil {
		c := netaccess.NewClient(callTimeout)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		cfg.HTTP = c
	}
	return &Client{cfg: cfg, run: make(chan struct{}, 1), last: map[Trigger]time.Time{},
		status: map[string]string{}, uploaded: map[string]int64{}}
}

func skey(pluginID, key string) string { return pluginID + "|" + key }

// Status is the last label for one setting ("" when nothing happened yet).
func (c *Client) Status(pluginID, key string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status[skey(pluginID, key)]
}

func (c *Client) setStatus(pluginID, key, s string) {
	c.mu.Lock()
	c.status[skey(pluginID, key)] = s
	c.mu.Unlock()
}

// listAllowed reports whether the list may be built at all (ADR-0266 E266-2,
// ADR-0258 D1): a paid shop, or a free / Local shop whose owner opted in. A
// free shop without the opt-in builds nothing, so nothing is pulled or
// uploaded and no secret is even named to the cloud.
func (c *Client) listAllowed(ctx context.Context) bool {
	return c.uploadAllowed(ctx)
}

// declared is every secret the source declares, de-duplicated and in a fixed
// order (plugin id, then setting key) so the cap below never depends on the
// order manifests or plugins are listed in (ADR-0266 E266-2).
func (c *Client) declared(ctx context.Context) []Wanted {
	if !c.listAllowed(ctx) {
		return nil
	}
	src := c.cfg.Wanted
	if c.cfg.WantedFn != nil {
		src = c.cfg.WantedFn(ctx)
	}
	seen := make(map[Wanted]bool, len(src))
	out := make([]Wanted, 0, len(src))
	for _, w := range src {
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PluginID != out[j].PluginID {
			return out[i].PluginID < out[j].PluginID
		}
		return out[i].SettingKey < out[j].SettingKey
	})
	return out
}

// wanted is the list to ask for now: the first MaxItems of declared. Every
// secret past the cap is marked StatusNotHeld (never silently skipped) and
// logged by plugin id and key only.
func (c *Client) wanted(ctx context.Context) []Wanted {
	w := c.declared(ctx)
	if len(w) <= MaxItems {
		return w
	}
	for _, o := range w[MaxItems:] {
		if c.Status(o.PluginID, o.SettingKey) != StatusNotHeld {
			logging.L().Warnf("keypull: %s/%s is past the cap of %d secrets and is not held in the cloud", o.PluginID, o.SettingKey, MaxItems)
		}
		c.setStatus(o.PluginID, o.SettingKey, StatusNotHeld)
	}
	return w[:MaxItems]
}

// Wants reports whether pluginID/key is one of the secrets this till pulls.
func (c *Client) Wants(ctx context.Context, pluginID, key string) bool {
	if c == nil {
		return false
	}
	for _, w := range c.wanted(ctx) {
		if w.PluginID == pluginID && w.SettingKey == key {
			return true
		}
	}
	return false
}

func (c *Client) setAll(ctx context.Context, s string) {
	for _, w := range c.wanted(ctx) {
		c.setStatus(w.PluginID, w.SettingKey, s)
	}
}

func (c *Client) block(d time.Duration) {
	c.mu.Lock()
	if until := c.cfg.Now().Add(d); until.After(c.blocked) {
		c.blocked = until
	}
	c.mu.Unlock()
}

// Kick runs Pull in the background with its own timeout. It never blocks the
// caller (a sale, the check-in loop).
func (c *Client) Kick(t Trigger) {
	if c == nil {
		return
	}
	go func() {
		defer logging.RecoverAndLog("keypull.kick")
		ctx, cancel := context.WithTimeout(context.Background(), 3*callTimeout)
		defer cancel()
		c.Pull(ctx, t)
	}()
}

func secureBase(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		ip := net.ParseIP(h)
		return h == "localhost" || (ip != nil && ip.IsLoopback())
	}
	return false
}

type pullItem struct {
	PluginID   string `json:"plugin_id"`
	SettingKey string `json:"setting_key"`
	HaveVer    int64  `json:"have_ver"`
}

type answerItem struct {
	PluginID     string `json:"plugin_id"`
	SettingKey   string `json:"setting_key"`
	Status       string `json:"status"`
	Ver          int64  `json:"ver"`
	PullID       string `json:"pull_id"`
	SecretSealed string `json:"secret_sealed"`
}

// allowed reports whether a pull for t may run now, and records it.
func (c *Client) allowed(t Trigger) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.cfg.Now()
	if now.Before(c.blocked) {
		return false
	}
	if l, ok := c.last[t]; ok && now.Sub(l) < minGap[t] {
		return false
	}
	c.last[t] = now
	return true
}

// Pull asks the cloud for every wanted key the plugin of which is installed
// here, and applies the answers. A second call while one runs is dropped.
func (c *Client) Pull(ctx context.Context, t Trigger) {
	if c == nil || c.cfg.Applier == nil {
		return
	}
	select {
	case c.run <- struct{}{}:
		defer func() { <-c.run }()
	default:
		return
	}
	if !c.cfg.Paid(ctx) {
		return // free shop: local-first, no call
	}
	if !c.allowed(t) {
		return
	}
	base, bearer, ok := c.cfg.Target(ctx)
	if !ok || bearer == "" || !secureBase(base) {
		c.setAll(ctx, StatusNotEnrolled)
		return
	}
	var items []pullItem
	for _, w := range c.wanted(ctx) {
		d, err := c.cfg.Applier.Manifest.Declared(ctx, w.PluginID)
		if err != nil || !d.Installed {
			continue
		}
		ver, _, err := c.cfg.Local.LocalMeta(ctx, w.PluginID, w.SettingKey)
		if err != nil {
			continue
		}
		items = append(items, pullItem{PluginID: w.PluginID, SettingKey: w.SettingKey, HaveVer: ver})
	}
	if len(items) == 0 {
		return
	}
	body, _ := json.Marshal(map[string]any{"items": items})
	status, header, raw, err := c.post(ctx, base, bearer, pullPath, body)
	if err != nil {
		c.block(offlineBlock)
		for _, it := range items {
			c.setStatus(it.PluginID, it.SettingKey, StatusOffline)
		}
		return
	}
	c.mu.Lock()
	c.cloudOn = status == http.StatusOK
	c.mu.Unlock()
	if status != http.StatusOK {
		label := c.refusal(status, header, raw)
		for _, it := range items {
			c.setStatus(it.PluginID, it.SettingKey, label)
		}
		return
	}
	var env struct {
		Data struct {
			Items []answerItem `json:"items"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &env) != nil {
		for _, it := range items {
			c.setStatus(it.PluginID, it.SettingKey, StatusRefused)
		}
		return
	}
	asked := map[string]bool{}
	for _, it := range items {
		asked[skey(it.PluginID, it.SettingKey)] = true
	}
	for _, a := range env.Data.Items {
		if !asked[skey(a.PluginID, a.SettingKey)] {
			continue // never act on an item that was not asked
		}
		delete(asked, skey(a.PluginID, a.SettingKey))
		c.handle(ctx, base, bearer, a)
	}
}

// refusal maps a non-200 answer to a status label and the block it implies.
func (c *Client) refusal(status int, h http.Header, raw []byte) string {
	code := errorCode(raw)
	switch {
	case status == http.StatusNotFound && code == "not_enabled":
		c.block(offBlock)
		return StatusNotEnabled
	case status == http.StatusPaymentRequired:
		c.block(offBlock)
		return StatusPlanRequired
	case status == http.StatusTooManyRequests:
		wait := defaultRetry
		if n, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After"))); err == nil && n > 0 {
			wait = time.Duration(n) * time.Second
		}
		if wait > maxRetry {
			wait = maxRetry
		}
		c.block(wait)
		return StatusRateLimited
	case status == http.StatusConflict && code == "no_till_key":
		c.block(noKeyBlock)
		return StatusNoTillKey
	case status >= 500:
		c.block(offlineBlock)
		return StatusOffline
	default:
		c.block(refusedBlock)
		return StatusRefused
	}
}

func (c *Client) handle(ctx context.Context, base, bearer string, a answerItem) {
	d := pluginsecretapply.Directive{DirectiveID: a.PullID, Type: pluginsecretapply.DirectiveType,
		PluginID: a.PluginID, SettingKey: a.SettingKey, Ver: a.Ver, SecretSealed: a.SecretSealed}
	switch a.Status {
	case "set":
		if a.PullID == "" || a.SecretSealed == "" {
			c.setStatus(a.PluginID, a.SettingKey, StatusRefused)
			return
		}
		if _, err := c.cfg.Applier.Apply(ctx, d); err != nil {
			c.setStatus(a.PluginID, a.SettingKey, StatusRefused)
			return
		}
		c.setStatus(a.PluginID, a.SettingKey, StatusApplied)
	case "revoked":
		if _, err := c.cfg.Applier.ApplyClear(ctx, d); err != nil {
			c.setStatus(a.PluginID, a.SettingKey, StatusRefused)
			return
		}
		c.setStatus(a.PluginID, a.SettingKey, StatusRevoked)
	case "none":
		c.setStatus(a.PluginID, a.SettingKey, StatusUpToDate)
		c.uploadTyped(ctx, base, bearer, a.PluginID, a.SettingKey)
	case "not_set":
		c.setStatus(a.PluginID, a.SettingKey, StatusNotSet)
		c.uploadTyped(ctx, base, bearer, a.PluginID, a.SettingKey)
	default:
		c.setStatus(a.PluginID, a.SettingKey, StatusRefused)
	}
}

// uploadTyped reconciles a key typed on this till that the cloud does not
// hold yet (once per version and process).
func (c *Client) uploadTyped(ctx context.Context, base, bearer, pluginID, key string) {
	ver, origin, err := c.cfg.Local.LocalMeta(ctx, pluginID, key)
	if err != nil || origin != "till" || ver <= 0 {
		return
	}
	c.mu.Lock()
	done := c.uploaded[skey(pluginID, key)] == ver
	c.mu.Unlock()
	if done || !c.uploadAllowed(ctx) {
		return
	}
	c.doUpload(ctx, base, bearer, pluginID, key)
}

func (c *Client) uploadAllowed(ctx context.Context) bool {
	if c.cfg.Paid != nil && c.cfg.Paid(ctx) {
		return true
	}
	return c.cfg.UploadOptIn != nil && c.cfg.UploadOptIn(ctx)
}

// Upload sends the key typed on this till for pluginID/key to the cloud (a
// paid shop, or a free shop whose owner opted in). Nothing is sent for a key
// the cloud wrote (origin cloud). The value is never logged or echoed.
func (c *Client) Upload(ctx context.Context, pluginID, key string) {
	if c == nil || c.cfg.Applier == nil || !c.uploadAllowed(ctx) {
		return
	}
	c.mu.Lock()
	blocked := c.cfg.Now().Before(c.blocked)
	c.mu.Unlock()
	if blocked {
		return
	}
	base, bearer, ok := c.cfg.Target(ctx)
	if !ok || bearer == "" || !secureBase(base) {
		c.setStatus(pluginID, key, StatusNotEnrolled)
		return
	}
	ver, origin, err := c.cfg.Local.LocalMeta(ctx, pluginID, key)
	if err != nil || origin != "till" || ver <= 0 {
		return
	}
	if c.cfg.Paid(ctx) {
		c.mu.Lock()
		on := c.cloudOn
		c.mu.Unlock()
		if !on {
			// Not known to be switched on: ask first (names and a version
			// only). The pull uploads the typed key itself when the cloud
			// answers none or not_set; a cloud that is off gets no key.
			c.Pull(ctx, TriggerStart)
			return
		}
	}
	c.doUpload(ctx, base, bearer, pluginID, key)
}

func (c *Client) doUpload(ctx context.Context, base, bearer, pluginID, key string) {
	ver, origin, err := c.cfg.Local.LocalMeta(ctx, pluginID, key)
	if err != nil || origin != "till" || ver <= 0 {
		return
	}
	value, ok, err := c.cfg.Local.Value(ctx, pluginID, key)
	if err != nil || !ok || value == "" || len(value) > maxValue {
		return
	}
	body, _ := json.Marshal(map[string]any{"plugin_id": pluginID, "setting_key": key, "ver": ver, "value": value})
	value = ""
	status, header, raw, err := c.post(ctx, base, bearer, uploadPath, body)
	for i := range body {
		body[i] = 0
	}
	if err != nil {
		c.block(offlineBlock)
		c.setStatus(pluginID, key, StatusOffline)
		return
	}
	switch {
	case status == http.StatusOK:
		c.mu.Lock()
		c.uploaded[skey(pluginID, key)] = ver
		c.mu.Unlock()
		c.setStatus(pluginID, key, StatusUploaded)
	case status == http.StatusConflict && errorCode(raw) == "stale_version":
		c.mu.Lock()
		c.uploaded[skey(pluginID, key)] = ver
		c.mu.Unlock()
		c.setStatus(pluginID, key, StatusNewerInCloud)
	default:
		c.setStatus(pluginID, key, c.refusal(status, header, raw))
	}
}

func (c *Client) post(ctx context.Context, base, bearer, path string, body []byte) (int, http.Header, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.cfg.HTTP.Do(req)
	if err != nil {
		// the error text can carry the URL, never the body: log the kind only
		logging.L().Warnf("keypull: %s unreachable", path)
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil || len(raw) > maxAnswer {
		return 0, nil, nil, io.ErrUnexpectedEOF
	}
	logging.L().Infof("keypull: %s status=%d", path, resp.StatusCode)
	return resp.StatusCode, resp.Header, raw, nil
}

// errorCode reads {"error":{"code":...}}; only a short code-shaped value.
func errorCode(raw []byte) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) != nil || len(e.Error.Code) > 64 {
		return ""
	}
	for _, r := range e.Error.Code {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return ""
		}
	}
	return e.Error.Code
}
