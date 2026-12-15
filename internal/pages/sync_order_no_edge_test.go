package pages

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// Tester edge cases for ut-docs#8210.

// A grant failure (no till number left) never costs the shared number.
func TestSyncOrderNo_GrantFailureStill200(t *testing.T) {
	ctx := context.Background()
	mux, mdp := newSyncSalesTestDeps(t)
	registerSyncOrderNo(mux, mdp)
	tills := data.NewTillsRepo(mdp.Db)
	id, err := tills.InsertTill(ctx, "Replacement", hashBearer("token-m"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mdp.Db.ExecContext(ctx, `UPDATE tills SET receipt_prefix = 'M1a2b3c4d-' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := mdp.Db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, '9999') ON CONFLICT(key) DO UPDATE SET value='9999'`, data.TillNoHighWaterSettingsKey); err != nil {
		t.Fatal(err)
	}
	_ = tills.RecordTillCapabilities(ctx, id, []string{data.OrderNoLocationCap}, time.Now())
	closeMainDay(t, mdp, 1)
	req := httptest.NewRequest(http.MethodPost, "/api/sync/order-no", strings.NewReader(`{"sale_id":"s-1"}`))
	req.Header.Set("Authorization", "Bearer token-m")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Data["display_no"] == nil || out.Data["till_no"] != nil {
		t.Fatalf("reply %v: want display_no and no till_no", out.Data)
	}
}

func TestRemoteOrderNoAsk_OutOfRangeTillNoNotStored(t *testing.T) {
	for _, n := range []string{"1", "0", "10000", "-4"} {
		t.Run(n, func(t *testing.T) {
			ctx := context.Background()
			rdp := newRecordsReplicaDeps(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"data":{"display_no":"7","till_no":`+n+`},"error":null}`)
			}))
			t.Cleanup(srv.Close)
			recordsPointAt(t, rdp, srv.URL)
			client, _ := countingClient(2 * time.Second)
			if mode, no := remoteOrderNoAsk(ctx, rdp, client, testAskGate(rdp), "sale-1", ""); mode != data.OrderNoRemote || no != "7" {
				t.Fatalf("mode %v no %q", mode, no)
			}
			if v, _, _ := rdp.Settings.Get(ctx, data.OrderNoTillNoKey); v != "" {
				t.Fatalf("stored %q for till_no %s", v, n)
			}
		})
	}
}
