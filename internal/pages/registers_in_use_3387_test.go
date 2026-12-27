package pages

import (
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/pages/common"
)

func registerActive(t *testing.T, d *common.Deps, id string) bool {
	t.Helper()
	var n int
	if err := d.Db.QueryRow(`SELECT is_active FROM registers WHERE id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// A register an enrolled till sells on is not retired on the Registers page
// either: a shift open on that till is not visible here (ut-docs#3387).
func TestRetirePost_RegisterOfAWorkingTill(t *testing.T) {
	resetFleetCache()
	mux, d, m := ghostShop(t)
	rec := postForm(mux, "/api/registers/r-live/active", url.Values{"active": {"0"}, "reason": {"manual"}}, &m)
	if got := rec.Header().Get("Location"); got != "/registers?err=registers.error.retire_in_use" {
		t.Errorf("the row's Retire: %d %q", rec.Code, got)
	}
	postForm(mux, "/api/registers/r-live/active", url.Values{"active": {"0"}}, &m) // the edit dialog's Deactivate
	if !registerActive(t, d, "r-live") {
		t.Fatal("the working till lost its register")
	}
}

// A till that is an old entry of the account does not hold its register, on
// the page and from my.
func TestRetire_OldEntryTillDoesNotBlock(t *testing.T) {
	for _, way := range []string{"page", "my"} {
		t.Run(way, func(t *testing.T) {
			mux, d, m := ghostShop(t)
			d.Cfg = &config.Config{} // without one no account list is read
			if _, err := d.Db.Exec(`UPDATE tills SET last_seen_at = ?, enrolled_at = ? WHERE id = 'tB'`,
				time.Now().Add(-90*24*time.Hour).UTC().Format(time.RFC3339), time.Now().Add(-91*24*time.Hour).UTC().Format(time.RFC3339)); err != nil {
				t.Fatal(err)
			}
			stubFleet(t, []enroll.Device{{DeviceID: "other", TillID: "other", Name: "other"}}, []enroll.RemovedTill{{DeviceID: "dev-B", TillID: "tB"}})
			resetFleetCache()
			if _, ok := mergedTillRows(t.Context(), d, true); !ok {
				t.Fatal("no account list")
			}
			if way == "page" {
				postForm(mux, "/api/registers/r-live/active", url.Values{"active": {"0"}, "reason": {"manual"}}, &m)
			} else if _, err := cloudRetireRegister(t.Context(), d, cloudsync.ShopSetupPayload{"register_id": "r-live", "expect_name": "phone-till2"}); err != nil {
				t.Fatal(err)
			}
			if registerActive(t, d, "r-live") {
				t.Fatal("a till that is gone from the account keeps its register")
			}
		})
	}
}

// A broken or lost till with no internet here: the till is removed on the main
// till, and its register is retired with it, or can be afterwards.
func TestRetire_LostTillOffline(t *testing.T) {
	mux, d := tillsTabsMux(t, nil, errors.New("offline"))
	registerRegisters(mux, d)
	for _, unsent := range []bool{false, true} {
		dev := map[bool]string{false: devA, true: devB}[unsent]
		a := parseEnrol(t, enrolForTest(t, mux, mintEnrolTokenForTest(t, mux), "Lost "+dev[5:9], dev))
		_, err := cloudRetireRegister(t.Context(), d, cloudsync.ShopSetupPayload{"register_id": a.RegisterID, "expect_name": registerByID(t, d, a.RegisterID).Name})
		registerRefusal(t, err, "registers.error.retire_in_use")
		if unsent {
			if _, err := d.Db.Exec(`INSERT INTO sales (id, receipt_no, subtotal, total, register_id, sync_status) VALUES ('s1','R1',0,0,?,'queued')`, a.RegisterID); err != nil {
				t.Fatal(err)
			}
		}
		revokeTill(t, mux, a.TillID)
		if registerActive(t, d, a.RegisterID) != unsent {
			t.Fatalf("unsent %v: active = %v after the till was removed", unsent, !unsent)
		}
		if !unsent {
			continue
		}
		// Its sales reached the cloud later: now it can be retired by hand.
		if _, err := d.Db.Exec(`UPDATE sales SET sync_status = 'synced'`); err != nil {
			t.Fatal(err)
		}
		rec := postForm(mux, "/api/registers/"+a.RegisterID+"/active", url.Values{"active": {"0"}, "reason": {"manual"}}, nil)
		if registerActive(t, d, a.RegisterID) {
			t.Fatalf("still active: %d %q", rec.Code, rec.Header().Get("Location"))
		}
	}
}

func stubLinkedPeers(t *testing.T, peers ...fleetlink.PeerInfo) {
	t.Helper()
	old := linkedPeers
	linkedPeers = func(*common.Deps) []fleetlink.PeerInfo { return peers }
	t.Cleanup(func() { linkedPeers = old })
}

// What a till reports decides, never how quiet the register looks here: the
// sales of an additional till arrive without their register. r-g2 belonged to a
// till that was removed long ago and had its last sale 90 days ago; tB may have
// been moved to it.
func TestRetire_QuietRegisterWaitsForEveryTill(t *testing.T) {
	report := func(registers string) []fleetlink.PeerInfo {
		return []fleetlink.PeerInfo{{TillID: "tB", HasReport: true, Report: fleetlink.Report{Registers: registers}}}
	}
	for name, c := range map[string]struct {
		peers []fleetlink.PeerInfo
		want  string // the refusal, "" = retired
	}{
		"its till is off":            {nil, "registers.error.retire_tills_unknown"},
		"linked, no report yet":      {[]fleetlink.PeerInfo{{TillID: "tB"}}, "registers.error.retire_tills_unknown"},
		"an older till":              {report(""), "registers.error.retire_tills_unknown"},
		"it is on it":                {report("r-g2"), "registers.error.retire_in_use"},
		"a shift is open on it":      {report("r-g2 r-live"), "registers.error.retire_in_use"},
		"set to it, shift elsewhere": {report("r-g1 r-g2"), "registers.error.retire_in_use"},
		"it is on another":           {report("r-live"), ""},
		"it sells on none":           {report(fleetlink.NoRegister), ""},
	} {
		for _, way := range []string{"page", "my"} {
			t.Run(name+"/"+way, func(t *testing.T) {
				resetFleetCache()
				mux, d, m := ghostShop(t)
				stubLinkedPeers(t, c.peers...)
				if way == "page" {
					rec := postForm(mux, "/api/registers/r-g2/active", url.Values{"active": {"0"}, "reason": {"manual"}}, &m)
					want := "/registers"
					if c.want != "" {
						want += "?err=" + c.want
					}
					if got := rec.Header().Get("Location"); got != want {
						t.Errorf("%d %q, want %q", rec.Code, got, want)
					}
				} else if _, err := cloudRetireRegister(t.Context(), d, cloudsync.ShopSetupPayload{"register_id": "r-g2", "expect_name": "iphone-till"}); c.want != "" {
					registerRefusal(t, err, c.want)
				} else if err != nil {
					t.Error(err)
				}
				if registerActive(t, d, "r-g2") != (c.want != "") {
					t.Error("the register's state is wrong")
				}
			})
		}
	}
}
