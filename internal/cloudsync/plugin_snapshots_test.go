package cloudsync

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8637: the upload of queued plugin cloud snapshots.

type snapCloud struct {
	status int
	code   string
	paths  []string
	bodies []string
}

func (c *snapCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	c.paths = append(c.paths, r.URL.RequestURI())
	c.bodies = append(c.bodies, string(b))
	if c.status != 0 {
		w.WriteHeader(c.status)
		_, _ = w.Write([]byte(`{"data":null,"error":{"code":"` + c.code + `","message":"x"}}`))
		return
	}
	_, _ = w.Write([]byte(`{"data":{},"error":null}`))
}

func gateYes(context.Context, *sql.DB, string, string) (string, bool) { return "0.6.0", true }
func gateNo(context.Context, *sql.DB, string, string) (string, bool)  { return "", false }

func TestSendPluginSnapshots_8637(t *testing.T) {
	cloud := &snapCloud{}
	srv := httptest.NewServer(cloud)
	defer srv.Close()
	db := testDB(t)
	schema, err := os.ReadFile("../db/migrations/170_plugin_cloud_snapshot.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	cfg := testCfg(srv.URL)
	ctx := context.Background()
	repo := data.NewCloudSnapshotRepo(db)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	put := func(v string) {
		t.Helper()
		if _, _, err := repo.Put(ctx, "p.a", "availability", []byte(v), now); err != nil {
			t.Fatal(err)
		}
	}
	send := func(gate snapshotGate, at time.Time) { sendPluginSnapshots(ctx, cfg, db, gate, at) }
	want := func(step string, n int) {
		t.Helper()
		if len(cloud.bodies) != n {
			t.Fatalf("%s: posts = %d, want %d", step, len(cloud.bodies), n)
		}
	}

	put(`{"rev":1}`)
	send(gateNo, now)
	want("gate closed", 0)
	send(gateYes, now)
	want("first upload", 1)
	wantBody := `{"plugin_id":"p.a","plugin_version":"0.6.0","name":"availability","rev":1,"payload":{"rev":1}}`
	if cloud.bodies[0] != wantBody {
		t.Fatalf("body = %s", cloud.bodies[0])
	}
	send(gateYes, now.Add(time.Hour))
	want("nothing new", 1)

	put(`{"rev":2}`)
	send(gateYes, now.Add(time.Minute))
	want("inside the minimum gap", 1)

	cloud.status, cloud.code = http.StatusServiceUnavailable, "x"
	send(gateYes, now.Add(10*time.Minute))
	send(gateYes, now.Add(11*time.Minute))
	want("5xx is retried next round", 3)

	cloud.status, cloud.code = http.StatusForbidden, "feature_off"
	send(gateYes, now.Add(12*time.Minute))
	send(gateYes, now.Add(13*time.Minute))
	want("a refusal waits", 4)
	st, err := repo.Status(ctx, "p.a")
	if err != nil || len(st) != 1 || st[0].LastRefusal != "feature_off" || st[0].Queued != 1 {
		t.Fatalf("status = %+v %v", st, err)
	}

	cloud.status = 0
	send(gateYes, now.Add(2*time.Hour))
	want("refusal offered again after an hour", 5)
	if st, _ = repo.Status(ctx, "p.a"); st[0].Queued != 0 || st[0].LastRefusal != "" {
		t.Fatalf("status after success = %+v", st)
	}

	put(`not json`)
	send(gateYes, now.Add(3*time.Hour))
	want("bytes that are not JSON never leave", 5)
}
