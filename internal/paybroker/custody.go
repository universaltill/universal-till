package paybroker

import "sync"

// Custody of a provider's credential. For most providers the till pulls a
// short-lived token from the cloud. For a "relay" provider (declared by its
// plugin, never named here) the cloud keeps the credential and relays the
// calls: the till holds and pulls no token, so its health is the state of the
// pairing the cloud reports, not the outcome of a token pull.

var (
	custodyMu     sync.RWMutex
	custodySource func(provider string) string
	relayState    = map[string]string{} // provider -> last install state seen on a status; bounded by MaxProviderSlots
)

// SetCustodySource installs how a provider's custody ("relay" or "") is read
// (nil = every provider pulls a token).
func SetCustodySource(fn func(provider string) string) {
	custodyMu.Lock()
	defer custodyMu.Unlock()
	custodySource = fn
}

// IsRelay reports whether provider's credential stays in the cloud.
func IsRelay(provider string) bool {
	custodyMu.RLock()
	fn := custodySource
	custodyMu.RUnlock()
	return fn != nil && ValidProvider(provider) && fn(provider) == "relay"
}

// noteRelayInstall remembers the pairing state a status answered, for relay providers.
func noteRelayInstall(provider, installState string) {
	if installState == "" || !IsRelay(provider) {
		return
	}
	custodyMu.Lock()
	defer custodyMu.Unlock()
	if _, ok := relayState[provider]; !ok && len(relayState) >= MaxProviderSlots {
		return
	}
	relayState[provider] = installState
}

// relayHealth: held = the cloud says the pairing is connected; failure
// "refused" = the pairing was revoked or lost (needs_reconnect). Never a token.
func relayHealth(provider string) Health {
	custodyMu.RLock()
	st := relayState[provider]
	custodyMu.RUnlock()
	h := Health{Held: st == "connected"}
	if st == "needs_reconnect" || st == "mode_mismatch" {
		h.Failure = FailureRefused
	}
	return h
}
