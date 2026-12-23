package cloudsync

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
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
// plugin again (directive_results.go).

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
