package pages

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// seamHooks adds hooks to the test card plugin seedCardPluginWithAnswerFunc
// installs (entry "demopay"), one handler per suffix of payment.demopay.*, and
// records every call. A handler returns the plugin's stdout, or an error.
type seamHooks struct {
	mu    sync.Mutex
	calls map[string][]map[string]any
}

type seamAnswer func(payload map[string]any) (string, error)

var errSeamDown = errors.New("provider unreachable")

func addSeamHooks(t *testing.T, dp *common.Deps, hooks map[string]seamAnswer) *seamHooks {
	t.Helper()
	return addSeamHooksFor(t, dp, "com.universaltill.payment-demo", "demopay", hooks)
}

func addSeamHooksFor(t *testing.T, dp *common.Deps, pluginID, method string, hooks map[string]seamAnswer) *seamHooks {
	t.Helper()
	s := &seamHooks{calls: map[string][]map[string]any{}}
	bus := plugins.SharedBus(dp.Db)
	for suffix, answer := range hooks {
		event := "payment." + method + "." + suffix
		if _, err := dp.Db.Exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES (?, ?, ?, ?, 1)`,
			"seam-"+method+suffix, pluginID, event, "handle_"+suffix); err != nil {
			t.Fatal(err)
		}
		bus.SetEventMode(event, plugins.Blocking)
		if _, err := bus.SubscribeWithHandler(context.Background(), pluginID, []string{event},
			func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
				p := map[string]any{}
				_ = json.Unmarshal(ev.Payload, &p)
				p["_event_id"] = ev.ID
				s.mu.Lock()
				s.calls[suffix] = append(s.calls[suffix], p)
				s.mu.Unlock()
				out, err := answer(p)
				if err != nil {
					return nil, err
				}
				return json.RawMessage(out), nil
			}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func (s *seamHooks) of(suffix string) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.calls[suffix]...)
}

func seamSays(out string) seamAnswer {
	return func(map[string]any) (string, error) { return out, nil }
}
