package pages

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/enroll"
)

// Independent review of #2790/#2786 (docs/code-reviews/2026-11-28-tills-verify-fable.md).

// cloudRemoveDeps is a main till with removal switched on, a manager, and a
// counter of the calls that would have reached the cloud.
func cloudRemoveDeps(t *testing.T) (*http.ServeMux, func() int, string) {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	dp.AuthSvc = auth.NewService(dp.Db)
	seed3134Users(t, dp.Db)
	t.Setenv("UT_AUTH", "")
	if err := dp.Settings.Set(context.Background(), settingCloudRemove, "1"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	old := tillsCloudRemoveCall
	tillsCloudRemoveCall = func(context.Context, *config.Config, string) error { calls++; return nil }
	t.Cleanup(func() { tillsCloudRemoveCall = old })
	selfID, err := discovery.ReportedTillID(context.Background(), dp.Settings)
	if err != nil || selfID == "" {
		t.Fatalf("own till id: %q %v", selfID, err)
	}
	dp.Cfg.Marketplace.DeviceID = "dev-self"
	return mux, func() int { return calls }, selfID
}

// The account lists the main till itself (every paired shop does). Its own
// entry has no local roster row, so without the till's own id in the merge it
// looked like an account-only ghost: a direct POST naming its device id asked
// the cloud to remove the till you are standing at.
func TestCloudRemoveNeverTargetsThisTill(t *testing.T) {
	mux, calls, selfID := cloudRemoveDeps(t)
	stubFleet(t, []enroll.Device{
		{DeviceID: "dev-self", TillID: selfID, Name: "mac-till", Role: "primary"},
		{DeviceID: "dev-ghost", TillID: "ghost-1", Name: "phone till"},
	}, nil)
	rec := postRemoval(mux, manager3134, "/api/sync/tills/cloud-remove",
		url.Values{"device_id": {"dev-self"}, "override_pin": {perm3134MgrPIN}})
	if rec.Code != http.StatusConflict || calls() != 0 {
		t.Fatalf("own entry: %d calls=%d, want 409 and no cloud call", rec.Code, calls())
	}
	// the real ghost still goes
	rec = postRemoval(mux, manager3134, "/api/sync/tills/cloud-remove",
		url.Values{"device_id": {"dev-ghost"}, "override_pin": {perm3134MgrPIN}})
	if rec.Code != http.StatusNoContent || calls() != 1 {
		t.Fatalf("ghost: %d calls=%d, want 204 and 1 call", rec.Code, calls())
	}
}

// An account entry under another till id that carries THIS till's device id
// (a stale till id for the same device) is still this till's cloud identity.
func TestCloudRemoveNeverTargetsOwnDeviceIDUnderAnotherTillID(t *testing.T) {
	mux, calls, _ := cloudRemoveDeps(t)
	stubFleet(t, []enroll.Device{{DeviceID: "dev-self", TillID: "stale-till-id", Name: "mac-till (old)"}}, nil)
	rec := postRemoval(mux, manager3134, "/api/sync/tills/cloud-remove",
		url.Values{"device_id": {"dev-self"}, "override_pin": {perm3134MgrPIN}})
	if rec.Code != http.StatusConflict || calls() != 0 {
		t.Fatalf("own device id: %d calls=%d, want 409 and no cloud call", rec.Code, calls())
	}
}

// The PIN is read from the request body only: a PIN in the URL would sit in
// access logs, proxies and history.
func TestRemovalPINNotAcceptedFromTheURL(t *testing.T) {
	mux, dp, ph := removalDeps(t)
	path := "/api/sync/tills/" + ph.TillID + "/revoke?override_pin=" + perm3134MgrPIN
	if rec := postRemoval(mux, manager3134, path, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("PIN in the query: %d, want 403", rec.Code)
	}
	if n := rowCount(t, dp, `SELECT COUNT(*) FROM tills`); n != 1 {
		t.Fatal("a PIN in the URL removed the till")
	}
}

// The audit trail records removals that happened: a second press, or an id
// that never existed, writes no till_revoked row.
func TestRevokeAuditsOnlyARealRemoval(t *testing.T) {
	mux, dp, ph := removalDeps(t)
	pin := url.Values{"override_pin": {perm3134MgrPIN}}
	for i := 0; i < 2; i++ {
		if rec := postRemoval(mux, manager3134, "/api/sync/tills/"+ph.TillID+"/revoke", pin); rec.Code != http.StatusNoContent {
			t.Fatalf("revoke %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := postRemoval(mux, manager3134, "/api/sync/tills/no-such-till/revoke", pin); rec.Code != http.StatusNoContent {
		t.Fatalf("unknown id: %d", rec.Code)
	}
	if n := rowCount(t, dp, `SELECT COUNT(*) FROM audit_log WHERE action = 'till_revoked'`); n != 1 {
		t.Fatalf("till_revoked audit rows = %d, want 1 (one real removal)", n)
	}
}
