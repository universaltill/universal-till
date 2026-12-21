package data

import "sync"

// A per-key "setting written" hook (ut-docs#8214, ADR-0260 s3). A consumer
// that holds state bound to one setting's value (an in-memory token) registers
// a drop function for that key; the settings repo runs it from
// invalidateCachedSetting after every write of the key, and the LAN admin
// bundle apply runs it for each settings row it applies. The data layer names
// no key and no vendor: the registration lives with the consumer.

var (
	settingHookMu sync.RWMutex
	settingHooks  = map[string]func(){}
)

// SetSettingWriteHook registers fn to run after any write of key through the
// settings repo (one hook per key; nil clears). fn must not block or do I/O:
// it runs on write paths, some inside a caller's open transaction. SetTx runs
// it before its caller commits, so a rollback still fires it; for a drop
// function that costs at most one extra refetch, never a wrong value.
func SetSettingWriteHook(key string, fn func()) {
	settingHookMu.Lock()
	defer settingHookMu.Unlock()
	if fn == nil {
		delete(settingHooks, key)
		return
	}
	settingHooks[key] = fn
}

func runSettingWriteHook(key string) {
	settingHookMu.RLock()
	fn := settingHooks[key]
	settingHookMu.RUnlock()
	if fn != nil {
		fn()
	}
}
