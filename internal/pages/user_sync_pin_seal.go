package pages

import (
	"context"
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Additional-till side of the sealed new PIN (ut-docs#7417, ADR-0115 §1
// amendment 2026-12-05; contract §9). With the mirrored
// users.apply_pin_recheck on, a till whose link to the main till is pinned
// TLS and that holds the main till's directive public key seals the new
// PIN to it and sends pin_sealed next to pin_hash, so the main till can
// re-check uniqueness against its own users. Any problem getting or using
// the key sends the hash only, exactly as before.

// userSyncSealedTimeout bounds a sealed set_pin: the main till runs N+1
// PBKDF2 verifications (ADR amendment pt 9).
const userSyncSealedTimeout = 30 * time.Second

// userSyncSealedClient is userSyncProxyClient with that longer bound.
var userSyncSealedClient = lantls.NewPeerClient(userSyncSealedTimeout)

// lanPINKeyCache caches the main till's directive public key per (primary
// URL, TLS pin): a key or pin change is a different target.
type lanPINKeyCache struct {
	mu     sync.Mutex
	target string
	pub    *ecdh.PublicKey
}

var lanPINKeys lanPINKeyCache

func (c *lanPINKeyCache) drop() {
	c.mu.Lock()
	c.target, c.pub = "", nil
	c.mu.Unlock()
}

// get returns the cached key, or fetches GET /api/sync/directive-key over
// pinned TLS. ok is false on any failure (an older main till's 401/404, a
// replica's 409, 503, no pinned TLS, a bad body, a kid that is not the
// key's): the caller then sends the hash only. Never logs the key.
func (c *lanPINKeyCache) get(ctx context.Context, d *common.Deps) (*ecdh.PublicKey, bool) {
	base, bearer, ok := replicaSyncTarget(ctx, d)
	if !ok {
		return nil, false
	}
	pin, _, _ := d.Settings.Get(ctx, discovery.PrimaryCertPinSettingKey)
	target := base + "|" + strings.TrimSpace(pin)

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pub != nil && c.target == target {
		return c.pub, true
	}
	req, err := http.NewRequestWithContext(lantls.WithTLSRequired(ctx), http.MethodGet, base+"/api/sync/directive-key", nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := userSyncProxyClient.Do(req)
	if err != nil {
		logging.L().Infof("user sync: main till's directive key not fetched (%v): the PIN goes as a hash only", err)
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logging.L().Infof("user sync: main till answered %s for its directive key: the PIN goes as a hash only", resp.Status)
		return nil, false
	}
	var env struct {
		Data struct {
			KID       string `json:"kid"`
			PublicKey string `json:"public_key"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&env) != nil {
		logging.L().Infof("user sync: unusable directive key answer: the PIN goes as a hash only")
		return nil, false
	}
	pub, err := directivekey.ParsePublic(env.Data.KID, env.Data.PublicKey)
	if err != nil {
		logging.L().Infof("user sync: main till's directive key does not parse: the PIN goes as a hash only")
		return nil, false
	}
	c.target, c.pub = target, pub
	logging.L().Infof("user sync: fetched the main till's directive key (kid %s)", env.Data.KID)
	return pub, true
}

// userWriteThroughPIN is userWriteThrough for a set_pin whose new PIN's
// plaintext is in hand: with users.apply_pin_recheck on (the mirrored
// value), a pinned link, sync.till_id and the main till's key it also sends
// pin_sealed, over pinned TLS only. Otherwise it is exactly
// userWriteThrough. A pin_key_unknown refusal drops the cached key, fetches
// it again and retries once.
func userWriteThroughPIN(ctx context.Context, d *common.Deps, repo *data.AuthRepo, in syncUserApplyRequest, pin string) (data.UserRow, error) {
	tillID := ""
	if d.Settings != nil {
		tillID, _, _ = d.Settings.Get(ctx, "sync.till_id")
		tillID = strings.TrimSpace(tillID)
	}
	if in.Op != "set_pin" || pin == "" || tillID == "" || !d.UserApplyPINRecheck(ctx) || !lantls.PeerPinned(ctx) {
		return userWriteThrough(ctx, d, repo, in)
	}
	for attempt := 0; ; attempt++ {
		pub, ok := lanPINKeys.get(ctx, d)
		if !ok {
			return userWriteThrough(ctx, d, repo, in)
		}
		sealed, err := directivekey.SealTo(pub, directivekey.LANPINInfo, directivekey.LANPINAAD(tillID, "set_pin", in.UserID), []byte(pin))
		if err != nil {
			logging.L().Infof("user sync: could not seal the PIN: it goes as a hash only")
			return userWriteThrough(ctx, d, repo, in)
		}
		in.PinSealed = sealed
		u, err := userWriteThroughWith(lantls.WithTLSRequired(ctx), d, repo, userSyncSealedClient, in)
		var se *errUserSync
		if attempt == 0 && errors.As(err, &se) && se.Code == pinCodeKeyUnknown {
			lanPINKeys.drop()
			continue
		}
		return u, err
	}
}
