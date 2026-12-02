package channel

import (
	"errors"
	"regexp"
	"time"
)

// Delivery additions to sales-channel contract v1 (ADR-0215 amendment
// 2026-11-30, ut-docs#6988). Additive: ContractVersion stays 1.

// Delivery outbox operation kinds.
const (
	OpOrderStatus     = "order.status"
	OpServiceSet      = "service.set"
	OpMenuPublish     = "menu.publish"
	OpAvailabilitySet = "availability.set"
)

// EventOrderMapped is a webhook event whose result carries a mapped Order or a
// Refusal.
const EventOrderMapped = "order_mapped"

// AskRegister: the host asks the adapter to register a connection (pairing).
const AskRegister = "channel.register.ask"

// Delivery capability entities (manifest channel.capabilities). CapOrderReject
// is `push|absent`; the validators refuse it until ut-cloud's C0 mirror ships.
const (
	CapOrderStatus = "order_status"
	CapService     = "service"
	CapMenu        = "menu"
	CapPrep        = "prep"
	CapOrderReject = "order_reject"
)

// Refusal codes of a WebhookResult.Refused.
const (
	RefusedNoteTooLong   = "note_too_long"
	RefusedTotalMismatch = "total_mismatch"
	RefusedMalformed     = "malformed"
)

// Refusal is an order refused at intake. Code only: no body, no note, no
// personal data.
type Refusal struct {
	Code string `json:"code"`
}

// RegisterInput is the AskRegister payload.
type RegisterInput struct {
	CallbackURL string `json:"callback_url"`
	StoreRef    string `json:"store_ref"`
}

// RegisterResult answers AskRegister: the confirmed store reference and the
// capabilities (entity to direction) the platform allows.
type RegisterResult struct {
	StoreRef     string            `json:"store_ref"`
	Capabilities map[string]string `json:"capabilities,omitempty"`
}

// OrderStatusPayload is the payload of an OpOrderStatus operation. Action is
// accept | reject | preparing | ready | collected | prep_time | cancel; Reason
// is set for reject (a staff or cloud code, never free text); PrepMinutes for
// accept and prep_time.
type OrderStatusPayload struct {
	ExternalOrderID string `json:"external_order_id"`
	Action          string `json:"action"`
	Reason          string `json:"reason,omitempty"`
	PrepMinutes     int64  `json:"prep_minutes,omitempty"`
	OccurredAt      string `json:"occurred_at"`
}

// Service states of a ServiceSetPayload.
const (
	ServiceOpen   = "open"
	ServicePaused = "paused"
)

// ServiceSetPayload is the payload of an OpServiceSet operation: pause or
// resume taking orders (contract sales-channel-v1 section 14.5:
// {state: open|paused, reason?, until?, prep_minutes?}). Until is an RFC 3339
// time the pause ends; PrepMinutes the store's preparation time, when sent.
type ServiceSetPayload struct {
	State       string `json:"state"`
	Reason      string `json:"reason,omitempty"`
	Until       string `json:"until,omitempty"`
	PrepMinutes int64  `json:"prep_minutes,omitempty"`
}

var storeRefRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// ErrInvalidWebhookResult is returned by WebhookResult.Validate.
var ErrInvalidWebhookResult = errors.New("channel: invalid webhook result")

// Validate applies the host's rules: an OccurredAt, when set, is an RFC 3339
// UTC time of at most 40 bytes (any event; the cloud host refuses anything
// else). An EventOrderMapped result has exactly one of Order and Refused, a
// Refused code from the closed set, and a non-empty StoreRef. Other events
// are otherwise not constrained, so existing adapters are unaffected.
func (r WebhookResult) Validate() error {
	if r.OccurredAt != "" {
		t, err := time.Parse(time.RFC3339, r.OccurredAt)
		if err != nil || t.Location() != time.UTC || len(r.OccurredAt) > 40 {
			return errors.Join(ErrInvalidWebhookResult, errors.New("occurred_at must be an RFC 3339 UTC time"))
		}
	}
	if r.Event != EventOrderMapped {
		return nil
	}
	switch {
	case !storeRefRe.MatchString(r.StoreRef):
		return errors.Join(ErrInvalidWebhookResult, errors.New("store_ref required"))
	case len(r.Order) > 0 && r.Refused != nil:
		return errors.Join(ErrInvalidWebhookResult, errors.New("order and refused are exclusive"))
	case len(r.Order) == 0 && r.Refused == nil:
		return errors.Join(ErrInvalidWebhookResult, errors.New("order or refused required"))
	case r.Refused != nil:
		switch r.Refused.Code {
		case RefusedNoteTooLong, RefusedTotalMismatch, RefusedMalformed:
		default:
			return errors.Join(ErrInvalidWebhookResult, errors.New("unknown refusal code"))
		}
	}
	return nil
}
