package pages

import (
	"net/http"
	"testing"

	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7417: users.apply_pin_recheck is shop-wide (the bundle carries it
// main -> replica) but a paired till's bearer must never flip it.
func TestApply_PinSealedFromPairedTill_SettingRefused(t *testing.T) {
	m := newSyncSettingsTestDeps(t)
	if err := m.dp.Settings.Set(t.Context(), common.KeyUserApplyPINRecheck, "true"); err != nil {
		t.Fatal(err)
	}
	body := settingsApplyBody(t, syncSettingsApplyRequest{Settings: one(common.KeyUserApplyPINRecheck, "false"), ActorID: "adm-1"})
	wantSyncSettingsError(t, postSyncSettingsApply(m.mux, body, syncSettingsBearer), http.StatusConflict, "main_till_only")
	if got := mustSetting(t, m.dp, common.KeyUserApplyPINRecheck); got != "true" {
		t.Fatalf("recheck flag = %q after refused apply, want true", got)
	}
}
