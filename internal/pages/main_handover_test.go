package pages

import (
	"context"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/handover"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ADR-0234 sections 4, 5, 10, 11 (ut-docs#7374, #7376, #7369 at the till).

const (
	newMainAddr = "192.168.1.20:8080"
	selfDevice  = "dev-self"
)

func seedHandoverTill(t *testing.T, dp *common.Deps, enabled bool, primary string) {
	t.Helper()
	ctx := context.Background()
	for k, v := range map[string]string{"marketplace.device_id": selfDevice, "sync.primary_url": primary} {
		if err := dp.Settings.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	if enabled {
		if err := dp.Settings.Set(ctx, handover.SettingEnabled, "1"); err != nil {
			t.Fatal(err)
		}
	}
}

func scalar(t *testing.T, dp *common.Deps, q string, args ...any) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMainHandover_FlagOffChangesNothing(t *testing.T) {
	_, dp := newSyncAPITestDeps(t)
	seedHandoverTill(t, dp, false, "") // a main
	got := applyMainDesignation(context.Background(), dp, handover.Designation{MainDeviceID: "dev-b", LANAddress: newMainAddr, LinkVersion: 3})
	if got != handover.ActionNone || dp.SyncPrimaryURL(context.Background()) != "" {
		t.Fatalf("flag off: action=%v primary=%q, want none and still main", got, dp.SyncPrimaryURL(context.Background()))
	}
	if n := scalar(t, dp, `SELECT COUNT(*) FROM audit_log WHERE action = ?`, fiscalChangeAction); n != 0 {
		t.Fatalf("change log rows = %d, want 0", n)
	}
}

// #7369 at the till: the cloud designates another device, so this former main
// stops being a main (never two mains), keeps its sales and their till_id, and
// the change is logged with date and time.
func TestMainHandover_OldMainDemotesInPlaceKeepsRecords(t *testing.T) {
	_, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	seedHandoverTill(t, dp, true, "")
	if _, err := dp.Db.Exec(`INSERT INTO sales (id, receipt_no, status, till_id, subtotal, total) VALUES ('s1','R-1','completed','till-old',100,100)`); err != nil {
		t.Fatalf("seed sale: %v", err)
	}
	got := applyMainDesignation(ctx, dp, handover.Designation{MainDeviceID: "dev-b", LANAddress: newMainAddr, LinkVersion: 4})
	if got != handover.ActionDemote {
		t.Fatalf("action = %v, want demote", got)
	}
	if p := dp.SyncPrimaryURL(ctx); p != "http://"+newMainAddr {
		t.Fatalf("sync.primary_url = %q, want the new main", p)
	}
	if f, _, _ := dp.Settings.Get(ctx, handover.SettingFollowedDevice); f != "dev-b" {
		t.Fatalf("followed = %q", f)
	}
	if n := scalar(t, dp, `SELECT COUNT(*) FROM sales WHERE id='s1' AND till_id='till-old'`); n != 1 {
		t.Fatal("a handover must keep every sale and its till_id")
	}
	var at, data string
	if err := dp.Db.QueryRow(`SELECT created_at, data_json FROM audit_log WHERE action = ?`, fiscalChangeAction).Scan(&at, &data); err != nil {
		t.Fatalf("no change log entry: %v", err)
	}
	for _, want := range []string{`"old_till":"` + selfDevice + `"`, `"new_till":"dev-b"`, `"reason":"cloud_designation"`, `"link_version":4`, `"at":"`} {
		if !strings.Contains(data, want) {
			t.Errorf("entry %s lacks %s", data, want)
		}
	}
	// Same designation again: nothing more happens (no second entry).
	if again := applyMainDesignation(ctx, dp, handover.Designation{MainDeviceID: "dev-b", LANAddress: newMainAddr, LinkVersion: 4}); again != handover.ActionNone {
		t.Fatalf("repeat action = %v, want none", again)
	}
	if n := scalar(t, dp, `SELECT COUNT(*) FROM audit_log WHERE action = ?`, fiscalChangeAction); n != 1 {
		t.Fatalf("change log rows = %d, want 1", n)
	}
}

func TestMainHandover_DesignatedReplicaBecomesMain(t *testing.T) {
	_, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	seedHandoverTill(t, dp, true, "http://192.168.1.10:8080")
	if got := applyMainDesignation(ctx, dp, handover.Designation{MainDeviceID: selfDevice, LinkVersion: 5}); got != handover.ActionBecomeMain {
		t.Fatalf("action = %v, want become_main", got)
	}
	if p := dp.SyncPrimaryURL(ctx); p != "" {
		t.Fatalf("still a replica of %q", p)
	}
	if n := scalar(t, dp, `SELECT COUNT(*) FROM audit_log WHERE action = ? AND data_json LIKE '%"new_till":"`+selfDevice+`"%'`, fiscalChangeAction); n != 1 {
		t.Fatalf("change log rows = %d, want 1", n)
	}
}

func TestMainHandover_AdditionalTillFollowsAndSatelliteWaitsForAddress(t *testing.T) {
	_, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	seedHandoverTill(t, dp, true, "http://192.168.1.10:8080")
	if got := applyMainDesignation(ctx, dp, handover.Designation{MainDeviceID: "dev-b", LinkVersion: 6}); got != handover.ActionWait {
		t.Fatalf("no address: action = %v, want wait", got)
	}
	if p := dp.SyncPrimaryURL(ctx); p != "http://192.168.1.10:8080" {
		t.Fatalf("a till with no address must keep its main, got %q", p)
	}
	if got := applyMainDesignation(ctx, dp, handover.Designation{MainDeviceID: "dev-b", LANAddress: newMainAddr, LinkVersion: 6}); got != handover.ActionFollow {
		t.Fatalf("action = %v, want follow", got)
	}
	if p := dp.SyncPrimaryURL(ctx); p != "http://"+newMainAddr {
		t.Fatalf("primary = %q", p)
	}
	// Following is not a change of the recording main: no log entry here.
	if n := scalar(t, dp, `SELECT COUNT(*) FROM audit_log WHERE action = ?`, fiscalChangeAction); n != 0 {
		t.Fatalf("a follower wrote %d change log rows", n)
	}
}

// ADR-0234 section 10: the Local shop's manual promote logs the change too and
// a German fiscal till shows the TSE card guidance; any other till shows none.
func TestSyncPromote_LocalShopLogsChangeAndShowsTSEGuidance(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	ctx := context.Background()
	seedHandoverTill(t, dp, false, "http://192.168.1.10:8080")
	rec := postPromote(mux)
	if rec.Code != 200 {
		t.Fatalf("code=%d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `role="note"`) {
		t.Fatal("a non-German till must not see the TSE guidance")
	}
	if n := scalar(t, dp, `SELECT COUNT(*) FROM audit_log WHERE action = ? AND data_json LIKE '%local_promote%'`, fiscalChangeAction); n != 1 {
		t.Fatalf("change log rows = %d, want 1", n)
	}

	mux2, dp2 := newSyncAPITestDeps(t)
	seedHandoverTill(t, dp2, false, "http://192.168.1.10:8080")
	if err := dp2.Settings.Set(ctx, fiscal.SigningDeviceConfiguredKey("DE"), "1"); err != nil {
		t.Fatal(err)
	}
	rec = postPromote(mux2)
	if !strings.Contains(rec.Body.String(), "TSE memory card") {
		t.Fatalf("German till lacks the TSE guidance: %s", rec.Body.String())
	}
}
