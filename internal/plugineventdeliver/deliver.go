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
)

// Result codes: the directive result's message when nothing was applied.
const (
	CodeMainTillRequired   = "main_till_required"
	CodePluginNotInstalled = "plugin_not_installed"
	CodeEventNotAllowed    = "event_not_allowed"
	CodePluginError        = "plugin_error"
)

// MaxAnswerBytes: the longest answer passed on. A longer one is never cut
// (a cut can make invalid JSON): the result is MsgReplyTooLong instead.
const MaxAnswerBytes = 512

// MsgReplyTooLong is the failure message for an answer over MaxAnswerBytes:
// fixed, short, and free of plugin content.
const MsgReplyTooLong = CodePluginError + ": reply too long"

// Permissions the plugin must hold: the cloud seam's own, and the one every
// delivered event needs.
const (
	PermCloudDirective = "cloud:directive"
	PermEventsReceive  = "events:receive"
)

// ErrRetry: the till could not check (a database read failed). Nothing was
// asked; the directive should stay pending.
var ErrRetry = errors.New("till_busy")

// ErrNotReady: the plugin is in a state that passes (independent review
// 2026-12-23 A): the call timed out, it had no free call slot, it is not on
// the bus (reloading during an update), or it is switched off for a moment.
// Nothing was applied, and the plugin is idempotent by its own ids, so the
// caller may ask again later; internal/cloudsync bounds how often. A Ports
// method wraps it for such a state; Deliver returns it as a *NotReadyError
// whose text is the code to post once the tries run out.
var ErrNotReady = errors.New("plugin_not_ready")

// NotReadyError is Deliver's ErrNotReady: Code is the result code the
// directive gets if the plugin never becomes ready.
type NotReadyError struct{ Code string }

func (e *NotReadyError) Error() string        { return e.Code }
func (e *NotReadyError) Is(target error) bool { return target == ErrNotReady }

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
	// FirstParty: the plugin's installed release verifies now as a release
	// of Universal Till's own (the gate cloud_snapshot_put uses). Only such
	// a plugin receives a cloud event (independent review 2026-12-23 B).
	// An error: it could not be verified right now (the package unreadable
	// or being replaced): not ready, never delivered meanwhile (review I3).
	// false with no error: verified NOT first-party, final.
	FirstParty(ctx context.Context, pluginID string) (bool, error)
	PermissionGranted(ctx context.Context, pluginID, permission string) (bool, error)
	// HasHook: the plugin's installed manifest subscribes to the event.
	HasHook(ctx context.Context, pluginID, event string) (bool, error)
	// Ask runs the event in that one plugin, synchronously and bounded, and
	// returns what it wrote. answered is false when it wrote nothing. An
	// error wrapping ErrNotReady, context.DeadlineExceeded or
	// context.Canceled (the till is stopping) is a state that passes (see
	// ErrNotReady).
	Ask(ctx context.Context, pluginID, event string, payload json.RawMessage) (raw []byte, answered bool, err error)
	// Audit records plugin id, event name and result. Never the payload.
	Audit(ctx context.Context, pluginID, event, result string)
}

type refusal string

func (r refusal) Error() string { return string(r) }

// Deliver checks and delivers e. It returns the plugin's answer as compact
// JSON of at most MaxAnswerBytes, or an error whose text is one of the codes
// above (or MsgReplyTooLong), or ErrRetry, or a *NotReadyError.
func Deliver(ctx context.Context, p Ports, e Event) (string, error) {
	code, err := check(ctx, p, e)
	if err != nil {
		return "", ErrRetry
	}
	if code == codeFirstPartyUnverified {
		// Mid-update or unreadable now: asked again, bounded by the caller.
		p.Audit(ctx, e.PluginID, e.Event, CodePluginError)
		return "", &NotReadyError{Code: CodePluginError}
	}
	if code == CodePluginNotInstalled {
		// Switched off or not loaded yet may be a moment (an update).
		p.Audit(ctx, e.PluginID, e.Event, code)
		return "", &NotReadyError{Code: code}
	}
	if code != "" {
		p.Audit(ctx, e.PluginID, e.Event, code)
		return "", refusal(code)
	}
	raw, answered, err := p.Ask(ctx, e.PluginID, e.Event, e.Payload)
	if err != nil && (errors.Is(err, ErrNotReady) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
		p.Audit(ctx, e.PluginID, e.Event, CodePluginError)
		return "", &NotReadyError{Code: CodePluginError}
	}
	var answer bytes.Buffer
	if err != nil || !answered || len(bytes.TrimSpace(raw)) == 0 || json.Compact(&answer, raw) != nil {
		p.Audit(ctx, e.PluginID, e.Event, CodePluginError)
		return "", refusal(CodePluginError)
	}
	if answer.Len() > MaxAnswerBytes {
		p.Audit(ctx, e.PluginID, e.Event, CodePluginError)
		return "", refusal(MsgReplyTooLong)
	}
	p.Audit(ctx, e.PluginID, e.Event, "applied")
	return answer.String(), nil
}

// codeFirstPartyUnverified is check's internal answer for a release that
// could not be verified right now; it never leaves this package.
const codeFirstPartyUnverified = "first_party_unverified"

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
	fp, err := p.FirstParty(ctx, e.PluginID)
	if err != nil {
		return codeFirstPartyUnverified, nil
	}
	if !fp {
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
