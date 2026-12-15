package pages

import (
	"net/http"
	"testing"

	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7416 (H1): users.apply_elevation_required stays shop-wide so the
// bundle carries it main -> replica, but a paired till's bearer alone must
// never switch the operator proof off through /api/sync/settings/apply.
func TestSyncSettingsApply_RefusesUserApplyProofKey_7416(t *testing.T) {
	m := newSyncSettingsTestDeps(t)
	if err := m.dp.Settings.Set(t.Context(), common.KeyUserApplyProofRequired, "true"); err != nil {
		t.Fatal(err)
	}
	body := settingsApplyBody(t, syncSettingsApplyRequest{Settings: one(common.KeyUserApplyProofRequired, "false"), ActorID: "adm-1"})
	wantSyncSettingsError(t, postSyncSettingsApply(m.mux, body, syncSettingsBearer), http.StatusConflict, "main_till_only")
	if got := mustSetting(t, m.dp, common.KeyUserApplyProofRequired); got != "true" {
		t.Fatalf("proof flag = %q after refused apply, want true", got)
	}

	// A mixed batch is refused whole (as for shop.type): nothing is written.
	mixed := settingsApplyBody(t, syncSettingsApplyRequest{ActorID: "adm-1", Settings: []syncSettingKV{
		{Key: common.KeyStoreName, Value: "Corner Shop"},
		{Key: common.KeyUserApplyProofRequired, Value: "false"},
	}})
	wantSyncSettingsError(t, postSyncSettingsApply(m.mux, mixed, syncSettingsBearer), http.StatusConflict, "main_till_only")
	if got := mustSetting(t, m.dp, common.KeyStoreName); got != "" {
		t.Fatalf("store.name = %q written by a refused batch", got)
	}

	// An ordinary shop-wide key still applies.
	ok := settingsApplyBody(t, syncSettingsApplyRequest{Settings: one(common.KeyStoreName, "Corner Shop"), ActorID: "adm-1"})
	if rec := postSyncSettingsApply(m.mux, ok, syncSettingsBearer); rec.Code != http.StatusOK {
		t.Fatalf("ordinary key: status %d body %q", rec.Code, rec.Body.String())
	}
	if got := mustSetting(t, m.dp, common.KeyStoreName); got != "Corner Shop" {
		t.Fatalf("store.name = %q, want Corner Shop", got)
	}
}
