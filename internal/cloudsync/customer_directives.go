package cloudsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// save_customer / erase_customer (ADR-0275, ADR-0255 s5): an edit made on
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

// storedCustomerChange is what directive_results keeps for a customer change
// (ids and the new rev only, never a customer value), so a re-delivery
// re-posts the first result with its data.
type storedCustomerChange struct {
	Message string         `json:"message"`
	Data    map[string]any `json:"data,omitempty"`
}

// handleCustomerChange applies one save_customer or erase_customer and posts
// its result. Re-delivery is safe: the first result is stored by directive id
// (directive_results, ut-docs#4797) before it is posted, and a directive the
// cloud delivers again because the post failed gets that stored result
// re-posted, never a second apply (a new customer is created once).
func handleCustomerChange(ctx context.Context, cfg *config.Config, db *sql.DB, d directive, hooks Hooks) {
	repo := data.NewDirectiveResultsRepo(db)
	stored, found, err := repo.Get(ctx, d.ID)
	if err != nil {
		// Never apply blind: without the lookup a re-delivery could create twice.
		logging.L().Warnf("cloudsync: directive %s (%s) left pending: read stored result: %v", d.ID, d.Type, err)
		return
	}
	if found {
		var sc storedCustomerChange
		if json.Unmarshal([]byte(stored.Message), &sc) != nil {
			sc = storedCustomerChange{Message: stored.Message}
		}
		postCustomerChangeResult(ctx, cfg, repo, d, stored.Status, sc)
		return
	}
	status, sc := applyCustomerChange(ctx, d, hooks)
	blob, _ := json.Marshal(sc)
	if err := repo.Save(ctx, data.DirectiveResult{DirectiveID: d.ID, DirectiveType: d.Type, Status: status, Message: string(blob)}); err != nil {
		logging.L().Errorf("cloudsync: directive %s (%s) result not stored (a re-delivery would re-apply it): %v", d.ID, d.Type, err)
	}
	postCustomerChangeResult(ctx, cfg, repo, d, status, sc)
}

// postCustomerChangeResult posts a result and marks it posted once the cloud
// acknowledged it (200, or 404 for a directive it no longer holds).
func postCustomerChangeResult(ctx context.Context, cfg *config.Config, repo *data.DirectiveResultsRepo, d directive, status string, sc storedCustomerChange) {
	err := postResult(ctx, cfg, d.ID, status, sc.Message, sc.Data)
	var se *statusError
	if err != nil && !(errors.As(err, &se) && se.StatusCode == http.StatusNotFound) {
		logging.L().Warnf("cloudsync: result for %s not delivered (re-posted when the cloud re-delivers it): %v", d.ID, err)
		return
	}
	if merr := repo.MarkPosted(ctx, d.ID); merr != nil {
		logging.L().Warnf("cloudsync: directive %s result delivered but not marked: %v", d.ID, merr)
	}
	logging.L().Infof("cloudsync: directive %s (%s) %s", d.ID, d.Type, status)
}

// applyCustomerChange runs the hook for one customer change.
func applyCustomerChange(ctx context.Context, d directive, hooks Hooks) (string, storedCustomerChange) {
	status, msg, out := "failed", "", map[string]any(nil)
	run := func(res CustomerChangeResult, err error) {
		if err != nil {
			msg = err.Error()
			return
		}
		status, msg, out = "applied", res.Message, res.Data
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
	return status, storedCustomerChange{Message: strings.TrimSpace(msg), Data: out}
}
