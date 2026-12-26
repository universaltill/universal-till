package pluginview

import (
	"strings"
	"testing"
)

// The customer field (owner 2026-12-16, design S1): core draws a customer
// picker in a plugin form; the post carries only a customer id, or a new
// customer's typed details for core to match or create.

func custForm(extra string) string {
	return `{"type":"form","action":"save","submit":{"literal":"Save"},"fields":[{"name":"customer","label":{"literal":"Customer"},"kind":"customer"` + extra + `}]}`
}

func pickCtx() Context { c := testCtx; c.CustomersPick = true; return c }

func TestDecodeViewAnswer_CustomerFieldNeedsCustomersPick(t *testing.T) {
	if _, err := DecodeViewAnswer([]byte(doc(custForm(``))), testCtx); err == nil || !strings.Contains(err.Error(), "customers:pick") {
		t.Fatalf("a customer field from a plugin without customers:pick: err = %v, want refused naming the permission", err)
	}
	d, err := DecodeViewAnswer([]byte(doc(custForm(`,"value":"0b6c2d1e-aaaa-4bbb-8ccc-123456789abc","query":"Ravi"`))), pickCtx())
	if err != nil {
		t.Fatal(err)
	}
	v := d.Prepare("en")
	f := v.Components[0].Fields[0]
	if f.Kind != "customer" || f.Value != "0b6c2d1e-aaaa-4bbb-8ccc-123456789abc" || f.Query != "Ravi" {
		t.Fatalf("prepared field = %+v, want the id as value and the query kept", f)
	}
}

func TestDecodeViewAnswer_CustomerFieldValueAndQueryShapes(t *testing.T) {
	for _, bad := range []string{`,"value":"x y"`, `,"value":"<script>"`, `,"value":7`, `,"value":"` + strings.Repeat("a", 65) + `"`} {
		if _, err := DecodeViewAnswer([]byte(doc(custForm(bad))), pickCtx()); err == nil {
			t.Errorf("value %s accepted", bad)
		}
	}
	text := `{"type":"form","action":"s","submit":{"literal":"S"},"fields":[{"name":"n","label":{"literal":"N"},"kind":"text","query":"x"}]}`
	if _, err := DecodeViewAnswer([]byte(doc(text)), pickCtx()); err == nil {
		t.Fatal("query on a text field must be refused (customer fields only)")
	}
}

func TestDecodeForm_CustomerKind(t *testing.T) {
	post := func(vals map[string][]string) Submission {
		vals["_action"] = []string{"save"}
		vals["_kind.customer"] = []string{"customer"}
		s, err := DecodeForm(vals, 2, "GBP", "")
		if err != nil {
			t.Fatalf("DecodeForm: %v", err)
		}
		return s
	}
	s := post(map[string][]string{"customer": {"0b6c2d1e-aaaa-4bbb-8ccc-123456789abc"}})
	if len(s.Customers) != 1 || s.Customers[0].Field != "customer" || s.Customers[0].ID != "0b6c2d1e-aaaa-4bbb-8ccc-123456789abc" || s.Customers[0].New != nil {
		t.Fatalf("customers = %+v, want one picked id", s.Customers)
	}
	if _, in := s.Values["customer"]; in {
		t.Fatal("core verifies the id before the plugin sees it: DecodeForm must not put it in Values")
	}
	s = post(map[string][]string{"customer": {"x' OR 1=1"}})
	if len(s.Customers) != 0 || len(s.Invalid) != 1 || s.Invalid[0] != "customer" {
		t.Fatalf("a forged id: customers=%+v invalid=%v, want invalid", s.Customers, s.Invalid)
	}
	s = post(map[string][]string{"customer": {""}, "_cnew.customer.name": {"Ravi"}, "_cnew.customer.phone": {"07700 900123"}, "_cnew.customer.email": {""}, "_cnew.customer.consent": {"true"}})
	if len(s.Customers) != 1 || s.Customers[0].New == nil || s.Customers[0].New.Name != "Ravi" || s.Customers[0].New.Phone != "07700 900123" || !s.Customers[0].New.Consent {
		t.Fatalf("new customer = %+v, want the typed name, phone and consent tick", s.Customers)
	}
	s = post(map[string][]string{"customer": {""}})
	if len(s.Customers) != 0 || len(s.Invalid) != 0 {
		t.Fatalf("no customer chosen: %+v %v, want nothing (the field is optional)", s.Customers, s.Invalid)
	}
	if _, err := DecodeForm(map[string][]string{"_action": {"save"}, "_cnew.customer.name": {"R"}}, 2, "GBP", ""); err == nil {
		t.Fatal("_cnew for a field that is not a customer field must be refused")
	}
	if _, err := DecodeForm(map[string][]string{"_action": {"save"}, "_kind.customer": {"customer"}, "_cnew.customer.address": {"x"}}, 2, "GBP", ""); err == nil {
		t.Fatal("an unknown _cnew part must be refused")
	}
}
