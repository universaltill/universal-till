package enroll

// A replica whose own self-heal cannot work (no usable approval key, or the
// key is in quarantine) recovers through its main till (ut-docs#7460, ADR-0222
// approval item 5, contract section 9).
//
// The replica asks the main till on the LAN (POST /api/sync/cloud-device with
// "recover": true); the main till has the cloud mint a one-time recover code
// for this device; the replica redeems it with the cloud over TLS and keeps
// its SAME device id and store. No credential crosses the LAN. This file never
// registers, pairs, vouches or writes a registration marker (applyVouch is not
// called): the only write is adoptOwnCredential after the cloud's 200. Every
// refusal leaves marketplace.* and till_identity.* untouched. No token, code or
// key is logged. Nothing here runs on a request goroutine.

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/logging"
)

// replicaRecoverEvery is the least time between two asks of the main till.
// Not persisted on purpose: a failed attempt writes no setting.
const replicaRecoverEvery = time.Hour

// ReplicaRecoverDeps is what the replica recover loop needs.
type ReplicaRecoverDeps struct {
	Cfg *config.Config
	KV  Settings
	// Eligible reports whether the heal state calls for this path
	// (needs_person/cannot_prove, waiting/key_quarantined); supplied by pages.
	Eligible func() bool
	// OnRecovered runs after the cloud handed out the new credential.
	OnRecovered func(context.Context)
	Now         func() time.Time
	Pause       func(context.Context, time.Duration)
}

type replicaRecoverer struct {
	d       ReplicaRecoverDeps
	lastAsk time.Time
}

func newReplicaRecoverer(d ReplicaRecoverDeps) *replicaRecoverer {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Pause == nil {
		d.Pause = func(ctx context.Context, wait time.Duration) {
			t := time.NewTimer(wait)
			defer t.Stop()
			select {
			case <-ctx.Done():
			case <-t.C:
			}
		}
	}
	return &replicaRecoverer{d: d}
}

// StartReplicaRecover starts the loop, joined by wg, and returns kick: a
// non-blocking nudge (the heal engine calls it on a state change).
func StartReplicaRecover(ctx context.Context, d ReplicaRecoverDeps, wg *sync.WaitGroup) (kick func()) {
	return startReplicaRecoverer(ctx, newReplicaRecoverer(d), wg)
}

func startReplicaRecoverer(ctx context.Context, r *replicaRecoverer, wg *sync.WaitGroup) func() {
	wake := make(chan struct{}, 1)
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("enroll.replicaRecover")
		defer wg.Done()
		tick := time.NewTicker(replicaRecoverEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-tick.C:
			}
			r.attempt(ctx)
		}
	}()
	return func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

// ready reports whether every precondition holds (local reads only).
func (r *replicaRecoverer) ready(ctx context.Context) (bool, string, string, string) {
	if r.d.Eligible == nil || !r.d.Eligible() {
		return false, "", "", ""
	}
	if !isReplica(ctx, r.d.KV) {
		return false, "", "", ""
	}
	if b, _, _ := r.d.KV.Get(ctx, keySyncBearer); strings.TrimSpace(b) == "" {
		return false, "", "", ""
	}
	mu.RLock()
	token, storeID, deviceID := cur.Token, cur.StoreID, cur.DeviceID
	pinned := tokenExplicit || explicitConfigured || deviceIDExplicit || storeIDExplicit
	mu.RUnlock()
	if token == "" || storeID == "" || deviceID == "" || pinned {
		return false, "", "", ""
	}
	if Stopped(ctx, r.d.KV) || r.d.Cfg == nil || r.d.Cfg.Demo || r.d.Cfg.NeverRegister {
		return false, "", "", ""
	}
	return true, storeID, deviceID, token
}

// attempt runs one ask when every precondition holds and the last ask is an
// hour old.
func (r *replicaRecoverer) attempt(ctx context.Context) {
	ok, storeID, deviceID, _ := r.ready(ctx)
	if !ok {
		return
	}
	now := r.d.Now()
	first := r.lastAsk.IsZero()
	if !first && now.Sub(r.lastAsk) < replicaRecoverEvery {
		return
	}
	r.lastAsk = now
	if first {
		r.d.Pause(ctx, time.Duration(rand.Int64N(int64(60*time.Second)))) // 0-60 s jitter
		if ctx.Err() != nil {
			return
		}
		if ok, _, _, _ = r.ready(ctx); !ok {
			return
		}
	}
	log := logging.L()
	v, err := primarySource{kv: r.d.KV}.requestVouch(ctx, deviceID, buildinfo.Version, true)
	if err != nil {
		log.Infof("enrolment: this replica could not get a recover code from the main till: %s", describeAskError(err))
		return
	}
	switch {
	case v.RedeemCode == "":
		log.Infof("enrolment: the main till has no recover code for this replica")
		return
	case v.DeviceID != deviceID || v.StoreID == "" || v.StoreID != storeID:
		log.Warnf("enrolment: the main till's recover answer names another store or device; not redeeming")
		return
	case !validRedeemCode(v.RedeemCode):
		log.Warnf("enrolment: ignored a malformed recover code from the main till (length %d)", len(v.RedeemCode))
		return
	case !isReplica(ctx, r.d.KV): // ut-docs#2753: promoted meanwhile
		return
	}
	endpoint := strings.TrimSpace(Effective(r.d.Cfg).Marketplace.EndpointURL)
	if endpoint == "" {
		return
	}
	token, err := postRedeem(ctx, endpoint, storeID, deviceID, v.RedeemCode)
	if err != nil {
		log.Infof("enrolment: redeeming the recover code was refused: %v", err)
		return
	}
	// A promote during the network call stops the adoption too.
	if !isReplica(ctx, r.d.KV) {
		return
	}
	mu.RLock()
	current := cur.Token
	mu.RUnlock()
	if token == current {
		return
	}
	if !adoptOwnCredential(ctx, r.d.KV, token, "") {
		return
	}
	log.Infof("enrolment: this replica got its cloud credential back through the main till (device %s)", deviceID)
	if r.d.OnRecovered != nil {
		r.d.OnRecovered(ctx)
	}
}

// describeAskError is the status and error code of a main-till refusal, never
// its body or any text a hostile main till could shape.
func describeAskError(err error) string {
	var he *primaryHTTPError
	switch {
	case errors.Is(err, errPrimaryUnsupported):
		return "the main till does not support it (older version)"
	case errors.As(err, &he):
		var env struct {
			Error string `json:"error"`
		}
		code := "(no error code)"
		if json.Unmarshal([]byte(he.Body), &env) == nil && redeemErrCodeRe.MatchString(env.Error) {
			code = env.Error
		}
		return "the main till answered " + strconv.Itoa(he.Status) + " " + code
	default:
		return "the main till could not be reached"
	}
}
