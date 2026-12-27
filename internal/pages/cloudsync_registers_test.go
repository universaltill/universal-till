package pages

import (
	"errors"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
)

func registerRefusal(t *testing.T, err error, key string) {
	t.Helper()
	var re *cloudsync.ReasonError
	if !errors.As(err, &re) || re.Key != key {
		t.Fatalf("err = %v, want reason %s", err, key)
	}
}

// Adding from my. (ut-docs#3387): once however often the message comes, never
// a second register of the same name.
func TestCloudSaveRegister_Adds(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	p := cloudsync.ShopSetupPayload{"new_id": "11111111-1111-4111-8111-111111111111", "name": " Bar "}
	for range 2 {
		if _, err := cloudSaveRegister(t.Context(), dp, p); err != nil {
			t.Fatal(err)
		}
	}
	if r := registerByID(t, dp, "11111111-1111-4111-8111-111111111111"); r.Name != "Bar" || !r.IsActive {
		t.Fatalf("%+v", r)
	}
	var audits int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'register' AND action = 'register_create'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit rows %d, %v", audits, err)
	}
	_, err := cloudSaveRegister(t.Context(), dp, cloudsync.ShopSetupPayload{"new_id": "22222222-2222-4222-8222-222222222222", "name": "Bar"})
	registerRefusal(t, err, "registers.error.name_used")
	for _, bad := range []cloudsync.ShopSetupPayload{{"new_id": "x", "name": " "}, {"name": "Y"}, {"id": "a", "new_id": "b", "name": "Y"}, {"new_id": "not-an-id", "name": "Y"}} {
		_, err = cloudSaveRegister(t.Context(), dp, bad)
		registerRefusal(t, err, "registers.error.required")
	}
	_, err = cloudSaveRegister(t.Context(), dp, cloudsync.ShopSetupPayload{"new_id": "x", "name": "A\nB"})
	registerRefusal(t, err, "common.error.name_invalid_characters")
}

func TestCloudSaveRegister_RenamesWhatWasSeen(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	id, err := data.NewPOSRepo(dp.Db).CreateRegister(t.Context(), "Front", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = cloudSaveRegister(t.Context(), dp, cloudsync.ShopSetupPayload{"id": id, "name": "Bar", "expect_name": "Old"})
	registerRefusal(t, err, "registers.error.changed")
	if r := registerByID(t, dp, id); r.Name != "Front" {
		t.Fatalf("overwritten: %+v", r)
	}
	for range 2 { // the second finds the wanted name: done
		if _, err = cloudSaveRegister(t.Context(), dp, cloudsync.ShopSetupPayload{"id": id, "name": "Bar", "expect_name": "Front"}); err != nil {
			t.Fatal(err)
		}
	}
	if r := registerByID(t, dp, id); r.Name != "Bar" {
		t.Fatalf("%+v", r)
	}
	_, err = cloudSaveRegister(t.Context(), dp, cloudsync.ShopSetupPayload{"id": "gone", "name": "Z", "expect_name": "Z"})
	registerRefusal(t, err, "registers.error.not_found")
	other, err := data.NewPOSRepo(dp.Db).CreateRegister(t.Context(), "Garden", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = cloudSaveRegister(t.Context(), dp, cloudsync.ShopSetupPayload{"id": other, "name": "Bar", "expect_name": "Garden"})
	registerRefusal(t, err, "registers.error.name_used")
}

// An additional till's registers come from the main till: it changes none.
func TestCloudRegisters_AdditionalTillRefuses(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	if err := dp.Settings.Set(t.Context(), "sync.primary_url", "http://main-till"); err != nil {
		t.Fatal(err)
	}
	_, err := cloudSaveRegister(t.Context(), dp, cloudsync.ShopSetupPayload{"new_id": "11111111-1111-4111-8111-111111111111", "name": "Bar"})
	registerRefusal(t, err, "registers.error.replica_use_primary")
	_, err = cloudRetireRegister(t.Context(), dp, cloudsync.ShopSetupPayload{"register_id": "x", "expect_name": "x"})
	registerRefusal(t, err, "registers.error.replica_use_primary")
}

// Retiring keeps the till's own refusals and never deletes a row.
func TestCloudRetireRegister(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	repo := data.NewPOSRepo(dp.Db)
	own, err := repo.EnsureRegister(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	id, err := repo.CreateRegister(t.Context(), "Bar", nil)
	if err != nil {
		t.Fatal(err)
	}
	retire := func(id, seen string) error {
		_, err := cloudRetireRegister(t.Context(), dp, cloudsync.ShopSetupPayload{"register_id": id, "expect_name": seen})
		return err
	}
	registerRefusal(t, retire(own, registerByID(t, dp, own).Name), "registers.error.retire_self")
	registerRefusal(t, retire("gone", "x"), "registers.error.not_found")
	registerRefusal(t, retire(id, "Old name"), "registers.error.changed")
	registerRefusal(t, retire(id, ""), "registers.error.changed")
	if !registerByID(t, dp, id).IsActive {
		t.Fatal("retired a register that was changed since")
	}
	if _, err := dp.Db.Exec(`PRAGMA foreign_keys = OFF; INSERT INTO shifts (id, register_id, cashier_id, opened_at) VALUES ('s1', ?, 'u1', '2026-12-27T08:00:00Z')`, id); err != nil {
		t.Fatal(err)
	}
	registerRefusal(t, retire(id, "Bar"), "registers.error.retire_open_shift")
	if !registerByID(t, dp, id).IsActive {
		t.Fatal("retired with an open shift")
	}
	if _, err := dp.Db.Exec(`UPDATE shifts SET closed_at = '2026-12-27T18:00:00Z' WHERE id = 's1'`); err != nil {
		t.Fatal(err)
	}
	for range 2 { // again: retired already, done
		if err := retire(id, "Bar"); err != nil {
			t.Fatal(err)
		}
	}
	if registerByID(t, dp, id).IsActive {
		t.Fatal("still active")
	}
	var shifts int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM shifts WHERE register_id = ?`, id).Scan(&shifts); err != nil || shifts != 1 {
		t.Fatalf("its history: %d, %v", shifts, err)
	}
}

// Shifts stay on the till they were opened on, so the main till cannot see one
// on an additional till. While a till still uses a register, it is not retired
// from my.; once that till is removed, it can be.
func TestCloudRetireRegister_AnotherTillUsesIt(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	repo := data.NewPOSRepo(dp.Db)
	if _, err := repo.EnsureRegister(t.Context()); err != nil {
		t.Fatal(err)
	}
	id, name, err := repo.CreateRegisterForEnrolment(t.Context(), "Bar")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO tills (id, name, bearer_hash) VALUES ('t1', 'Bar till', 'h')`,
		`INSERT INTO register_devices (register_id, till_id, source) VALUES ('` + id + `', 't1', 'enrol') ON CONFLICT(register_id) DO UPDATE SET till_id = 't1'`,
	} {
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	retire := func() error {
		_, err := cloudRetireRegister(t.Context(), dp, cloudsync.ShopSetupPayload{"register_id": id, "expect_name": name})
		return err
	}
	registerRefusal(t, retire(), "registers.error.retire_in_use")
	if !registerByID(t, dp, id).IsActive {
		t.Fatal("retired the register of a working till")
	}
	if _, err := dp.Db.Exec(`DELETE FROM tills WHERE id = 't1'`); err != nil {
		t.Fatal(err)
	}
	if err := retire(); err != nil {
		t.Fatal(err)
	}
}
