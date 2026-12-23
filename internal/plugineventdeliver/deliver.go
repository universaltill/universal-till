// Package plugineventdeliver delivers one cloud-addressed event to exactly
// one installed plugin (ADR-0121 section 9, ut-docs#3162): the checks, the
// ask, and the answer that becomes the directive's result. It names no
// plugin and no feature, never reads the payload, and puts neither the
// payload nor a plugin's error text in its result or its audit entry.
//
// internal/cloudsync decodes the directive and keeps the first result per
// directive id; internal/pages wires Ports to the plugin runtime.
package plugineventdeliver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"
)

// Result codes: the directive result's message when nothing was applied.
const (
	CodeMainTillRequired   = "main_till_required"
	CodePluginNotInstalled = "plugin_not_installed"
	CodeEventNotAllowed    = "event_not_allowed"
	CodePluginError        = "plugin_error"
)

// MaxAnswerBytes: a plugin's answer is cut to this many bytes.
const MaxAnswerBytes = 512

// Permissions the plugin must hold: the cloud seam's own, and the one every
// delivered event needs.
const (
	PermCloudDirective = "cloud:directive"
	PermEventsReceive  = "events:receive"
)

// ErrRetry: the till could not check (a database read failed). Nothing was
// asked; the directive should stay pending.
var ErrRetry = errors.New("till_busy")

// Event is one event to deliver. Payload is a JSON object, passed unchanged.
type Event struct {
	DirectiveID string
	PluginID    string
	Event       string
	Payload     json.RawMessage
}

// Ports is what delivery needs from the till.
type Ports interface {
	IsReplica(ctx context.Context) (bool, error)
	// PluginActive: installed and switched on.
	PluginActive(ctx context.Context, pluginID string) (bool, error)
	// EventNameAllowed: the name is in the plugin's own event namespace.
	EventNameAllowed(pluginID, event string) bool
	PermissionGranted(ctx context.Context, pluginID, permission string) (bool, error)
	// HasHook: the plugin's installed manifest subscribes to the event.
	HasHook(ctx context.Context, pluginID, event string) (bool, error)
	// Ask runs the event in that one plugin, synchronously and bounded, and
	// returns what it wrote. answered is false when it wrote nothing.
	Ask(ctx context.Context, pluginID, event string, payload json.RawMessage) (raw []byte, answered bool, err error)
	// Audit records plugin id, event name and result. Never the payload.
	Audit(ctx context.Context, pluginID, event, result string)
}

type refusal string

func (r refusal) Error() string { return string(r) }

// Deliver checks and delivers e. It returns the plugin's answer as compact
// JSON (cut to MaxAnswerBytes), or an error whose text is one of the codes
// above, or ErrRetry.
func Deliver(ctx context.Context, p Ports, e Event) (string, error) {
	code, err := check(ctx, p, e)
	if err != nil {
		return "", ErrRetry
	}
	if code != "" {
		p.Audit(ctx, e.PluginID, e.Event, code)
		return "", refusal(code)
	}
	raw, answered, err := p.Ask(ctx, e.PluginID, e.Event, e.Payload)
	var answer bytes.Buffer
	if err != nil || !answered || len(bytes.TrimSpace(raw)) == 0 || json.Compact(&answer, raw) != nil {
		p.Audit(ctx, e.PluginID, e.Event, CodePluginError)
		return "", refusal(CodePluginError)
	}
	p.Audit(ctx, e.PluginID, e.Event, "applied")
	return cut(answer.String(), MaxAnswerBytes), nil
}

// check returns the refusal code ("" = deliver), or an error when the till
// could not tell.
func check(ctx context.Context, p Ports, e Event) (string, error) {
	replica, err := p.IsReplica(ctx)
	if err != nil {
		return "", err
	}
	if replica {
		return CodeMainTillRequired, nil
	}
	active, err := p.PluginActive(ctx, e.PluginID)
	if err != nil {
		return "", err
	}
	if !active {
		return CodePluginNotInstalled, nil
	}
	if !p.EventNameAllowed(e.PluginID, e.Event) {
		return CodeEventNotAllowed, nil
	}
	for _, perm := range []string{PermCloudDirective, PermEventsReceive} {
		granted, err := p.PermissionGranted(ctx, e.PluginID, perm)
		if err != nil {
			return "", err
		}
		if !granted {
			return CodeEventNotAllowed, nil
		}
	}
	hook, err := p.HasHook(ctx, e.PluginID, e.Event)
	if err != nil {
		return "", err
	}
	if !hook {
		return CodeEventNotAllowed, nil
	}
	return "", nil
}

// cut shortens s to at most max bytes without splitting a character.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
