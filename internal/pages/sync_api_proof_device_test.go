package pages

import (
	"net/http"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7654 (epic #7097, design risk 5): tills.device_id is recorded only
// from proof (a manager's approval that NAMED the device), never from the
// enrolment body. A replica claiming a device id no row holds (a pre-118
// sibling) must not get it recorded, or it could later ask for a recover of it.
func TestSyncEnroll_DeviceIDNotRecordedFromSelfAssertedBody(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncAPITestDeps(t)
	repo := data.NewTillsRepo(dp.Db)
	const sibling = "till-aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"

	// A QR/typed token (no approval) with a claimed id records nothing.
	rec := enrolForTest(t, mux, mintEnrolTokenForTest(t, mux), "Replica", sibling)
	if rec.Code != http.StatusOK {
		t.Fatalf("enrol: %d %s", rec.Code, rec.Body.String())
	}
	if row, ok, _ := repo.TillByDeviceID(t.Context(), sibling); ok {
		t.Fatalf("a self-asserted device id was recorded on %+v", row)
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM tills WHERE COALESCE(device_id,'') <> ''`).Scan(&n)
	if n != 0 {
		t.Fatalf("tills with a device id = %d, want 0", n)
	}
}

// An approval that named device A cannot be used to record device B.
func TestSyncEnroll_ApprovedForOneDeviceDoesNotRecordAnother(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp, _ := newPairingAPITestDeps(t)
	repo := data.NewTillsRepo(dp.Db)
	const named = "till-bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	const claimed = "till-cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	tok, _ := pairRequestAndApprove(t, mux, dp, "Phone", named, "", "")
	if rec := enrolForTest(t, mux, tok, "Phone", claimed); rec.Code != http.StatusOK {
		t.Fatalf("enrol: %d %s", rec.Code, rec.Body.String())
	}
	if _, ok, _ := repo.TillByDeviceID(t.Context(), claimed); ok {
		t.Fatal("the claimed (unproven) device id was recorded")
	}
	if _, ok, _ := repo.TillByDeviceID(t.Context(), named); ok {
		t.Fatal("the named id must not be recorded when the body names another")
	}
}

// The approved device itself is recorded (the proof path still works).
func TestSyncEnroll_ApprovedDeviceIDIsRecorded(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp, _ := newPairingAPITestDeps(t)
	const named = "till-dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	tok, _ := pairRequestAndApprove(t, mux, dp, "Phone", named, "", "")
	if rec := enrolForTest(t, mux, tok, "Phone", named); rec.Code != http.StatusOK {
		t.Fatalf("enrol: %d %s", rec.Code, rec.Body.String())
	}
	if _, ok, _ := data.NewTillsRepo(dp.Db).TillByDeviceID(t.Context(), named); !ok {
		t.Fatal("the approved device id was not recorded")
	}
}
