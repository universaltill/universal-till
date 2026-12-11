package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Additional-till side of ut-docs#7905: the PIN the operator typed into the
// elevation prompt is the proof, attached only to an elevated save and only
// ever sent over pinned TLS.

// pinnedSettingsProofMain is a real main till (switch ON) behind a
// pinned-TLS server; the peer transport is pointed at it. plain is the
// sync.primary_url a replica stores.
func pinnedSettingsProofMain(t *testing.T) (*settingsSyncMain, *bodyRecorder, string) {
	t.Helper()
	m := &settingsSyncMain{syncSettingsMain: newSyncSettingsTestDeps(t)}
	setSettingsProofFlag(t, m.dp, "true")
	useProofLimiter(t)
	rec := &bodyRecorder{}
	m.srv = httptest.NewTLSServer(rec.wrap(m.mux))
	t.Cleanup(m.srv.Close)
	plain := "http://" + m.srv.Listener.Addr().String()
	pin := lantls.PinOf(m.srv.Certificate())
	t.Cleanup(lantls.SetPeerSource(func(context.Context) (lantls.PeerTarget, error) {
		return lantls.PeerTarget{PrimaryURL: plain, Pin: pin}, nil
	}))
	return m, rec, plain
}

func elevatedByAdmin() elevationCheck {
	return elevationCheck{Outcome: elevated, ActorID: "m-1", ApproverID: "adm-1", ProofPIN: proofSecret(settingsProofAdminPIN)}
}

func TestSaveShopSettings_ElevatedSendsApproverPINOverPinnedTLS_7905(t *testing.T) {
	main, rec, plain := pinnedSettingsProofMain(t)
	_, dp := newSettingsSyncReplica(t, plain)
	if err := saveShopSettings(t.Context(), dp, elevatedByAdmin(), map[string]string{common.KeyStoreName: "Corner Shop"}); err != nil {
		t.Fatalf("saveShopSettings: %v", err)
	}
	body, wasTLS := rec.last(t)
	if !wasTLS {
		t.Fatal("the operator PIN travelled over plain HTTP")
	}
	if !strings.Contains(body, `"actor_pin":"7391"`) || !strings.Contains(body, `"approver_id":"adm-1"`) {
		t.Fatalf("the elevated save did not carry the approver id and PIN: %s", body)
	}
	if got := mustSetting(t, main.dp, common.KeyStoreName); got != "Corner Shop" {
		t.Fatalf("main store.name = %q, want Corner Shop", got)
	}
	if got := mustSetting(t, dp, common.KeyStoreName); got != "Corner Shop" {
		t.Fatalf("replica did not mirror: %q", got)
	}
}

func TestSaveShopSettings_SessionAllowedSendsNoPIN_7905(t *testing.T) {
	_, rec, plain := pinnedSettingsProofMain(t)
	_, dp := newSettingsSyncReplica(t, plain)
	err := saveShopSettings(t.Context(), dp, elevationCheck{Outcome: allowed, ActorID: "adm-1", ProofPIN: proofSecret("1234")},
		map[string]string{common.KeyStoreName: "Corner Shop"})
	se, ok := settingsSyncFailure(err)
	if !ok || se.Code != "operator_proof_required" {
		t.Fatalf("err = %v, want operator_proof_required from the main till", err)
	}
	if body, _ := rec.last(t); strings.Contains(body, "actor_pin") || strings.Contains(body, "1234") {
		t.Fatalf("a session-allowed save carried a PIN: %s", body)
	}
}

func TestSaveShopSettings_UnpinnedTillSendsNoPIN_7905(t *testing.T) {
	m := &settingsSyncMain{syncSettingsMain: newSyncSettingsTestDeps(t)}
	setSettingsProofFlag(t, m.dp, "true")
	useProofLimiter(t)
	rec := &bodyRecorder{}
	m.srv = httptest.NewServer(rec.wrap(m.mux))
	t.Cleanup(m.srv.Close)
	t.Cleanup(lantls.SetPeerSource(func(context.Context) (lantls.PeerTarget, error) {
		return lantls.PeerTarget{PrimaryURL: m.srv.URL}, nil
	}))
	_, dp := newSettingsSyncReplica(t, m.srv.URL)
	err := saveShopSettings(t.Context(), dp, elevatedByAdmin(), map[string]string{common.KeyStoreName: "Corner Shop"})
	se, ok := settingsSyncFailure(err)
	if !ok || se.Code != "tls_required" {
		t.Fatalf("err = %v, want tls_required from the main till", err)
	}
	if body, _ := rec.last(t); strings.Contains(body, "actor_pin") || strings.Contains(body, "7391") {
		t.Fatalf("an unpinned till sent a PIN: %s", body)
	}
	if got := mustSetting(t, dp, common.KeyStoreName); got != "" {
		t.Fatalf("refused save wrote locally: %q", got)
	}
}

// A PIN-bearing request the transport would send plain is refused
// client-side as tls_required and never reaches the main till.
func TestSaveShopSettings_TLSRequiredErrorMapsToCode_7905(t *testing.T) {
	m := &settingsSyncMain{syncSettingsMain: newSyncSettingsTestDeps(t)}
	rec := &bodyRecorder{}
	m.srv = httptest.NewServer(rec.wrap(m.mux))
	t.Cleanup(m.srv.Close)
	other := strings.Replace(m.srv.URL, "127.0.0.1", "localhost", 1)
	if other == m.srv.URL {
		t.Fatalf("test server URL %q is not on 127.0.0.1", m.srv.URL)
	}
	t.Cleanup(lantls.SetPeerSource(func(context.Context) (lantls.PeerTarget, error) {
		return lantls.PeerTarget{PrimaryURL: other, Pin: "sha256:held-but-not-for-this-host"}, nil
	}))
	_, dp := newSettingsSyncReplica(t, m.srv.URL)
	err := saveShopSettings(t.Context(), dp, elevatedByAdmin(), map[string]string{common.KeyStoreName: "Corner Shop"})
	se, ok := settingsSyncFailure(err)
	if !ok || se.Code != "tls_required" || se.Status != 0 {
		t.Fatalf("err = %#v, want a client-side tls_required", err)
	}
	rec.mu.Lock()
	n := len(rec.bodies)
	rec.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d request(s) reached the main till, want none", n)
	}
}

func TestSettingsSync_ProofRefusalsMapToKeys_7905(t *testing.T) {
	for code, key := range map[string]string{
		"operator_proof_required": "settings.error.main_till_proof_required",
		"operator_proof_invalid":  "settings.error.main_till_proof_invalid",
		"operator_proof_locked":   "settings.error.main_till_proof_locked",
		"tls_required":            "settings.error.main_till_tls_required",
	} {
		se := &errSettingsSync{Status: 403, Code: code}
		if got := settingsSyncMessageKey(se); got != key {
			t.Errorf("code %q -> %q, want %q", code, got, key)
		}
		if got := settingsSyncStatus(se); got != http.StatusConflict {
			t.Errorf("code %q -> status %d, want 409", code, got)
		}
	}
}

func TestElevationCheck_ProofPINRedacted_7905(t *testing.T) {
	const pin = "482915"
	e := elevationCheck{Outcome: elevated, ActorID: "a", ApproverID: "b", ProofPIN: proofSecret(pin)}
	for _, got := range []string{
		fmt.Sprintf("%v", e), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e),
		fmt.Sprintf("%s", e.ProofPIN), fmt.Sprintf("%v", e.ProofPIN), fmt.Sprintf("%#v", e.ProofPIN),
	} {
		if strings.Contains(got, pin) {
			t.Fatalf("formatted elevationCheck leaks the PIN: %s", got)
		}
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), pin) {
		t.Fatalf("JSON leaks the PIN: %s", b)
	}

	// verifyElevationPIN sets it only when elevated.
	_, _, dp := newFullAuthDeps(t)
	h, _ := auth.HashPIN(pin)
	insertTestUserWithPIN(t, dp.Db, "adm-9", "adm9", "Admin Nine", "admin", h)
	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	if got := verifyElevationPIN(dp, req, "m1", pin, "settings"); got.Outcome != elevated || string(got.ProofPIN) != pin {
		t.Fatalf("elevated: outcome %v proof %q", got.Outcome, got.ProofPIN)
	}
	if got := verifyElevationPIN(dp, req, "m1", "000000", "settings"); got.Outcome == elevated || got.ProofPIN != "" {
		t.Fatalf("wrong PIN: outcome %v proof %q", got.Outcome, got.ProofPIN)
	}
	if got := verifyElevationPIN(dp, req, "m1", "", "settings"); got.ProofPIN != "" {
		t.Fatalf("no PIN: proof %q", got.ProofPIN)
	}
}
