package plugins

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
)

// dryAskTimeout bounds the one ask of the dry run. The ask itself keeps its
// event-class deadline (2s for a tax.rate.ask). It does NOT cover the module
// compile (~10 s cold on a Pi 4): that is bounded only by the caller's ctx, so
// setup's 5 s attempt abandons it and the unbounded retry lets a slow till
// finish it (ut-docs#7682).
const dryAskTimeout = 15 * time.Second

// DryAskWasm loads the wasm module at wasmPath in a private, UNREGISTERED
// sandbox, sends it one ask of eventType with payload, and returns its raw
// answer (empty = it declined). The sandbox is a fresh WasmRuntime that is
// never Synced onto the shared event bus: the module subscribes to nothing,
// no handler is registered, no install or broken-state row is touched, and
// the runtime is closed before returning. It is the first-load check of
// ADR-0172 §3: a module that cannot load, traps, or times out returns an
// error, and the caller persists and activates nothing.
//
// db is only the host-function backing store (settings_get and friends for
// a plugin id that is not installed yet, so a fresh plugin sees its
// defaults); the dry run writes nothing of its own.
func DryAskWasm(ctx context.Context, db *sql.DB, pluginID, version, wasmPath, eventType string, payload any) (json.RawMessage, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode dry ask payload: %w", err)
	}
	w := NewWasmRuntime(filepath.Dir(wasmPath))
	w.mu.Lock()
	w.db = db
	w.mu.Unlock()
	loadFailed := true
	defer func() {
		closeCtx := context.WithoutCancel(ctx)
		w.mu.Lock()
		rt := w.rt
		w.mu.Unlock()
		if !loadFailed {
			_ = rt.Close(closeCtx)
			return
		}
		// An abandoned compile may still be running in rt: closing the engine
		// under it would race. Close once it ends (ut-docs#7682).
		go func() {
			defer logging.RecoverAndLog("plugins.dryask.close")
			w.abandoned.Wait()
			_ = rt.Close(closeCtx)
		}()
	}()

	// The compile is bounded by the caller's ctx only; dryAskTimeout starts
	// after it (see its comment).
	if err := w.load(ctx, pluginID, version, wasmPath); err != nil {
		return nil, fmt.Errorf("load module: %w", err)
	}
	loadFailed = false
	ctx, cancel := context.WithTimeout(ctx, dryAskTimeout)
	defer cancel()
	return w.HandleEvent(ctx, pluginID, Event{
		ID:        "first-load-check",
		Type:      eventType,
		Timestamp: time.Now(),
		Payload:   body,
	})
}
