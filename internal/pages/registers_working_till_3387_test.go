package pages

import (
	"errors"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/settings"
)

// A working additional till with an open shift. moved: a manager there put it
// on another register in its Settings after it joined.
func TestRetire_WorkingTillKeepsItsRegister(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(map[bool]string{false: "as joined", true: "moved in its settings"}[moved], func(t *testing.T) {
			main, sat := newCloudSyncTestDeps(t), newCloudSyncTestDeps(t)
			ctx := t.Context()
			repo := data.NewPOSRepo(main.Db)
			own, err := repo.EnsureRegister(ctx)
			if err != nil {
				t.Fatal(err)
			}
			id, name, err := repo.CreateRegisterForEnrolment(ctx, "Bar")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := main.Db.Exec(`INSERT INTO tills (id, name, bearer_hash) VALUES ('t1', 'Bar', 'h')`); err != nil {
				t.Fatal(err)
			}
			if err := repo.LinkRegisterDevice(ctx, nil, id, "dev-1", "t1", data.RegisterLinkEnrol); err != nil {
				t.Fatal(err)
			}
			if moved {
				id, name = "33333333-3333-4333-8333-333333333333", "Terrace"
				if err := repo.CreateRegisterWithID(ctx, id, name); err != nil {
					t.Fatal(err)
				}
			}
			st := settings.NewStore(sat.Db)
			if err := st.Set(ctx, "sync.primary_url", "http://main.test"); err != nil {
				t.Fatal(err)
			}
			sync := func() {
				b, err := data.NewSyncAdminRepo(main.Db).DumpAdmin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := data.NewSyncAdminRepo(sat.Db).ApplyAdminWithResult(ctx, b); err != nil {
					t.Fatal(err)
				}
			}
			sync()
			if err := st.Set(ctx, pos.SettingsKeyTillRegisterID, id); err != nil {
				t.Fatal(err)
			}
			if _, err := sat.Db.Exec(`PRAGMA foreign_keys = OFF; INSERT INTO shifts (id, register_id, cashier_id, opened_at) VALUES ('s1', ?, 'u1', datetime('now'))`, id); err != nil {
				t.Fatal(err)
			}
			_, err = cloudRetireRegister(ctx, main, cloudsync.ShopSetupPayload{"register_id": id, "expect_name": name})
			sync()
			got, rerr := pos.ResolveTillRegisterID(ctx, sat.Db, st)
			t.Logf("retire err = %v; till resolves %q (%v), ambiguous %v; its register %q, main's %q",
				err, got, rerr, errors.Is(rerr, pos.ErrRegisterIdentityAmbiguous), id, own)
			if got != id {
				t.Errorf("the additional till lost its register with an open shift")
			}
		})
	}
}
