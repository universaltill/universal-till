package plugins

import (
	"context"
	"encoding/json"
	"regexp"

	"github.com/tetratelabs/wazero/api"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// customers_names (owner 2026-12-16; design temp/booking-customers-design-1217.md
// seam S2; ut-docs reference/plugin-host-functions.md "Customers"): a plugin
// that keeps an opaque customer id on its own records (picked by staff in
// core's customer field, never searched by the plugin) asks core for those
// customers' first names, to show them on its screens.
//
//	customers_names(idsPtr, idsLen, dstPtr, dstCap) i32
//
// In: a JSON array of customer ids (at most MaxCustomerNameLookup, each
// 1..64 characters of A-Z a-z 0-9 -). Out: a JSON array in the same order,
// duplicates folded, [{"id","first_name","state"}] where state is "active"
// (first_name is the first word of the customer's name, at most 40 runes) or
// "erased" (no such customer: erased, or never one; first_name ""). Never a
// surname, phone, email, address or note. Permission customers:pick (plain,
// manager-granted); a denial is audited. An ai.agent plugin is refused (its
// data must not reach a model through a side door, ADR-0153). At most
// customerCallsPerEvent calls per event.

// CustomersPickPermission lets staff pick a customer in the plugin's forms
// (core's customer field) and lets the plugin read those customers' first
// names.
const CustomersPickPermission = "customers:pick"

const (
	customerCallsPerEvent = 64
	// customerIDsMaxBytes bounds the input array (200 ids of 64 bytes, quoted).
	customerIDsMaxBytes = 16 << 10
)

var customerIDRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// ValidCustomerID reports whether s has the shape of a customer id a plugin
// may hold.
func ValidCustomerID(s string) bool { return customerIDRe.MatchString(s) }

type customerName struct {
	ID        string `json:"id"`
	FirstName string `json:"first_name"`
	State     string `json:"state"`
}

func hostCustomersNames(ctx context.Context, m api.Module, idsPtr, idsLen, dstPtr, dstCap uint32) int32 {
	s, ok := stateFrom(ctx)
	if !ok {
		return stateErr(ctx)
	}
	s.customerCalls++
	if s.customerCalls > customerCallsPerEvent {
		return hostErrQuota
	}
	if err := CheckPermission(ctx, s.db, s.pluginID, CustomersPickPermission); err != nil {
		return hostErrDenied
	}
	if !loadManifestFacts(ctx, s) {
		return hostErrDenied
	}
	if s.aiAgent {
		if err := auditPermissionDenial(ctx, s.db, s.pluginID, CustomersPickPermission, "customers_names refused to an ai.agent plugin"); err != nil {
			logging.L().Warnf("failed to audit customers_names denial: %v", err)
		}
		return hostErrDenied
	}
	if idsLen == 0 || idsLen > customerIDsMaxBytes {
		return hostErrInvalid
	}
	raw, ok := readGuest(m, idsPtr, idsLen)
	if !ok {
		return hostErrInvalid
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil || len(ids) > data.MaxCustomerNameLookup {
		return hostErrInvalid
	}
	seen := map[string]bool{}
	order := make([]string, 0, len(ids))
	for _, id := range ids {
		if !ValidCustomerID(id) {
			return hostErrInvalid
		}
		if !seen[id] {
			seen[id] = true
			order = append(order, id)
		}
	}
	names, err := data.NewPOSRepo(s.db).CustomerFirstNames(ctx, order)
	if err != nil {
		logging.L().Warnf("[wasm:%s] customers_names: %v", s.pluginID, err)
		return hostErrInternal
	}
	out := make([]customerName, 0, len(order))
	for _, id := range order {
		if n, ok := names[id]; ok {
			out = append(out, customerName{ID: id, FirstName: n, State: "active"})
		} else {
			out = append(out, customerName{ID: id, State: "erased"})
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return hostErrInternal
	}
	return writeGuest(m, dstPtr, dstCap, b)
}
