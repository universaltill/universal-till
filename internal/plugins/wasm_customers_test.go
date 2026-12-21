package plugins

import (
	"context"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// customers_names (owner 2026-12-16, design S2): first names by id for a
// plugin holding customers:pick; nothing else about the customer.

func customersNamesRuntime(t *testing.T, grant bool) (*WasmRuntime, func(map[string]any) map[string]any, string, string) {
	t.Helper()
	guest := buildHostfnGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.customers"
	w := newDeviceInfoRuntime(t, guest, d, pluginID, func() {
		if grant {
			grantPerm(t, d, pluginID, CustomersPickPermission)
		}
	})
	withInstalledManifest(t, pluginID, `{"id":"`+pluginID+`","name":"t","version":"1.0.0","entrypoint":"./plugin.wasm","runtime":"wasm"}`)
	repo := data.NewPOSRepo(d)
	ravi, err := repo.CreateCustomer(context.Background(), data.CustomerInput{Name: "Ravi Kumar", Phone: "07700 900123", Email: "ravi@example.com"}, "system", data.CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	run := func(p map[string]any) map[string]any {
		p["mode"] = "customers_names"
		return runGuestPayload(t, w, d, pluginID, p)
	}
	return w, run, ravi, pluginID
}

func TestCustomersNames_FirstNameOnlyErasedForUnknown(t *testing.T) {
	_, run, ravi, _ := customersNamesRuntime(t, true)
	res := run(map[string]any{"ids": []string{ravi, "gone-1", ravi}})
	if c, _ := res["code"].(float64); c != 0 {
		t.Fatalf("code = %v, want 0", res["code"])
	}
	got, _ := res["names"].(string)
	want := `[{"id":"` + ravi + `","first_name":"Ravi","state":"active"},{"id":"gone-1","first_name":"","state":"erased"}]`
	if got != want {
		t.Fatalf("names = %s\nwant    %s", got, want)
	}
	for _, leak := range []string{"Kumar", "900123", "ravi@example.com"} {
		if strings.Contains(got, leak) {
			t.Fatalf("answer leaks %q: %s", leak, got)
		}
	}
}

func TestCustomersNames_DeniedWithoutGrantAndAudited(t *testing.T) {
	w, run, ravi, pluginID := customersNamesRuntime(t, false)
	res := run(map[string]any{"ids": []string{ravi}})
	if c, _ := res["code"].(float64); c != hostErrDenied {
		t.Fatalf("code = %v, want denied (%d)", res["code"], hostErrDenied)
	}
	if _, ok := res["names"]; ok {
		t.Fatal("a denied call must hand out nothing")
	}
	if n := len(auditRows(t, w.db, pluginID, "permission_denied")); n == 0 {
		t.Fatal("a denial must be audited")
	}
}

func TestCustomersNames_RefusesForgedShapesAndTooMany(t *testing.T) {
	_, run, _, _ := customersNamesRuntime(t, true)
	if c, _ := run(map[string]any{"ids": []string{"x' OR 1=1 --"}})["code"].(float64); c != hostErrInvalid {
		t.Fatalf("a forged id shape: code %v, want invalid", c)
	}
	many := make([]string, data.MaxCustomerNameLookup+1)
	for i := range many {
		many[i] = "id-" + strings.Repeat("a", i%10+1)
	}
	if c, _ := run(map[string]any{"ids": many})["code"].(float64); c != hostErrInvalid {
		t.Fatalf("%d ids: code %v, want invalid", len(many), c)
	}
}

func TestCustomersNames_CallsPerEventBounded(t *testing.T) {
	_, run, ravi, _ := customersNamesRuntime(t, true)
	res := run(map[string]any{"ids": []string{ravi}, "calls": customerCallsPerEvent + 1})
	if c, _ := res["code"].(float64); c != hostErrQuota {
		t.Fatalf("call %d: code %v, want quota (%d)", customerCallsPerEvent+1, res["code"], hostErrQuota)
	}
}

func TestCustomersNames_RefusedToAnAIAgentPlugin(t *testing.T) {
	guest := buildHostfnGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.customers.ai"
	w := newDeviceInfoRuntime(t, guest, d, pluginID, func() { grantPerm(t, d, pluginID, CustomersPickPermission) })
	withInstalledManifest(t, pluginID, `{"id":"`+pluginID+`","name":"t","version":"1.0.0","entrypoint":"./plugin.wasm","runtime":"wasm","permissions":["ai.agent","customers:pick"]}`)
	res := runGuestPayload(t, w, d, pluginID, map[string]any{"mode": "customers_names", "ids": []string{"abc"}})
	if c, _ := res["code"].(float64); c != hostErrDenied {
		t.Fatalf("code = %v, want denied: customer names never reach an AI agent plugin", res["code"])
	}
}
