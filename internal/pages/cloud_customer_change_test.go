package pages

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/enroll"
)

// ADR-0276: my. edits of held customers arrive as sealed change requests.
// The customers below are invented.

func TestCloudSaveCustomer_CreatesThenEditsWithBaseRev(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	keys := directivekey.Shared()
	store := enroll.Effective(dp.Cfg).Marketplace.StoreID
	seal := func(did, req string, pt map[string]any) string {
		return sealCustomers(t, keys, directivekey.CustomersAAD(store, did, "save_customer", req, 0), pt)
	}

	res, err := cloudSaveCustomer(t.Context(), dp, keys, cloudsync.SaveCustomerDirective{DirectiveID: "d1", RequestID: "q1",
		Sealed: seal("d1", "q1", map[string]any{"name": "Eve Marlow", "email": "eve@example.test", "marketing_consent": true,
			"address": map[string]any{"line1": "2 Test Row", "city": "Testville", "postcode": "TE2 2ST", "country": "GB"}})})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	id, _ := res.Data["customer_id"].(string)
	rev, _ := res.Data["rev"].(int)
	if id == "" || rev < 1 {
		t.Fatalf("result = %v", res)
	}
	repo := data.NewPOSRepo(dp.Db)
	if got, _ := repo.CustomersCloudPending(t.Context(), 10); len(got) != 1 || got[0].Fields["name"] != "Eve Marlow" {
		t.Fatalf("created customer must be pending for the cloud: %v", got)
	}
	for _, v := range []any{res.Message, res.Data} {
		if s := strings.ToLower(strings.TrimSpace(strings.Join([]string{ccAsString(v)}, ""))); strings.Contains(s, "eve") {
			t.Fatalf("result carries customer data: %s", s)
		}
	}

	// A stale base_rev is refused with nothing written.
	_, err = cloudSaveCustomer(t.Context(), dp, keys, cloudsync.SaveCustomerDirective{DirectiveID: "d2", RequestID: "q2", CustomerID: id,
		Sealed: seal("d2", "q2", map[string]any{"name": "Eve Stale", "base_rev": rev + 5})})
	if err == nil || strings.Contains(err.Error(), "Eve") {
		t.Fatalf("stale base_rev: %v", err)
	}
	// The right base_rev edits, and the rev moves on.
	res, err = cloudSaveCustomer(t.Context(), dp, keys, cloudsync.SaveCustomerDirective{DirectiveID: "d3", RequestID: "q3", CustomerID: id,
		Sealed: seal("d3", "q3", map[string]any{"name": "Eve Marlow-Ash", "email": "eve@example.test", "base_rev": rev})})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	if newRev, _ := res.Data["rev"].(int); newRev <= rev {
		t.Fatalf("rev did not move: %v -> %v", rev, res.Data["rev"])
	}
	var name string
	_ = dp.Db.QueryRow(`SELECT name FROM customers WHERE id = ?`, id).Scan(&name)
	if name != "Eve Marlow-Ash" {
		t.Fatalf("name = %q", name)
	}
}

func TestCloudSaveCustomer_RefusesWhatDoesNotOpenAndSatellites(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	keys := directivekey.Shared()
	store := enroll.Effective(dp.Cfg).Marketplace.StoreID
	sealed := sealCustomers(t, keys, directivekey.CustomersAAD(store, "d1", "save_customer", "q1", 0), map[string]any{"name": "Fay Quill"})
	for name, dir := range map[string]cloudsync.SaveCustomerDirective{
		"other directive":     {DirectiveID: "d9", RequestID: "q1", Sealed: sealed},
		"other request":       {DirectiveID: "d1", RequestID: "q9", Sealed: sealed},
		"an import's seal":    {DirectiveID: "d1", RequestID: "q1", Sealed: sealCustomers(t, keys, directivekey.CustomersAAD(store, "d1", "import_customers", "q1", 0), map[string]any{"name": "Fay Quill"})},
		"malformed":           {DirectiveID: "d1", RequestID: "q1", Sealed: "nope"},
		"invalid email":       {DirectiveID: "d1", RequestID: "q1", Sealed: sealCustomers(t, keys, directivekey.CustomersAAD(store, "d1", "save_customer", "q1", 0), map[string]any{"name": "Fay Quill", "email": "not-an-email"})},
		"unknown customer id": {DirectiveID: "d1", RequestID: "q1", CustomerID: "nope", Sealed: sealed},
	} {
		if _, err := cloudSaveCustomer(t.Context(), dp, keys, dir); err == nil {
			t.Errorf("%s: expected a refusal", name)
		}
	}
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM customers WHERE name = 'Fay Quill'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a refused request wrote %d customers", n)
	}
	setReplica(t, dp)
	if _, err := cloudSaveCustomer(t.Context(), dp, keys, cloudsync.SaveCustomerDirective{DirectiveID: "d1", RequestID: "q1", Sealed: sealed}); err == nil || !strings.HasPrefix(err.Error(), "this data is primary-wins synced") {
		t.Fatalf("satellite: %v", err)
	}
}

func TestCloudEraseCustomer_ErasesLeavesTombstoneAndIsIdempotent(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	repo := data.NewPOSRepo(dp.Db)
	id, err := repo.CreateCustomer(t.Context(), data.CustomerInput{Name: "Gus Erase", Email: "gus@example.test"}, "system", data.CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	res, err := cloudEraseCustomer(t.Context(), dp, cloudsync.EraseCustomerDirective{DirectiveID: "d1", RequestID: "q1", CustomerID: id})
	if err != nil || res.Message != "customer erased" {
		t.Fatalf("erase = %v, %v", res, err)
	}
	if ids, _ := repo.CustomerTombstonesPending(t.Context(), 10); len(ids) != 1 || ids[0] != id {
		t.Fatalf("tombstones = %v", ids)
	}
	if res, err = cloudEraseCustomer(t.Context(), dp, cloudsync.EraseCustomerDirective{DirectiveID: "d1", RequestID: "q1", CustomerID: id}); err != nil || res.Message != "customer already erased" {
		t.Fatalf("second erase = %v, %v", res, err)
	}
	setReplica(t, dp)
	if _, err := cloudEraseCustomer(t.Context(), dp, cloudsync.EraseCustomerDirective{DirectiveID: "d2", RequestID: "q2", CustomerID: id}); err == nil {
		t.Fatal("a satellite must refuse")
	}
}

func ccAsString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	default:
		b, _ := jsonMarshalForTest(v)
		return string(b)
	}
}

func jsonMarshalForTest(v any) ([]byte, error) { return json.Marshal(v) }

// A crash after the customer was created but before the directive result was
// stored makes the cloud deliver the same save_customer again: the till must
// answer with the customer it already created, never a second one.
func TestCloudSaveCustomer_SameRequestCreatesOnce(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	keys := directivekey.Shared()
	store := enroll.Effective(dp.Cfg).Marketplace.StoreID
	sealed := sealCustomers(t, keys, directivekey.CustomersAAD(store, "d-once", "save_customer", "q-once", 0), map[string]any{"name": "Ona Once"})
	dir := cloudsync.SaveCustomerDirective{DirectiveID: "d-once", RequestID: "q-once", Sealed: sealed}
	first, err := cloudSaveCustomer(t.Context(), dp, keys, dir)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	again, err := cloudSaveCustomer(t.Context(), dp, keys, dir)
	if err != nil {
		t.Fatalf("again: %v", err)
	}
	if first.Data["customer_id"] != again.Data["customer_id"] {
		t.Fatalf("re-delivery created another customer: %v vs %v", first.Data, again.Data)
	}
	if got, _ := data.NewPOSRepo(dp.Db).CustomersCloudPending(t.Context(), 10); len(got) != 1 {
		t.Fatalf("customers = %d, want 1", len(got))
	}
}
