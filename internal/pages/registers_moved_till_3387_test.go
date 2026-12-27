package pages

import (
	"database/sql"
	"net/http"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/settings"
)

// A manager can put an additional till on another register in its Settings
// after it joined, and a shift stays on the register it was opened on. The main
// till asks the till itself (its link report), not only how it joined
// (ut-docs#3387).
func TestRetire_FollowsTheRegisterATillIsOnNow(t *testing.T) {
	m := &restartableMain{dp: newSyncPairingGateTestDeps(t)}
	m.start(t)
	t.Cleanup(func() { m.stop() })
	ctx := t.Context()
	repo := data.NewPOSRepo(m.dp.Db)
	if _, err := repo.EnsureRegister(ctx); err != nil {
		t.Fatal(err)
	}
	joined, joinedName, err := repo.CreateRegisterForEnrolment(ctx, "Bar")
	if err != nil {
		t.Fatal(err)
	}
	const terrace, spare = "33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444"
	for id, name := range map[string]string{terrace: "Terrace", spare: "Spare"} {
		if err := repo.CreateRegisterWithID(ctx, id, name); err != nil {
			t.Fatal(err)
		}
	}
	tillID, err := data.NewTillsRepo(m.dp.Db).InsertTill(ctx, "Till 2", hashBearer("token-abc"))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.LinkRegisterDevice(ctx, nil, joined, "dev-1", tillID, data.RegisterLinkEnrol); err != nil {
		t.Fatal(err)
	}
	retire := func(id, name string) error {
		_, err := cloudRetireRegister(ctx, m.dp, cloudsync.ShopSetupPayload{"register_id": id, "expect_name": name})
		return err
	}

	// Not connected: nobody knows which register it is on.
	registerRefusal(t, retire(spare, "Spare"), "registers.error.retire_tills_unknown")
	registerRefusal(t, retire(joined, joinedName), "registers.error.retire_in_use")

	opts := fastLinkClientOptions()
	opts.ReportEvery, opts.RecheckEvery = time.Hour, time.Hour // only a change made here is sent
	replica := linkReplica(t, m.srv.URL, tillID, opts)
	replica.AuthSvc = auth.NewService(replica.Db)
	st := settings.NewStore(replica.Db)
	if err := st.Set(ctx, pos.SettingsKeyTillRegisterID, joined); err != nil {
		t.Fatal(err)
	}
	if err := data.NewPOSRepo(replica.Db).CreateRegisterWithID(ctx, terrace, "Terrace"); err != nil {
		t.Fatal(err)
	}
	if err := data.NewPOSRepo(replica.Db).CreateRegisterWithID(ctx, joined, joinedName); err != nil {
		t.Fatal(err)
	}
	runReplica(t, replica, time.Hour, time.Hour)
	reported := func() string {
		for _, p := range m.dp.Link.Peers() {
			if p.HasReport {
				return p.Report.Registers
			}
		}
		return ""
	}
	if !waitFor(t, 3*time.Second, func() bool { return reported() == joined }) {
		t.Fatalf("reported %q", reported())
	}
	registerRefusal(t, retire(joined, joinedName), "registers.error.retire_in_use")

	both := min(joined, terrace) + " " + max(joined, terrace) // the report is sorted, the joined id random
	// Moved while a shift is open on the first register: it is on both.
	if _, err := replica.Db.Exec(`PRAGMA foreign_keys = OFF; INSERT INTO shifts (id, register_id, cashier_id, opened_at) VALUES ('s1', ?, 'u1', datetime('now'))`, joined); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerSettings(mux, replica)
	if rec := postForm(mux, "/api/settings/till-register", map[string][]string{"register_id": {terrace}}, &auth.User{ID: "m1", Role: "manager"}); rec.Code >= 300 {
		t.Fatalf("till-register: %d %s", rec.Code, rec.Body.String())
	}
	if !waitFor(t, 3*time.Second, func() bool { return reported() == both }) {
		t.Fatalf("reported %q", reported())
	}
	registerRefusal(t, retire(terrace, "Terrace"), "registers.error.retire_in_use")
	registerRefusal(t, retire(joined, joinedName), "registers.error.retire_in_use")

	// Off again: its last report no longer counts, it may be moved meanwhile.
	m.stop()
	if !waitFor(t, 3*time.Second, func() bool { return len(m.dp.Link.Peers()) == 0 }) {
		t.Fatal("still linked")
	}
	registerRefusal(t, retire(spare, "Spare"), "registers.error.retire_tills_unknown")
	m.start(t)
	if !waitFor(t, 5*time.Second, func() bool { return reported() == both }) {
		t.Fatalf("after the restart: reported %q", reported())
	}

	// A register no till is on can go, and so can the one it left.
	if err := retire(spare, "Spare"); err != nil {
		t.Fatal(err)
	}
	if _, err := replica.Db.Exec(`UPDATE shifts SET closed_at = datetime('now')`); err != nil {
		t.Fatal(err)
	}
	replica.LinkClient.Redial()
	if !waitFor(t, 3*time.Second, func() bool { return reported() == terrace }) {
		t.Fatalf("reported %q", reported())
	}
	if err := retire(joined, joinedName); err != nil {
		t.Fatal(err)
	}
	if !registerByID(t, m.dp, terrace).IsActive || registerByID(t, m.dp, spare).IsActive {
		t.Fatal("the wrong register is retired")
	}

	// A shift can be opened on another register than the till's own: the main
	// till hears of it at once.
	const corner = "55555555-5555-4555-8555-555555555555"
	for _, db := range []*sql.DB{m.dp.Db, replica.Db} {
		if err := data.NewPOSRepo(db).CreateRegisterWithID(ctx, corner, "Corner"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := replica.Db.Exec(`INSERT INTO users (id, username, display_name, role, is_active) VALUES ('c1', 'c1', 'Sam', 'cashier', 1)`); err != nil {
		t.Fatal(err)
	}
	registerShiftsAPI(mux, replica)
	if rec := postForm(mux, "/api/shifts/open", map[string][]string{"register_id": {corner}, "cashier_id": {"c1"}, "opening_cash": {"0"}}, &auth.User{ID: "c1", Role: "cashier"}); rec.Code >= 300 {
		t.Fatalf("open shift: %d %s", rec.Code, rec.Body.String())
	}
	if !waitFor(t, 3*time.Second, func() bool { return reported() == terrace+" "+corner }) {
		t.Fatalf("after opening a shift: reported %q", reported())
	}
	registerRefusal(t, retire(corner, "Corner"), "registers.error.retire_in_use")
}
