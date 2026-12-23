package cloudsync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// plugin_event (ADR-0121 section 9, ut-docs#3162, #8637): the cloud addresses
// one event to one installed plugin. Main till only (mainTillOnlyTypes). This
// package only decodes the envelope and carries the opaque payload to the
// injected Hooks.DeliverPluginEvent; it knows no plugin, never reads the
// payload's content and never logs it. The delivery (installed, permission,
// namespace, hook, the ask itself) lives in internal/plugineventdeliver,
// wired from internal/pages.
//
// It rides the generic apply path, so the first result is stored by
// directive id and a re-delivered directive re-posts it without asking the
// plugin again (directive_results.go). A plugin that is not ready is asked
// again, bounded (ErrPluginEventNotReady); nothing is stored meanwhile.

const (
	// pluginEventMaxPayload is ADR-0121 section 9's payload cap.
	pluginEventMaxPayload = 64 << 10
	pluginEventMaxID      = 128
	pluginEventMaxName    = 256
)

// PluginEventDirective is a decoded plugin_event directive. Payload is one
// JSON object, passed to the plugin unchanged.
type PluginEventDirective struct {
	DirectiveID string
	PluginID    string
	Event       string
	Payload     json.RawMessage
}

// ErrPluginEventRetry is what the hook returns for a failure that is the
// till's state, not the directive's (a database read failed): the directive
// stays pending and the cloud delivers it again.
var ErrPluginEventRetry = errors.New("till_busy")

// ErrPluginEventNotReady is what the hook returns (wrapped by
// PluginEventNotReady) when the plugin could not take the event for a reason
// that passes: the call timed out, it had no free call slot, it was not on
// the bus while reloading, or it was switched off for a moment (independent
// review 2026-12-23 A). Nothing was applied and the plugin is idempotent by
// its own ids, so the directive stays pending and is asked again on the next
// tick, at most pluginEventMaxTries times per directive id; then the code is
// posted as the final failure.
var ErrPluginEventNotReady = errors.New("plugin_not_ready")

type pluginEventNotReady struct{ code string }

func (e *pluginEventNotReady) Error() string        { return e.code }
func (e *pluginEventNotReady) Is(target error) bool { return target == ErrPluginEventNotReady }

// PluginEventNotReady is ErrPluginEventNotReady carrying the result code
// posted if the plugin never becomes ready.
func PluginEventNotReady(code string) error { return &pluginEventNotReady{code: code} }

// pluginEventMaxTries bounds the asks per directive id for a plugin that is
// not ready. One ask per tick (tickInterval, 2 minutes) spans about ten
// minutes: enough for a plugin to reload during an update, short enough that
// an event the plugin will never take is answered soon.
const pluginEventMaxTries = 5

// PluginEventTriesPrefix keys a not-ready plugin_event's try count (settings
// key + directive id; value "<tries> <first try, RFC 3339 UTC>"). On the
// database so a restart does not reset the bound; this till's own
// bookkeeping (data.PerTillSettingPrefixes keeps it off the LAN).
const PluginEventTriesPrefix = data.PluginEventTriesSettingPrefix

// statusNotReady is apply's status for a not-ready plugin_event. It never
// leaves this package: resolvePluginEventTries turns it into statusRetry or,
// once the tries run out, "failed".
const statusNotReady = "not_ready"

// resolvePluginEventTries settles a plugin_event apply status (see
// ErrPluginEventNotReady). The till-busy retry is not a try; any final
// outcome clears the mark.
func resolvePluginEventTries(ctx context.Context, settings *data.SettingsRepo, d directive, status string) string {
	if d.Type != "plugin_event" || status == statusRetry {
		return status
	}
	key := PluginEventTriesPrefix + d.ID
	if status != statusNotReady {
		if err := settings.Delete(ctx, key); err != nil {
			logging.L().Warnf("cloudsync: directive %s: clear its tries mark: %v", d.ID, err)
		}
		return status
	}
	now := notYetNow().UTC()
	v, found, err := settings.Get(ctx, key)
	if err != nil {
		// Nothing counted: wait this tick, the next one tries again.
		logging.L().Warnf("cloudsync: directive %s: read its tries mark: %v", d.ID, err)
		return statusRetry
	}
	tries, first := 0, now
	if found {
		if n, t, ok := parsePluginEventTries(v); ok {
			tries, first = n, t
		}
	}
	tries++
	forgetStalePluginEventTries(ctx, settings, now)
	if tries >= pluginEventMaxTries {
		if err := settings.Delete(ctx, key); err != nil {
			logging.L().Warnf("cloudsync: directive %s: clear its tries mark: %v", d.ID, err)
		}
		logging.L().Warnf("cloudsync: directive %s (plugin_event): plugin not ready after %d tries, answered as failed", d.ID, tries)
		return "failed"
	}
	if err := settings.Set(ctx, key, strconv.Itoa(tries)+" "+first.Format(time.RFC3339Nano)); err != nil {
		logging.L().Warnf("cloudsync: directive %s: store its tries mark: %v", d.ID, err)
	}
	logging.L().Infof("cloudsync: directive %s (plugin_event): plugin not ready (try %d of %d), asked again next tick", d.ID, tries, pluginEventMaxTries)
	return statusRetry
}

func parsePluginEventTries(v string) (int, time.Time, bool) {
	n, ts, ok := strings.Cut(v, " ")
	if !ok {
		return 0, time.Time{}, false
	}
	tries, err := strconv.Atoi(n)
	if err != nil || tries < 0 {
		return 0, time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return 0, time.Time{}, false
	}
	return tries, t, true
}

// forgetStalePluginEventTries deletes marks of directives the cloud no longer
// delivers (withdrawn while the plugin was not ready).
func forgetStalePluginEventTries(ctx context.Context, settings *data.SettingsRepo, now time.Time) {
	marks, err := settings.GetByPrefix(ctx, PluginEventTriesPrefix)
	if err != nil {
		return
	}
	for k, v := range marks {
		if _, t, ok := parsePluginEventTries(v); ok && now.Sub(t) < notYetForget {
			continue
		}
		_ = settings.Delete(ctx, k)
	}
}

// pluginEventInvalid is the result message of a malformed directive.
const pluginEventInvalid = "invalid_request"

// decodePluginEvent reads the payload; ok is false for a malformed one.
func decodePluginEvent(d directive) (PluginEventDirective, bool) {
	out := PluginEventDirective{DirectiveID: d.ID}
	str := func(k string, max int) (string, bool) {
		v, isStr := d.Payload[k].(string)
		v = strings.TrimSpace(v)
		return v, isStr && v != "" && len(v) <= max
	}
	var ok bool
	if out.PluginID, ok = str("plugin_id", pluginEventMaxID); !ok {
		return out, false
	}
	if out.Event, ok = str("event", pluginEventMaxName); !ok {
		return out, false
	}
	raw, ok := str("payload", pluginEventMaxPayload)
	if !ok {
		return out, false
	}
	// Exactly one JSON object, nothing after it.
	dec := json.NewDecoder(strings.NewReader(raw))
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil || obj == nil || dec.More() {
		return out, false
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(raw)); err != nil {
		return out, false
	}
	out.Payload = compact.Bytes()
	return out, true
}
