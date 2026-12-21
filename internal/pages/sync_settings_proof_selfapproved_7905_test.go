package pages

import (
	"net/http"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Tester (ut-docs#7905): an elevation whose approver IS the actor proves the
// actor, so the fiscal-authority checks still pass with the switch on. Kills
// the mutation `actorProven := !proofOn || in.ApproverID == ""`, which no
// other _7905 test caught.
func TestSyncSettingsProof_FlagOn_SelfApprovedFiscalKeyAllowed_7905(t *testing.T) {
	cases := []struct {
		name string
		kv   []syncSettingKV
		seed func(t *testing.T, m *syncSettingsMain)
		want func(t *testing.T, m *syncSettingsMain)
	}{
		{"override clear", one(fiscal.KeyOverrideUntil, ""), nil, nil},
		{"country change", one(common.KeyCountry, "GB"),
			func(t *testing.T, m *syncSettingsMain) { seedMainCountry(t, m.dp, "DE", true) },
			func(t *testing.T, m *syncSettingsMain) {
				if got := mustSetting(t, m.dp, common.KeyCountry); got != "GB" {
					t.Fatalf("country = %q, want GB", got)
				}
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := settingsProofFixture(t)
			if c.seed != nil {
				c.seed(t, m)
			}
			in := syncSettingsApplyRequest{Settings: c.kv, ActorID: "adm-1", ApproverID: "adm-1", ActorPIN: settingsProofAdminPIN}
			if rec := postSyncSettingsApplyTLS(m.mux, settingsApplyBody(t, in), syncSettingsBearer); rec.Code != http.StatusOK {
				t.Fatalf("self-approved actor: status %d body %q, want 200", rec.Code, rec.Body.String())
			}
			if c.want != nil {
				c.want(t, m)
			}
		})
	}
}

// Tester (ut-docs#7905): switch off, a wrong actor_pin over TLS from an
// elevated fiscal save is ignored exactly as today -- applied, no guess
// counted, no refusal audit.
func TestSyncSettingsProof_FlagOff_TLSWrongPINIgnored_7905(t *testing.T) {
	m := newSyncSettingsTestDeps(t)
	lim, _ := useProofLimiter(t)
	insertTestUserWithPIN(t, m.dp.Db, "ap-1", "ap1", "Approver", "admin", "")
	in := syncSettingsApplyRequest{Settings: one(fiscal.KeyOverrideUntil, ""), ActorID: "adm-1", ApproverID: "ap-1", ActorPIN: "0000"}
	if rec := postSyncSettingsApplyTLS(m.mux, settingsApplyBody(t, in), syncSettingsBearer); rec.Code != http.StatusOK {
		t.Fatalf("switch off: status %d body %q, want 200", rec.Code, rec.Body.String())
	}
	if len(lim.m) != 0 {
		t.Fatal("switch off: the limiter was touched")
	}
	if n := proofAuditCount(t, m.dp, "settings_apply_proof_refused"); n != 0 {
		t.Fatalf("switch off: %d refusal rows", n)
	}
}
