package cloudsync

import (
	"context"
	"strings"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/logging"
)

// save_customer / erase_customer (ADR-0273, ADR-0255 s5): an edit made on
// my. is a CHANGE REQUEST the main till applies, then re-uploads with the
// new rev (my. shows "waiting for the main till" until then). Both are main
// till only (mainTillOnlyTypes). save_customer carries the person's data
// HPKE-sealed to the main till's directive key like import_customers (this
// package never opens the seal and never logs it: the hook does); erase
// carries only ids. The result's data object holds ids and the new rev,
// never a customer value.

// SaveCustomerDirective is a decoded save_customer directive.
type SaveCustomerDirective struct {
	DirectiveID string
	RequestID   string
	// CustomerID is "" for a new customer.
	CustomerID string
	Sealed     string
}

// EraseCustomerDirective is a decoded erase_customer directive.
type EraseCustomerDirective struct {
	DirectiveID string
	RequestID   string
	CustomerID  string
}

// CustomerChangeResult is what a hook reports: a counts-only message and the
// data object (customer_id, rev).
type CustomerChangeResult struct {
	Message string
	Data    map[string]any
}

func decodeSaveCustomer(d directive) (SaveCustomerDirective, string) {
	out := SaveCustomerDirective{DirectiveID: d.ID}
	p := payload(d.Payload)
	req, ok := p.optStr("request_id")
	if !ok || req == nil || *req == "" {
		return out, "missing request_id"
	}
	out.RequestID = *req
	if id, ok := p.optStr("customer_id"); !ok {
		return out, "bad customer_id"
	} else if id != nil {
		out.CustomerID = *id
	}
	sealed, ok := p.optStr("sealed")
	if !ok || sealed == nil || *sealed == "" {
		return out, "missing sealed"
	}
	out.Sealed = *sealed
	return out, ""
}

func decodeEraseCustomer(d directive) (EraseCustomerDirective, string) {
	out := EraseCustomerDirective{DirectiveID: d.ID}
	p := payload(d.Payload)
	req, ok := p.optStr("request_id")
	if !ok || req == nil || *req == "" {
		return out, "missing request_id"
	}
	out.RequestID = *req
	id, ok := p.optStr("customer_id")
	if !ok || id == nil || *id == "" {
		return out, "missing customer_id"
	}
	out.CustomerID = *id
	return out, ""
}

// handleCustomerChange applies one save_customer or erase_customer and posts
// its result. Re-delivery is safe: a request id already applied answers the
// same. A result the cloud did not acknowledge is retried by the next tick.
func handleCustomerChange(ctx context.Context, cfg *config.Config, d directive, hooks Hooks) {
	status, msg, data := "failed", "", map[string]any(nil)
	run := func(res CustomerChangeResult, err error) {
		if err != nil {
			msg = err.Error()
			return
		}
		status, msg, data = "applied", res.Message, res.Data
	}
	switch d.Type {
	case "save_customer":
		dir, bad := decodeSaveCustomer(d)
		switch {
		case hooks.SaveCustomer == nil:
			msg = "save_customer is not supported on this till"
		case bad != "":
			msg = bad
		default:
			run(hooks.SaveCustomer(ctx, dir))
		}
	case "erase_customer":
		dir, bad := decodeEraseCustomer(d)
		switch {
		case hooks.EraseCustomer == nil:
			msg = "erase_customer is not supported on this till"
		case bad != "":
			msg = bad
		default:
			run(hooks.EraseCustomer(ctx, dir))
		}
	}
	if err := postResult(ctx, cfg, d.ID, status, strings.TrimSpace(msg), data); err != nil {
		logging.L().Warnf("cloudsync: result for %s not delivered: %v", d.ID, err)
		return
	}
	logging.L().Infof("cloudsync: directive %s (%s) %s", d.ID, d.Type, status)
}
