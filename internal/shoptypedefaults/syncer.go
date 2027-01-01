package shoptypedefaults

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/shopoverrides"
	"github.com/universaltill/universal-till/internal/shoptemplate"
)

const (
	// EtagKey stores the last snapshot ETag (per till: the sync. family).
	EtagKey      = "sync.shop_type_defaults_etag"
	pollEvery    = 6 * time.Hour
	stepEvery    = 5 * time.Minute
	maxBatch     = 200
	maxBatches   = 5
	maxBackoff   = 24 * time.Hour
	startBackoff = 5 * time.Minute
)

// Store is the slice of the settings store the syncer needs (*settings.Store).
type Store interface {
	Get(ctx context.Context, key string) (string, bool, error)
	SetMany(ctx context.Context, kv map[string]string) error
	IsReplica(ctx context.Context) (bool, error)
	ReplaceCloudShopTypeDefaults(ctx context.Context, rows []data.ShopTypeDefault) (int, error)
	ShopTypeDefaults(ctx context.Context, shopType string) (map[string]string, error)
	ChangeLogToUpload(ctx context.Context, now time.Time, limit int) ([]data.ChangeLogRow, error)
	MarkChangeLogSent(ctx context.Context, ids []string, now time.Time) error
}

// Syncer runs the two background jobs. Everything it needs from the outside is
// a field, so a test drives it with a fake cloud and a fake clock.
type Syncer struct {
	Store Store
	// Conn is the cloud connection, nil for a demo till, a stopped one or one
	// without a complete credential.
	Conn func() *Client
	// Paid reports a paid shop (the history upload is for those only; a free
	// shop's history stays on the till).
	Paid func(ctx context.Context) bool
	// Idle reports that no sale or save is going on; the fetch waits for it.
	Idle func() bool
	Now  func() time.Time

	nextPull   time.Time
	nextPush   time.Time
	pullFails  int
	pushFails  int
	ignoredLog bool
}

func (s *Syncer) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Run loops until ctx ends: wait for the first check-in to settle, then step.
func (s *Syncer) Run(ctx context.Context, startDelay time.Duration) {
	t := time.NewTimer(startDelay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.Step(ctx)
		t.Reset(stepEvery)
	}
}

// Step runs whatever is due: the defaults fetch, then the history upload.
func (s *Syncer) Step(ctx context.Context) {
	c := (*Client)(nil)
	if s.Conn != nil {
		c = s.Conn()
	}
	if c == nil {
		return
	}
	now := s.now()
	if (s.Idle == nil || s.Idle()) && !now.Before(s.nextPull) {
		s.pull(ctx, c, now)
	}
	if !now.Before(s.nextPush) {
		s.push(ctx, c, now)
	}
}

// ---- pull ------------------------------------------------------------------

func (s *Syncer) pull(ctx context.Context, c *Client, now time.Time) {
	etag, _, _ := s.Store.Get(ctx, EtagKey)
	snap, newETag, notModified, err := c.Fetch(ctx, strings.TrimSpace(etag))
	if err != nil {
		s.nextPull = now.Add(s.pullWait(err))
		return
	}
	s.pullFails = 0
	s.nextPull = now.Add(pollEvery + time.Duration(rand.Int63n(int64(30*time.Minute))))
	if notModified {
		return
	}
	if err := s.apply(ctx, snap); err != nil {
		logging.L().Warnf("shop type defaults: apply: %v", err)
		s.nextPull = now.Add(startBackoff)
		return
	}
	if newETag != "" {
		_ = s.Store.SetMany(ctx, map[string]string{EtagKey: newETag})
	}
}

// pullWait maps a failure to the wait before the next fetch. A cloud with the
// feature off (404) or without it for this credential is simply asked again
// later: no log line, no chip, the built-in defaults keep working.
func (s *Syncer) pullWait(err error) time.Duration {
	var e *Error
	if errors.As(err, &e) {
		switch {
		case e.Status == http.StatusNotFound:
			return pollEvery
		case e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden:
			return time.Hour
		case e.RetryAfter > 0:
			return min(e.RetryAfter, maxBackoff)
		}
	}
	s.pullFails++
	return backoff(s.pullFails)
}

func backoff(fails int) time.Duration {
	d := startBackoff
	for i := 1; i < fails && d < maxBackoff; i++ {
		d *= 2
	}
	d = min(d, maxBackoff)
	return d/2 + time.Duration(rand.Int63n(int64(d/2)+1))
}

// apply stores the snapshot's seed defaults in the cache and, on the main or
// single till, lets a changed default reach this running shop for the
// settings it has no override of (owner decision 2026-12-12).
func (s *Syncer) apply(ctx context.Context, snap Snapshot) error {
	shopType, _, err := s.Store.Get(ctx, data.ShopTypeKey)
	if err != nil {
		return err
	}
	shopType = strings.TrimSpace(shopType)
	var before map[string]string
	if shopType != "" {
		if before, err = s.Store.ShopTypeDefaults(ctx, shopType); err != nil {
			return err
		}
	}
	var rows []data.ShopTypeDefault
	unedited := map[string]bool{} // keys of this shop's type the cloud still holds as seeded
	ignored := 0
	for _, t := range snap.Types {
		for _, d := range t.Defaults {
			var v string
			if d.Kind != "seed" || json.Unmarshal(d.Value, &v) != nil {
				ignored++ // classes and layouts stay with the built-in templates for now
				continue
			}
			if t.Key == shopType && d.Version <= 1 {
				unedited[d.Key] = true
			}
			rows = append(rows, data.ShopTypeDefault{ShopType: t.Key, Key: d.Key, Value: v, Version: d.Version})
		}
	}
	kept, err := s.Store.ReplaceCloudShopTypeDefaults(ctx, rows)
	if err != nil {
		return err
	}
	if n := len(rows) - kept; n > 0 && !s.ignoredLog {
		s.ignoredLog = true
		logging.L().Infof("shop type defaults: %d cloud default(s) are not on the till's whitelist and were ignored", n)
	}
	if shopType == "" {
		return nil
	}
	return s.propagate(ctx, shopType, before, unedited)
}

// propagate writes the changed defaults into this running shop. A key in
// unedited is skipped: version 1 is the cloud's copy of some till release's
// built-in value, not a change made in admin, so a difference only means the
// two were built at different times (ut-docs#9076: it would switch a new cafe
// back to refusing sales, or switch an existing one).
func (s *Syncer) propagate(ctx context.Context, shopType string, before map[string]string, unedited map[string]bool) error {
	if replica, err := s.Store.IsReplica(ctx); err != nil || replica {
		return err // an additional till gets the written values with the admin bundle
	}
	rawLedger, _, err := s.Store.Get(ctx, shopoverrides.LedgerKey)
	if err != nil || strings.TrimSpace(rawLedger) == "" {
		return err // a shop that never applied a type has no baseline to move
	}
	var ledger map[string]json.RawMessage
	if json.Unmarshal([]byte(rawLedger), &ledger) != nil {
		return nil
	}
	seeded := map[string]string{}
	if raw, ok := ledger["seeded"]; ok {
		_ = json.Unmarshal(raw, &seeded)
	}
	after, err := s.Store.ShopTypeDefaults(ctx, shopType)
	if err != nil {
		return err
	}
	rawDoc, _, err := s.Store.Get(ctx, shopoverrides.Key)
	if err != nil {
		return err
	}
	doc := shopoverrides.Parse(rawDoc)
	keys := make([]string, 0, len(after))
	for k := range after {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	kv := map[string]string{}
	for _, k := range keys {
		nv := after[k]
		if unedited[k] || nv == before[k] || !shopoverrides.IsTemplateDefault(k) || !shoptemplate.SeedValueValid(k, nv) {
			continue
		}
		if _, own := doc.Get(shopoverrides.KindSetting, k); own {
			continue // the shop's own choice wins
		}
		if cur, _, _ := s.Store.Get(ctx, k); cur == nv {
			continue
		}
		kv[k] = nv
		seeded[k] = nv
	}
	if len(kv) == 0 {
		return nil
	}
	rawSeeded, _ := json.Marshal(seeded)
	ledger["seeded"] = rawSeeded
	out, err := json.Marshal(ledger)
	if err != nil {
		return err
	}
	kv[shopoverrides.LedgerKey] = string(out)
	wctx := data.WithChange(ctx, data.ChangeContext{Source: data.ChangeSourceTemplate, Origin: data.OriginAdmin, ActorRole: "system", TemplateID: shopType, GroupID: data.NewChangeGroupID()})
	return s.Store.SetMany(wctx, kv)
}

// ---- push ------------------------------------------------------------------

func (s *Syncer) push(ctx context.Context, c *Client, now time.Time) {
	if s.Paid == nil || !s.Paid(ctx) {
		return // a free shop keeps its history on the till
	}
	if replica, err := s.Store.IsReplica(ctx); err != nil || replica {
		return // only the main till uploads
	}
	for i := 0; i < maxBatches; i++ {
		rows, err := s.Store.ChangeLogToUpload(ctx, now, maxBatch)
		if err != nil {
			logging.L().Warnf("shop type defaults: history: %v", err)
			s.nextPush = now.Add(startBackoff)
			return
		}
		if len(rows) == 0 {
			s.pushFails = 0
			s.nextPush = now.Add(stepEvery)
			return
		}
		wire := make([]ChangeRow, 0, len(rows))
		ids := make([]string, 0, len(rows))
		for _, r := range rows {
			wire = append(wire, toWire(r))
			ids = append(ids, r.EntryID)
		}
		if _, err := c.Post(ctx, wire); err != nil {
			s.nextPush = now.Add(s.pushWait(err))
			return
		}
		if err := s.Store.MarkChangeLogSent(ctx, ids, now); err != nil {
			logging.L().Warnf("shop type defaults: mark sent: %v", err)
			s.nextPush = now.Add(startBackoff)
			return
		}
		if len(rows) < maxBatch {
			s.pushFails = 0
			s.nextPush = now.Add(stepEvery)
			return
		}
	}
	s.nextPush = now.Add(time.Minute) // more waiting: the next step continues
}

func (s *Syncer) pushWait(err error) time.Duration {
	var e *Error
	if errors.As(err, &e) {
		switch {
		case e.Status == http.StatusPaymentRequired: // plan not active: do not retry until it changes
			return time.Hour
		case e.Status == http.StatusNotFound, e.Status == http.StatusForbidden: // feature off, or not the main till
			return pollEvery
		case e.Status == http.StatusUnauthorized:
			return time.Hour
		case e.RetryAfter > 0:
			return min(e.RetryAfter, maxBackoff)
		}
	}
	s.pushFails++
	return backoff(s.pushFails)
}

// toWire maps a local history row to the cloud's shape. Values go as short
// JSON text (at most 256 characters); a redacted or oversize value is not sent
// at all. The actor is the role, never the staff id or a name.
func toWire(r data.ChangeLogRow) ChangeRow {
	w := ChangeRow{EntryID: r.EntryID, Kind: r.Kind, SettingKey: r.Key, Redacted: r.Redacted,
		Source: "till", Detail: clip(r.Source, 32), GroupID: r.GroupID, Actor: clip(r.ActorRole, 64), At: r.At}
	if r.Origin == data.OriginDefault || r.Origin == data.OriginAdmin || r.Origin == data.OriginCloud {
		w.Source = "default"
	}
	if r.Redacted {
		return w
	}
	enc := func(v string, isDefault bool) (string, bool) {
		if isDefault || v == "" {
			return "", true
		}
		b, _ := json.Marshal(v)
		return string(b), len(b) <= 256
	}
	o, ok1 := enc(r.OldValue, r.OldDefault)
	n, ok2 := enc(r.NewValue, r.NewDefault)
	if !ok1 || !ok2 {
		w.Redacted = true
		return w
	}
	w.Old, w.New = o, n
	return w
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
