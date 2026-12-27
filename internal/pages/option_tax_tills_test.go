package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/notify"
)

// keptRows is a notifier that holds the rows by key.
type keptRows struct {
	notify.Notifier
	m map[string]notify.Item
}

func (k keptRows) Raise(_ context.Context, it notify.Item) (string, error) {
	clear(k.m) // Supersedes
	k.m[it.Key] = it
	return it.Key, nil
}
func (k keptRows) Resolve(context.Context, string, string) error { clear(k.m); return nil }
func (k keptRows) rows() (out []notify.Item) {
	for _, it := range k.m {
		out = append(out, it)
	}
	return out
}

func TestSetOptionTaxCodes_RefusedWhileATillIsTooOld(t *testing.T) {
	ctx := context.Background()
	_, d := newSyncSalesTestDeps(t)
	for _, q := range []string{
		`INSERT INTO tax_codes (id, name, rate_basis_points) VALUES ('tx-oat', 'Oat drinks', 1900)`,
		`INSERT INTO item_modifier_groups (id, name) VALUES ('g1', 'Milk')`,
		`INSERT INTO item_modifier_options (id, group_id, name) VALUES ('o1', 'g1', 'Oat')`,
	} {
		if _, err := d.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	tills := data.NewTillsRepo(d.Db)
	for name, seen := range map[string]time.Duration{"Terrace": time.Minute, "Cellar": 40 * 24 * time.Hour} {
		id, err := tills.InsertTill(ctx, name, "hash-"+name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Db.Exec(`UPDATE tills SET last_seen_at = ?, device_id = ? WHERE id = ?`,
			time.Now().Add(-seen).UTC().Format(time.RFC3339), "dev-"+name, id); err != nil {
			t.Fatal(err)
		}
	}
	apply := func(code, unused string) error {
		_, err := cloudSetOptionTaxCodes(ctx, d, cloudsync.ShopSetupPayload{
			"group_id": "g1", "options": `[{"id":"o1","tax_code_id":"` + code + `"}]`, "unused_devices": unused})
		return err
	}
	if err := apply("tx-oat", ""); err == nil || !strings.Contains(err.Error(), "Terrace") || !strings.Contains(err.Error(), "Cellar") {
		t.Fatalf("two old tills: %v", err)
	}
	// Confirming cannot excuse a till that is in use.
	if err := apply("tx-oat", `["dev-Terrace","dev-Cellar"]`); err == nil || !strings.Contains(err.Error(), "Terrace") || strings.Contains(err.Error(), "Cellar") {
		t.Fatalf("confirmed both: %v", err)
	}
	if err := apply("", ""); err != nil {
		t.Fatalf("taking a code off: %v", err)
	}
	if _, err := d.Db.Exec(`DELETE FROM tills WHERE name = 'Terrace'`); err != nil {
		t.Fatal(err)
	}
	if err := apply("tx-oat", ""); err != nil {
		t.Fatalf("the confirmation is remembered: %v", err)
	}
}

// An additional till says on its ping that it knows option tax codes; one that
// does not raises the row that stays until it is updated or removed.
func TestOptionTaxCode_PingAndLastingWarning(t *testing.T) {
	ctx := context.Background()
	mux, d := newSyncSalesTestDeps(t)
	registerSyncAPI(mux, d)
	rec := keptRows{m: map[string]notify.Item{}}
	d.Notify = rec
	notify.SetCenterOn(true)
	t.Cleanup(func() { notify.SetCenterOn(false) })
	id, err := data.NewTillsRepo(d.Db).InsertTill(ctx, "Terrace", hashBearer("token-abc"))
	if err != nil {
		t.Fatal(err)
	}
	oldPing := func() {
		req := httptest.NewRequest(http.MethodGet, "/api/sync/ping", nil)
		req.Header.Set("Authorization", "Bearer token-abc")
		req.Header.Set(orderNoCapsHeader, data.OrderNoLocationCap)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("ping: %d", w.Code)
		}
	}
	oldPing()
	if rows := rec.rows(); len(rows) != 0 {
		t.Fatalf("no option has a code, yet: %+v", rows)
	}
	for _, q := range []string{
		`INSERT INTO tax_codes (id, name, rate_basis_points) VALUES ('tx-oat', 'Oat drinks', 1900)`,
		`INSERT INTO item_modifier_groups (id, name) VALUES ('g1', 'Milk')`,
		`INSERT INTO item_modifier_options (id, group_id, name, tax_code_id) VALUES ('o1', 'g1', 'Oat', 'tx-oat')`,
	} {
		if _, err := d.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	oldPing()
	if rows := rec.rows(); len(rows) != 1 || rows[0].Params["tills"] != "Terrace" {
		t.Fatalf("warning rows = %+v", rows)
	}
	// The till is updated: its own ping carries the capability.
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if _, err := probeLinkLevel(ctx, srv.Client(), fleetlink.Target{BaseURL: srv.URL, Bearer: "token-abc"}); err != nil {
		t.Fatal(err)
	}
	var caps string
	if err := d.Db.QueryRow(`SELECT caps FROM till_capabilities WHERE till_id = ?`, id).Scan(&caps); err != nil || !strings.Contains(caps, data.OptionTaxCodeCap) {
		t.Fatalf("caps %q %v", caps, err)
	}
	if rows := rec.rows(); len(rows) != 0 {
		t.Fatalf("the warning stays: %+v", rows)
	}
}
