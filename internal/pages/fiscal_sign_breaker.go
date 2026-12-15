package pages

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Signing circuit breaker + owner switch (owner order 2026-12-10; ADR-0044 D1
// family). Two reasons to skip the signer ask for a sale, both ending in the
// same unsigned-and-declared path a known-offline tender takes:
//
//   - the breaker: fiscalBreakerThreshold failed asks in a row (budget
//     expiry, or the backend declared unreachable) open it, so a
//     down provider costs no fiscalSignAskBudget per sale. A background probe
//     (the signer's own status "test", the owner-fired seam) closes it again
//     by itself when the provider answers; nothing is retried per sale.
//   - the switch: the owner can turn signing off and on by hand (setting
//     fiscalSigningSwitchKey).
//
// Nothing here ever signs a sale late (ADR-0056, the vendors forbid it): a
// skipped sale is a permanent, declared gap, exactly as before.
const (
	// fiscalBreakerThreshold is how many failed asks in a row open the breaker.
	fiscalBreakerThreshold = 3

	// fiscalSigningSwitchKey holds fiscalSigningSwitchOff while the owner has
	// switched signing off; empty (or any other value) means on.
	fiscalSigningSwitchKey = "fiscal.signing_switch"
	fiscalSigningSwitchOff = "off"

	fiscalBreakerReasonOpen   = "signing circuit open: the signer failed repeatedly, dispatch skipped without contacting it"
	fiscalBreakerReasonSwitch = "signing switched off by the owner: dispatch skipped without contacting the signer"
)

// fiscalBreakerProbeEvery is how often the open breaker probes the signer.
var fiscalBreakerProbeEvery = 30 * time.Second

// fiscalBreakerApplies is the one gate for the breaker AND the owner switch
// (test seam): only where the provider screen exists and can show and undo the
// pause, i.e. fiscalRecoverReachable (flag, market, fiskaltrust active, main
// till, a status-ask signer). Anywhere else the till behaves exactly as before.
var fiscalBreakerApplies = fiscalRecoverReachable

// fiscalBreakerProbe asks the active signer whether it is healthy again
// (test seam). busy means the owner's own Test/Recover holds the signer: no
// verdict, try again next time.
var fiscalBreakerProbe = probeFiscalSigner

// probeFiscalSigner is the breaker's own light status "test": it never waits
// for, nor blocks, the owner's Test/Recover buttons (it yields when they hold
// the lock), runs no network diagnosis and records no "last test" result.
func probeFiscalSigner(ctx context.Context, d *common.Deps) (ok, busy bool) {
	signer, found := fiscalStatusSigner(ctx, d)
	if !found {
		return false, false
	}
	if !fiscalStatusBusy.TryLock() {
		return false, true
	}
	defer fiscalStatusBusy.Unlock()
	askCtx, cancel := context.WithTimeout(ctx, fiscalProviderStatusBudget)
	defer cancel()
	raw, answered, err := plugins.SharedBus(d.Db).AskPlugin(askCtx, signer, fiscalProviderStatusAskEvent, map[string]string{"op": fiscalStatusOpTest})
	if err != nil || !answered || len(raw) > fiscalProviderStatusMaxAnswer {
		return false, false
	}
	var in rawProviderStatus
	if json.Unmarshal(raw, &in) != nil {
		return false, false
	}
	return in.Status == "ok", false
}

type fiscalSigningBreaker struct {
	mu      sync.Mutex
	fails   int
	open    bool
	since   time.Time
	probing bool
}

// fiscalSignBreakers holds one breaker per till (*common.Deps): a till has one
// signing backend, and a process has one Deps, so production has exactly one.
var fiscalSignBreakers sync.Map

func fiscalBreakerFor(d *common.Deps) *fiscalSigningBreaker {
	if b, ok := fiscalSignBreakers.Load(d); ok {
		return b.(*fiscalSigningBreaker)
	}
	b, _ := fiscalSignBreakers.LoadOrStore(d, &fiscalSigningBreaker{})
	return b.(*fiscalSigningBreaker)
}

func (b *fiscalSigningBreaker) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fails, b.open, b.since = 0, false, time.Time{}
}

// isOpen reports whether the breaker is open and since when.
func (b *fiscalSigningBreaker) isOpen() (bool, time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.open, b.since
}

// recordFailure counts one failed ask and reports whether it just opened the
// breaker.
func (b *fiscalSigningBreaker) recordFailure() (opened bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fails++
	if !b.open && b.fails >= fiscalBreakerThreshold {
		b.open, b.since = true, time.Now().UTC()
		return true
	}
	return false
}

// recordSuccess clears the count (an approval proves the signer works).
func (b *fiscalSigningBreaker) recordSuccess() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fails = 0
}

// startProbe starts the single background probe loop, if none runs. The
// interval and probe function are captured here, so the goroutine reads no
// package state. It ends, under the lock, when the breaker was closed
// elsewhere, when the breaker stops applying (flag off, provider changed), or
// when a probe succeeds.
func (b *fiscalSigningBreaker) startProbe(d *common.Deps) {
	b.mu.Lock()
	if b.probing {
		b.mu.Unlock()
		return
	}
	b.probing = true
	b.mu.Unlock()
	every, probe, applies := fiscalBreakerProbeEvery, fiscalBreakerProbe, fiscalBreakerApplies
	go func() {
		defer logging.RecoverAndLog("pages.fiscalBreakerProbe")
		for {
			time.Sleep(every)
			b.mu.Lock()
			if !b.open {
				b.probing = false
				b.mu.Unlock()
				return
			}
			b.mu.Unlock()
			ctx := context.Background()
			if !applies(ctx, d) {
				b.mu.Lock()
				b.fails, b.open, b.since, b.probing = 0, false, time.Time{}, false
				b.mu.Unlock()
				recordSigningOutageClose(d)
				return
			}
			if ok, _ := probe(ctx, d); ok {
				b.mu.Lock()
				b.fails, b.open, b.since, b.probing = 0, false, time.Time{}, false
				b.mu.Unlock()
				recordSigningOutageClose(d)
				logging.L().Infof("fiscal signing: the signer answers again, circuit closed, signing resumes")
				return
			}
		}
	}()
}

// fiscalSigningSkip reports whether the signer ask is skipped for this sale
// by the owner's switch or the open breaker, with the journal reason.
func fiscalSigningSkip(ctx context.Context, d *common.Deps) (bool, string) {
	if d == nil || !fiscalBreakerApplies(ctx, d) {
		return false, ""
	}
	if d.Settings != nil {
		if v, _, err := d.Settings.Get(ctx, fiscalSigningSwitchKey); err == nil && v == fiscalSigningSwitchOff {
			return true, fiscalBreakerReasonSwitch
		}
	}
	if open, _ := fiscalBreakerFor(d).isOpen(); open {
		return true, fiscalBreakerReasonOpen
	}
	return false, ""
}

// noteFiscalSignResult feeds one real ask's outcome to the breaker. Only a
// failed ask counts against it; an approval resets the count; a clean decline
// a sale-specific refusal or an unusable answer says nothing about the backend.
func noteFiscalSignResult(ctx context.Context, d *common.Deps, res fiscalSignResult) {
	if d == nil || !fiscalBreakerApplies(ctx, d) {
		return
	}
	switch res.Outcome {
	case fiscalSignApproved:
		fiscalBreakerFor(d).recordSuccess()
	case fiscalSignFailedBackend:
		// Only backend-level failures (budget expiry, backend declared
		// unreachable). One sale's unusable answer says nothing about the backend.
		b := fiscalBreakerFor(d)
		if b.recordFailure() {
			logging.L().Warnf("fiscal signing: %d failed asks in a row, circuit open: signing skipped until the signer answers a probe (every %s)", fiscalBreakerThreshold, fiscalBreakerProbeEvery)
			recordSigningOutageOpen(d, signingOutageReasonBreaker)
			b.startProbe(d)
		}
	}
}

// fiscalBreakerOpen reports whether the breaker is open on this till (for the
// provider screen).
func fiscalBreakerOpen(d *common.Deps) bool {
	open, _ := fiscalBreakerFor(d).isOpen()
	return open
}
