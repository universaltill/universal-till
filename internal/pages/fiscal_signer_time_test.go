package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/tetratelabs/wazero/sys"

	"github.com/universaltill/universal-till/internal/plugins"
)

// slowSigner is a signer whose answers come from ask.
func slowSigner(t *testing.T, ask func(context.Context) (json.RawMessage, error)) *cnEnv {
	t.Helper()
	e := newCNEnv(t, nil)
	const id = "com.test.signer"
	if _, err := e.dp.Db.Exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES ('hook-status-slow', ?, ?, 'status', 1)`, id, fiscalProviderStatusAskEvent); err != nil {
		t.Fatal(err)
	}
	h := func(ctx context.Context, _ plugins.Event) (json.RawMessage, error) { return ask(ctx) }
	if _, err := plugins.SharedBus(e.dp.Db).SubscribeWithHandler(context.Background(), id, []string{fiscalSignAskEvent, fiscalProviderStatusAskEvent}, h); err != nil {
		t.Fatal(err)
	}
	return e
}

// ut-docs#8922: a call that its own shorter deadline stopped is "no answer in
// time". The till said "the answer was not what this till expected".
func TestFiscalStatus_AStoppedCallIsATimeout(t *testing.T) {
	killed := func(context.Context) (json.RawMessage, error) {
		return nil, fmt.Errorf("wasm handler: %w", sys.NewExitError(sys.ExitCodeDeadlineExceeded))
	}
	e := slowSigner(t, killed)
	if res := askFiscalProviderStatus(t.Context(), e.dp, fiscalStatusOpTest); res.OK || res.Step != "timeout" {
		t.Errorf("%+v", res)
	}
	if res := askFiscalSign(t.Context(), plugins.SharedBus(e.dp.Db), fiscalSignAskPayload{}); res.Outcome != fiscalSignFailedBackend {
		t.Errorf("a stopped signing call counts as %v", res.Outcome)
	}
}

// A service that wakes up slowly still passes the test.
func TestFiscalStatus_ASlowServicePasses(t *testing.T) {
	e := slowSigner(t, func(ctx context.Context) (json.RawMessage, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5500 * time.Millisecond):
			return json.RawMessage(`{"status":"ok","environments":["sandbox"],"queue_state":"ready"}`), nil
		}
	})
	if res := askFiscalProviderStatus(t.Context(), e.dp, fiscalStatusOpTest); !res.OK {
		t.Errorf("%+v", res)
	}
}
