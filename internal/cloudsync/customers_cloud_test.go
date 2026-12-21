package cloudsync

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ADR-0275: customers held in the cloud. The customers below are invented.

func freshCustomers(t *testing.T) {
	t.Helper()
	customersCloudClass.reset()
	customersCloudClass.interval.Store(0)
	t.Cleanup(func() { customersCloudClass.reset(); customersCloudClass.interval.Store(int64(2 * time.Minute)) })
}

func TestPushCustomersCloud_SendsErasuresFirstThenCustomersAndMarksThemSent(t *testing.T) {
	freshCustomers(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "cust-push.db")
	aggExec(t, d.DB, `INSERT INTO users (id, username, display_name) VALUES ('u1', 'alice', 'Alice')`)
	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	keep, _ := repo.CreateCustomer(ctx, data.CustomerInput{Name: "Hal Keep", Email: "hal@example.test"}, "u1", data.CustomerSourceManual)
	gone, _ := repo.CreateCustomer(ctx, data.CustomerInput{Name: "Ivy Gone"}, "u1", data.CustomerSourceManual)
	if ok, err := repo.EraseCustomer(ctx, gone, "u1", ""); err != nil || !ok {
		t.Fatalf("erase: %v %v", ok, err)
	}

	pushCustomersCloud(ctx, testCfg(srv.URL), d.DB)

	posts := cloud.all()
	if len(posts) != 2 {
		t.Fatalf("posts = %d, want erasures then customers", len(posts))
	}
	if posts[0].path != "/v1/stores/customers" || posts[0].auth != "Bearer tok-1" || posts[0].storeID != "store-1" {
		t.Fatalf("post 0 = %+v", posts[0])
	}
	er := posts[0].rows[0]
	if er["customer_id"] != gone || er["erased"] != true || er["deleted"] != true || er["fields"] != nil {
		t.Fatalf("erasure row = %v", er)
	}
	row := posts[1].rows[0]
	f, _ := row["fields"].(map[string]any)
	if row["customer_id"] != keep || row["erased"] != false || f["name"] != "Hal Keep" || f["email"] != "hal@example.test" {
		t.Fatalf("customer row = %v", row)
	}
	if pend, _ := repo.CustomersCloudPending(ctx, 10); len(pend) != 0 {
		t.Fatalf("still pending: %v", pend)
	}
	if ids, _ := repo.CustomerTombstonesPending(ctx, 10); len(ids) != 0 {
		t.Fatalf("tombstone still pending: %v", ids)
	}
	// Nothing changed: nothing is sent.
	customersCloudClass.lastNS.Store(0)
	pushCustomersCloud(ctx, testCfg(srv.URL), d.DB)
	if cloud.count() != 2 {
		t.Fatalf("an idle round posted again")
	}
}

func TestPushCustomersCloud_OfflineKeepsTheQueueAndNotEnabledPauses(t *testing.T) {
	freshCustomers(t)
	cloud := &journalCloud{}
	cloud.setStatus(http.StatusBadGateway)
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "cust-offline.db")
	aggExec(t, d.DB, `INSERT INTO users (id, username, display_name) VALUES ('u1', 'alice', 'Alice')`)
	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	_, _ = repo.CreateCustomer(ctx, data.CustomerInput{Name: "Jo Queue"}, "u1", data.CustomerSourceManual)

	pushCustomersCloud(ctx, testCfg(srv.URL), d.DB)
	if pend, _ := repo.CustomersCloudPending(ctx, 10); len(pend) != 1 {
		t.Fatalf("a failed round must keep the customer pending: %v", pend)
	}
	cloud.setStatus(http.StatusNotFound) // flag off in the cloud
	customersCloudClass.lastNS.Store(0)
	pushCustomersCloud(ctx, testCfg(srv.URL), d.DB)
	customersCloudClass.lastNS.Store(0)
	pushCustomersCloud(ctx, testCfg(srv.URL), d.DB)
	if n, p := cloud.count(), cloud.probeCount(); n != 0 || p != 2 {
		t.Fatalf("posts/probes = %d/%d, want 0/2 (one failed probe, one 404 probe, then paused; no customer sent)", n, p)
	}
	cloud.setStatus(http.StatusOK)
	customersCloudClass.reset()
	pushCustomersCloud(ctx, testCfg(srv.URL), d.DB)
	if pend, _ := repo.CustomersCloudPending(ctx, 10); len(pend) != 0 {
		t.Fatalf("reconnect did not deliver: %v", pend)
	}
}

func TestHandleCustomerChange_RoutesAndReportsIdsOnly(t *testing.T) {
	var saved SaveCustomerDirective
	var erased EraseCustomerDirective
	hooks := Hooks{
		SaveCustomer: func(_ context.Context, d SaveCustomerDirective) (CustomerChangeResult, error) {
			saved = d
			return CustomerChangeResult{Message: "customer saved", Data: map[string]any{"customer_id": "c1", "rev": 3}}, nil
		},
		EraseCustomer: func(_ context.Context, d EraseCustomerDirective) (CustomerChangeResult, error) {
			erased = d
			return CustomerChangeResult{}, errors.New("nope")
		},
	}
	cap := &resultCapture{}
	srv := cap.server(t)
	cfg, _ := bootEnrolledTill(t, srv.URL)
	handleCustomerChange(context.Background(), cfg, directive{ID: "dir-1", Type: "save_customer",
		Payload: map[string]any{"request_id": "q1", "customer_id": "c1", "sealed": "v1.x.y.z"}}, hooks)
	handleCustomerChange(context.Background(), cfg, directive{ID: "dir-2", Type: "erase_customer",
		Payload: map[string]any{"request_id": "q2", "customer_id": "c2"}}, hooks)
	handleCustomerChange(context.Background(), cfg, directive{ID: "dir-3", Type: "save_customer", Payload: map[string]any{"request_id": "q3"}}, hooks)
	handleCustomerChange(context.Background(), cfg, directive{ID: "dir-4", Type: "save_customer",
		Payload: map[string]any{"request_id": "q4", "sealed": "x"}}, Hooks{})

	if saved.DirectiveID != "dir-1" || saved.RequestID != "q1" || saved.CustomerID != "c1" || saved.Sealed != "v1.x.y.z" {
		t.Fatalf("save hook got %+v", saved)
	}
	if erased.CustomerID != "c2" || erased.RequestID != "q2" {
		t.Fatalf("erase hook got %+v", erased)
	}
	if len(cap.body) != 4 {
		t.Fatalf("results = %v", cap.body)
	}
	if cap.body[0]["status"] != "applied" || cap.body[0]["data"].(map[string]any)["customer_id"] != "c1" {
		t.Fatalf("save result = %v", cap.body[0])
	}
	if cap.body[1]["status"] != "failed" || cap.body[1]["message"] != "nope" {
		t.Fatalf("erase result = %v", cap.body[1])
	}
	if cap.body[2]["status"] != "failed" || cap.body[2]["message"] != "missing sealed" {
		t.Fatalf("bad payload result = %v", cap.body[2])
	}
	if cap.body[3]["status"] != "failed" || !strings.Contains(cap.body[3]["message"].(string), "not supported") {
		t.Fatalf("no hook result = %v", cap.body[3])
	}
}

func TestCustomerChangesAreMainTillOnly(t *testing.T) {
	for _, ty := range []string{"save_customer", "erase_customer"} {
		if !mainTillOnlyTypes[ty] {
			t.Errorf("%s must stay pending for the main till on a satellite", ty)
		}
	}
}
