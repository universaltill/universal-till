//go:build !wasip1

package channel

import "encoding/json"

// AskWebhook runs a guest's webhook handler like the cloud host: it dispatches
// AskWebhook, decodes the answer and applies WebhookResult.Validate.
func (h *FakeHost) AskWebhook(hs Handlers, in WebhookInput) (WebhookResult, error) {
	payload, err := json.Marshal(in)
	if err != nil {
		return WebhookResult{}, err
	}
	ev, _ := json.Marshal(Event{ID: "fake", Type: AskWebhook, Payload: payload})
	out, err := Dispatch(hs, ev)
	if err != nil {
		return WebhookResult{}, err
	}
	var res WebhookResult
	if err := json.Unmarshal(out, &res); err != nil {
		return WebhookResult{}, err
	}
	return res, res.Validate()
}

// QueueOrderStatus appends an order.status operation to the outbox.
func (h *FakeHost) QueueOrderStatus(id string, p OrderStatusPayload) {
	b, _ := json.Marshal(p)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.Outbox = append(h.Outbox, OutboxOp{ID: id, Kind: OpOrderStatus, ExternalID: p.ExternalOrderID, Payload: b})
}
