package pages

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/fleetlink"
)

func tillOn(tillID, registers string) fleetlink.PeerInfo {
	return fleetlink.PeerInfo{TillID: tillID, HasReport: true, Report: fleetlink.Report{Registers: registers}}
}

// The clean-up goes by where the tills say they sell, not by the register a
// till joined with (ut-docs#9001). r-g1's own till is long gone, and it looks
// quiet here: sales of an additional till arrive without their register.
func TestAutoRetire_AsksTheTills(t *testing.T) {
	for name, c := range map[string]struct {
		peers  []fleetlink.PeerInfo
		active bool
	}{
		"another till was moved to it": {[]fleetlink.PeerInfo{tillOn("tB", "r-g1")}, true},
		"the other till is off":        {nil, true},
		"an older till":                {[]fleetlink.PeerInfo{tillOn("tB", "")}, true},
		"the other till is elsewhere":  {[]fleetlink.PeerInfo{tillOn("tB", "r-live")}, false},
	} {
		t.Run(name, func(t *testing.T) {
			resetFleetCache()
			_, d, _ := ghostShop(t)
			stubLinkedPeers(t, c.peers...)
			if err := d.Settings.Set(t.Context(), settingAutoRetireEnabled, "1"); err != nil {
				t.Fatal(err)
			}
			maybeAutoRetireRegisters(t.Context(), d, oldEntryRows("tA", "tC"), true)
			if got := registerActive(t, d, "r-g1"); got != c.active {
				t.Fatalf("active = %v, want %v", got, c.active)
			}
		})
	}
}

// An old entry of the account that the caller has just read holds nothing up.
func TestAutoRetire_OldEntryTillDoesNotBlock(t *testing.T) {
	resetFleetCache()
	_, d, _ := ghostShop(t)
	if err := d.Settings.Set(t.Context(), settingAutoRetireEnabled, "1"); err != nil {
		t.Fatal(err)
	}
	maybeAutoRetireRegisters(t.Context(), d, oldEntryRows("tA", "tB", "tC"), true)
	if registerActive(t, d, "r-g1") {
		t.Fatal("waits for a till that is gone from the account")
	}
}

// Removing a till always removes it. Its register is retired only when no
// other till sells on it or may do so (ut-docs#9001).
func TestRemoveTill_KeepsTheRegisterAnotherTillIsOn(t *testing.T) {
	for name, c := range map[string]struct {
		others []string // what the other till reports, none = off
		active bool
		why    string
	}{
		"another till was moved to it": {[]string{"JOINED"}, true, "a till still uses this register"},
		"the other till is off":        {nil, true, "a till has not said which register it uses"},
		"the other till is elsewhere":  {[]string{"elsewhere"}, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			mux, d := tillsTabsMux(t, nil, nil)
			gone := parseEnrol(t, enrolForTest(t, mux, mintEnrolTokenForTest(t, mux), "Old bar", devA))
			other := parseEnrol(t, enrolForTest(t, mux, mintEnrolTokenForTest(t, mux), "Terrace", devB))
			// The removed till is still linked and on its register: that holds nothing up.
			peers := []fleetlink.PeerInfo{tillOn(gone.TillID, gone.RegisterID)}
			for _, on := range c.others {
				if on == "JOINED" {
					on = gone.RegisterID
				}
				peers = append(peers, tillOn(other.TillID, on))
			}
			stubLinkedPeers(t, peers...)
			revokeTill(t, mux, gone.TillID)
			if n := rowCount(t, d, `SELECT COUNT(*) FROM tills WHERE id = ?`, gone.TillID); n != 0 {
				t.Fatal("the till was not removed")
			}
			if got := registerActive(t, d, gone.RegisterID); got != c.active {
				t.Fatalf("active = %v, want %v", got, c.active)
			}
			if n := rowCount(t, d, `SELECT COUNT(*) FROM audit_log WHERE action = 'register_retire_skipped' AND entity_id = ? AND json_extract(data_json, '$.why') = ?`, gone.RegisterID, c.why); (n == 1) != c.active {
				t.Fatalf("%d log rows saying %q", n, c.why)
			}
		})
	}
}

// Tills removed with one press do not wait for each other; one that is not
// among them still counts. Unseen for 10 days: not an old entry yet (30), so
// only the press itself says that they are gone.
func TestRemoveStaleTills_DoNotWaitForEachOther(t *testing.T) {
	for _, keepOne := range []bool{false, true} {
		t.Run(map[bool]string{false: "all go", true: "one more is off"}[keepOne], func(t *testing.T) {
			mux, d := tillsTabsMux(t, []enroll.Device{{DeviceID: "other", TillID: "other", Name: "other"}}, nil)
			a := parseEnrol(t, enrolForTest(t, mux, mintEnrolTokenForTest(t, mux), "Old bar", devA))
			b := parseEnrol(t, enrolForTest(t, mux, mintEnrolTokenForTest(t, mux), "Old terrace", devB))
			old := time.Now().Add(-10 * 24 * time.Hour).UTC().Format(time.RFC3339)
			if _, err := d.Db.Exec(`UPDATE tills SET last_seen_at = ?1, enrolled_at = ?1`, old); err != nil {
				t.Fatal(err)
			}
			if keepOne {
				if _, err := d.Db.Exec(`INSERT INTO tills (id, name, bearer_hash) VALUES ('t-new','Kitchen','h9')`); err != nil {
					t.Fatal(err)
				}
			}
			removeStale(t, mux, a.TillID, b.TillID)
			if n := rowCount(t, d, `SELECT COUNT(*) FROM tills WHERE id IN (?, ?)`, a.TillID, b.TillID); n != 0 {
				t.Fatalf("%d of the two tills left", n)
			}
			for _, reg := range []string{a.RegisterID, b.RegisterID} {
				if registerActive(t, d, reg) != keepOne {
					t.Fatalf("register %s: active = %v", reg, !keepOne)
				}
			}
		})
	}
}

func removeStale(t *testing.T, mux *http.ServeMux, ids ...string) {
	t.Helper()
	rec := postForm(mux, "/api/sync/tills/revoke-stale", url.Values{"id": ids, "override_pin": {dataAPITestManagerPIN}}, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoke-stale: %d %s", rec.Code, rec.Body.String())
	}
}
