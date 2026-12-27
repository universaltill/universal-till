package pages

import (
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/settings"
)

// An additional till that became the main till still has its own row in its
// list of tills and never links to itself: it must not wait for its own word
// (ut-docs#3387). Every other till is still asked.
func TestRetire_PromotedTillDoesNotWaitForItself(t *testing.T) {
	for _, c := range []struct {
		name   string
		second bool
		want   string
	}{{"the only till", false, ""}, {"another till is off", true, "registers.error.retire_tills_unknown"}} {
		t.Run(c.name, func(t *testing.T) {
			main, sat := newCloudSyncTestDeps(t), newCloudSyncTestDeps(t)
			ctx := t.Context()
			repo := data.NewPOSRepo(main.Db)
			if _, err := repo.EnsureRegister(ctx); err != nil {
				t.Fatal(err)
			}
			own, ownName, err := repo.CreateRegisterForEnrolment(ctx, "Bar")
			if err != nil {
				t.Fatal(err)
			}
			const spare = "44444444-4444-4444-8444-444444444444"
			if err := repo.CreateRegisterWithID(ctx, spare, "Spare"); err != nil {
				t.Fatal(err)
			}
			tillID, err := data.NewTillsRepo(main.Db).InsertTill(ctx, "Bar", hashBearer("tok"))
			if err != nil {
				t.Fatal(err)
			}
			if c.second {
				if _, err := data.NewTillsRepo(main.Db).InsertTill(ctx, "Kitchen", hashBearer("tok2")); err != nil {
					t.Fatal(err)
				}
			}
			st := settings.NewStore(sat.Db)
			for k, v := range map[string]string{"sync.primary_url": "http://main.test", "sync.till_id": tillID, "sync.bearer": "tok", pos.SettingsKeyTillRegisterID: own} {
				if err := st.Set(ctx, k, v); err != nil {
					t.Fatal(err)
				}
			}
			b, err := data.NewSyncAdminRepo(main.Db).DumpAdmin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := data.NewSyncAdminRepo(sat.Db).ApplyAdminWithResult(ctx, b); err != nil {
				t.Fatal(err)
			}
			if err := data.NewSettingsRepo(sat.Db).PromoteReplica(ctx); err != nil {
				t.Fatal(err)
			}
			// It keeps its own register: nobody picks it again.
			if got, err := pos.ResolveTillRegisterID(ctx, sat.Db, st); err != nil || got != own {
				t.Fatalf("own register after becoming the main till = %q, %v; want %q", got, err, own)
			}
			retire := func(id, name string) error {
				_, err := cloudRetireRegister(ctx, sat, cloudsync.ShopSetupPayload{"register_id": id, "expect_name": name})
				return err
			}
			registerRefusal(t, retire(own, ownName), "registers.error.retire_self")
			err = retire(spare, "Spare")
			if c.want != "" {
				registerRefusal(t, err, c.want)
			} else if err != nil {
				t.Fatal(err)
			}
			if registerByID(t, sat, spare).IsActive != (c.want != "") {
				t.Fatal("the spare register has the wrong state")
			}
		})
	}
}
