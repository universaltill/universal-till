//go:build !wasip1

package plugin

import (
	"errors"
	"testing"
)

// customers_names (owner 2026-12-16): first names for ids the plugin holds;
// nil probes the grant; bad ids and over-long lists are refused.
func TestCustomerNames_FirstNamesProbeAndRefusals(t *testing.T) {
	h := NewFakeHost()
	UseFakeHost(t, h)
	if _, err := CustomerNames(nil); !errors.Is(err, ErrDenied) {
		t.Fatalf("no grant: %v, want ErrDenied", err)
	}
	h.Customers = map[string]string{"c-1": "Ravi"}
	if _, err := CustomerNames(nil); err != nil {
		t.Fatalf("probe with the grant: %v", err)
	}
	got, err := CustomerNames([]string{"c-1", "c-2", "c-1"})
	if err != nil || len(got) != 2 || got[0].FirstName != "Ravi" || got[0].State != "active" || got[1].State != "erased" || got[1].FirstName != "" {
		t.Fatalf("names = %+v %v", got, err)
	}
	if _, err := CustomerNames([]string{"bad id"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad id: %v", err)
	}
	many := make([]string, CustomerNamesMax+1)
	for i := range many {
		many[i] = "c-1"
	}
	if _, err := CustomerNames(many); !errors.Is(err, ErrInvalid) {
		t.Fatalf("over the cap: %v", err)
	}
}
