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
// its own ids, so the directive stays pending and is asked again on a later
// tick, at most once per pluginEventRetrySpacing. The code is posted as the
// final failure only once the event was asked pluginEventMaxTries times AND
// its time seen reached pluginEventMinWait (see the constants below).
var ErrPluginEventNotReady = errors.New("plugin_not_ready")

type pluginEventNotReady struct{ code string }

func (e *pluginEventNotReady) Error() string        { return e.code }
func (e *pluginEventNotReady) Is(target error) bool { return target == ErrPluginEventNotReady }

// PluginEventNotReady is ErrPluginEventNotReady carrying the result code
// posted if the plugin never becomes ready.
func PluginEventNotReady(code string) error { return &pluginEventNotReady{code: code} }

// A plugin that is not ready is asked again, bounded by time, not by ticks
// (independent review I1: every CloudSyncNow kick runs a tick, so a tick
// count burns out in a minute during an update):
//
//   - pluginEventRetrySpacing: a not-ready directive is asked at most once
//     per this; ticks in between skip it.
//   - It is answered failed only once BOTH pluginEventMaxTries asks were made
//     AND its time seen reached pluginEventMinWait. Time seen is the sum of
//     the gaps between this till's own asks, each capped at
//     pluginEventGapCap and a backwards gap counting nothing, so a clock
//     change neither ends an event early nor stalls it. Asked every minute,
//     that is 121 asks over 2 hours; never fewer than 13 asks (12 full
//     gaps).
//
// pluginEventMinWait must not be shorter than the longest time a cloud event
// can still be answered usefully: the cloud's request lifetime is 2 hours.
// The plugin is idempotent per event, so asking again is safe, also after a
// timed-out ask it had already committed (asking again repairs that).
const (
	pluginEventMaxTries     = 5
	pluginEventRetrySpacing = time.Minute
	pluginEventMinWait      = 2 * time.Hour
	// pluginEventGapCap caps how much of one gap between asks counts toward
	// pluginEventMinWait (review S2): the time is what this till saw pass
	// between its own asks, so a clock that jumps forward (a boot with an
	// old clock, then NTP) cannot make an event final at once.
	pluginEventGapCap = 10 * time.Minute
)

// PluginEventTriesPrefix keys a not-ready plugin_event's try count (settings
// key + directive id; value "<tries> <first try> <last try> <time seen>",
// times RFC 3339 UTC, time seen a Go duration; older two- and three-field
// values read as no time seen, so they never end early). On the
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
	m := pluginEventMark{first: now, last: now}
	if found {
		if pm, ok := parsePluginEventMark(v); ok {
			m = pm
		}
	}
	m = m.ask(now)
	if m.tries >= pluginEventMaxTries && m.seen >= pluginEventMinWait {
		if err := settings.Delete(ctx, key); err != nil {
			logging.L().Warnf("cloudsync: directive %s: clear its tries mark: %v", d.ID, err)
		}
		logging.L().Warnf("cloudsync: directive %s (plugin_event): plugin not ready after %d tries over %s, answered as failed", d.ID, m.tries, m.seen.Round(time.Second))
		return "failed"
	}
	if err := settings.Set(ctx, key, m.String()); err != nil {
		logging.L().Warnf("cloudsync: directive %s: store its tries mark: %v", d.ID, err)
	}
	logging.L().Infof("cloudsync: directive %s (plugin_event): plugin not ready (try %d), asked again in %s or later", d.ID, m.tries, pluginEventRetrySpacing)
	return statusRetry
}

// pluginEventWaits reports whether a plugin_event must not be asked in this
// tick: its plugin already answered not ready earlier in this tick (I2: each
// ask may block 15 s), or its last not-ready ask is within
// pluginEventRetrySpacing (I1). Its mark is untouched; it stays pending.
func pluginEventWaits(ctx context.Context, settings *data.SettingsRepo, d directive, applied *appliedKinds) bool {
	if d.Type != "plugin_event" {
		return false
	}
	if ev, ok := decodePluginEvent(d); ok && applied.notReadyPlugins[ev.PluginID] {
		return true
	}
	v, found, err := settings.Get(ctx, PluginEventTriesPrefix+d.ID)
	if err != nil || !found {
		return false
	}
	m, ok := parsePluginEventMark(v)
	if !ok {
		return false
	}
	// A last ask after now (the clock was set back) does not hold it back.
	gap := notYetNow().UTC().Sub(m.last)
	return gap >= 0 && gap < pluginEventRetrySpacing
}

// notePluginNotReady records, for the rest of this tick, that d's plugin
// answered not ready (pluginEventWaits).
func notePluginNotReady(d directive, applied *appliedKinds) {
	ev, ok := decodePluginEvent(d)
	if !ok {
		return
	}
	if applied.notReadyPlugins == nil {
		applied.notReadyPlugins = map[string]bool{}
	}
	applied.notReadyPlugins[ev.PluginID] = true
}

// pluginEventMark is a not-ready plugin_event's tries mark.
type pluginEventMark struct {
	tries       int
	first, last time.Time
	// seen: time this till saw pass between its asks, each gap capped at
	// pluginEventGapCap (review S2).
	seen time.Duration
}

// ask records one more not-ready ask at now. A gap that runs backwards
// (the clock was set back) counts nothing, and a first or last ask after
// now is moved to now.
func (m pluginEventMark) ask(now time.Time) pluginEventMark {
	if m.tries > 0 {
		if gap := now.Sub(m.last); gap > 0 {
			m.seen += min(gap, pluginEventGapCap)
		}
	}
	m.tries++
	if m.first.After(now) {
		m.first = now
	}
	m.last = now
	return m
}

func (m pluginEventMark) String() string {
	return strconv.Itoa(m.tries) + " " + m.first.Format(time.RFC3339Nano) + " " + m.last.Format(time.RFC3339Nano) + " " + m.seen.String()
}

// parsePluginEventMark reads a tries mark of two, three or four fields.
func parsePluginEventMark(v string) (pluginEventMark, bool) {
	f := strings.Fields(v)
	if len(f) < 2 || len(f) > 4 {
		return pluginEventMark{}, false
	}
	var m pluginEventMark
	var err error
	if m.tries, err = strconv.Atoi(f[0]); err != nil || m.tries < 0 {
		return pluginEventMark{}, false
	}
	if m.first, err = time.Parse(time.RFC3339Nano, f[1]); err != nil {
		return pluginEventMark{}, false
	}
	m.last = m.first
	if len(f) >= 3 {
		if m.last, err = time.Parse(time.RFC3339Nano, f[2]); err != nil {
			return pluginEventMark{}, false
		}
	}
	if len(f) == 4 {
		if m.seen, err = time.ParseDuration(f[3]); err != nil || m.seen < 0 {
			return pluginEventMark{}, false
		}
	}
	return m, true
}

// forgetStalePluginEventTries drops tries marks whose last ask is
// notYetForget (a week) or more away from now, either way: marks of
// directives the cloud withdrew while the plugin was not ready. Tick runs it
// once per check-in, also when no event is not ready.
func forgetStalePluginEventTries(ctx context.Context, settings *data.SettingsRepo, now time.Time) {
	marks, err := settings.GetByPrefix(ctx, PluginEventTriesPrefix)
	if err != nil {
		return
	}
	for k, v := range marks {
		// A mark far in the future (the clock was set back) is judged by
		// its distance too.
		if m, ok := parsePluginEventMark(v); ok && now.Sub(m.last).Abs() < notYetForget {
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
