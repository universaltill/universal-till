package pages

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7460: POST /api/sync/cloud-device with "recover": true. The main
// till forwards it only for the caller's own recorded device id.

type recoverCloudCapture struct {
	mu    sync.Mutex
	reqs  []map[string]any
	calls atomic.Int32
}

func fakeRecoverCloud(t *testing.T) (*httptest.Server, *recoverCloudCapture) {
	t.Helper()
	c := &recoverCloudCapture{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stores/devices/register", func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["device_id"] == "till-main" {
			return
		}
		c.calls.Add(1)
		c.mu.Lock()
		c.reqs = append(c.reqs, req)
		c.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"redeem_code": "c0dec0dec0dec0dec0dec0dec0dec0dec0dec0dec0dec0dec0dec0dec0dec0de"}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, c
}

func postRecover(t *testing.T, mux *http.ServeMux, bearer, deviceID string, recover bool) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"device_id": deviceID, "version": "0.37.0"}
	if recover {
		body["recover"] = true
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/sync/cloud-device", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func recoverFixture(t *testing.T) (*http.ServeMux, *recoverCloudCapture, *data.TillsRepo, string) {
	t.Helper()
	dp := newMigratedSyncDeps(t, "primary.db")
	repo := data.NewTillsRepo(dp.Db)
	id, err := repo.InsertTill(t.Context(), "Back office", hashBearer("token-abc"))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetDeviceID(t.Context(), id, "till-replica"); err != nil {
		t.Fatal(err)
	}
	cloud, capture := fakeRecoverCloud(t)
	dp.Cfg = enrolMainTill(t, cloud.URL)
	mux := http.NewServeMux()
	registerSyncCloudDevice(mux, dp)
	return mux, capture, repo, id
}

func TestCloudDevice_RecoverOwnDeviceForwards(t *testing.T) {
	mux, capture, _, _ := recoverFixture(t)
	rec := postRecover(t, mux, "token-abc", "till-replica", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if capture.calls.Load() != 1 || capture.reqs[0]["recover"] != true {
		t.Fatalf("cloud calls = %d, reqs = %v, want one with recover true", capture.calls.Load(), capture.reqs)
	}
}

func TestCloudDevice_RecoverOtherDevice403(t *testing.T) {
	mux, capture, repo, id := recoverFixture(t)
	sib, err := repo.InsertTill(t.Context(), "Bar", hashBearer("token-bar"))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetDeviceID(t.Context(), sib, "till-sibling"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.InsertTill(t.Context(), "Old", hashBearer("token-old")); err != nil { // joined before migration 118: no device id
		t.Fatal(err)
	}
	_ = id
	for name, c := range map[string][2]string{
		"sibling's id":         {"token-abc", "till-sibling"},
		"unknown id":           {"token-abc", "till-unknown"},
		"caller has no id":     {"token-old", "till-replica"},
		"caller has no id (2)": {"token-old", "till-old"},
	} {
		rec := postRecover(t, mux, c[0], c[1], true)
		if rec.Code != http.StatusForbidden || !bytes.Contains(rec.Body.Bytes(), []byte(`"recover_not_allowed"`)) {
			t.Fatalf("%s: status %d body %s, want 403 recover_not_allowed", name, rec.Code, rec.Body.String())
		}
	}
	if capture.calls.Load() != 0 {
		t.Fatalf("cloud called %d times, want 0", capture.calls.Load())
	}
}

func TestCloudDevice_RecoverLimit(t *testing.T) {
	mux, capture, _, _ := recoverFixture(t)
	for i := 0; i < 2; i++ {
		if rec := postRecover(t, mux, "token-abc", "till-replica", true); rec.Code != http.StatusOK {
			t.Fatalf("ask %d: status %d", i+1, rec.Code)
		}
	}
	if rec := postRecover(t, mux, "token-abc", "till-replica", true); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("third ask: status %d, want 429", rec.Code)
	}
	if capture.calls.Load() != 2 {
		t.Fatalf("cloud calls = %d, want 2", capture.calls.Load())
	}
}

func TestCloudDevice_PlainBodyUnchanged(t *testing.T) {
	mux, capture, _, _ := recoverFixture(t)
	for i := 0; i < 5; i++ { // plain vouches never touch the recover limit
		if rec := postRecover(t, mux, "token-abc", "till-replica", false); rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
	}
	for _, r := range capture.reqs {
		if _, has := r["recover"]; has {
			t.Fatalf("a plain vouch sent recover: %v", r)
		}
	}
}

func TestCloudDevice_RevokedTillIsRefusedBeforeRecover(t *testing.T) {
	mux, capture, repo, id := recoverFixture(t)
	if err := repo.DeleteTill(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if rec := postRecover(t, mux, "token-abc", "till-replica", true); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked till: status %d, want 401", rec.Code)
	}
	if capture.calls.Load() != 0 {
		t.Fatal("cloud called for a revoked till")
	}
}
