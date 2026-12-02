//go:build tsecryptovision && tsesim

package pages

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// Tests added by the independent review of ut-docs#7349
// (docs/code-reviews/2026-11-29-cryptovision-core-7349.md).

// R8: the download serves only regular files Export wrote. A symlink planted
// under an allowed name must not be followed out of the export directory
// (here: to the file that holds the TimeAdmin PIN).
func TestSigningDevice_ExportDownloadNeverFollowsASymlink(t *testing.T) {
	e := newSDEnv(t)
	if _, rec := e.runWizard(t); rec.Code != 200 {
		t.Fatalf("wizard: %d", rec.Code)
	}
	if ex := e.do(t, "POST", "/api/fiscal/device/export", url.Values{"admin_pin": {sdTestAdminPIN}}, true); ex.Code != 200 {
		t.Fatalf("export: %d", ex.Code)
	}
	dir := sdExportDir(signingdevice.Default().Status().Serial)
	if c := e.do(t, "GET", "/api/fiscal/device/export/serials.bin", nil, true).Code; c != 200 {
		t.Fatalf("the regular file must download: %d", c)
	}
	secret := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(secret, []byte("OUTSIDE-THE-EXPORT-DIR"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "serials.bin")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	rec := e.do(t, "GET", "/api/fiscal/device/export/serials.bin", nil, true)
	if rec.Code != 404 || strings.Contains(rec.Body.String(), "OUTSIDE-THE-EXPORT-DIR") {
		t.Fatalf("a symlink was followed: %d %q", rec.Code, rec.Body.String())
	}
}

// R1 through the real wiring: a stored TimeAdmin PIN the card refuses is
// recorded (non-secret flag + the wrong-PIN count), the state is pin_locked,
// and the owner's unblock with the PUK saves a new credential, clears the
// flag and brings the card back.
func TestSigningDevice_RefusedStoredTimeAdminPINIsRecordedAndUnblockRecovers(t *testing.T) {
	e := newSDEnv(t)
	sh, rec := e.runWizard(t)
	if rec.Code != 200 {
		t.Fatalf("wizard: %d", rec.Code)
	}
	ctx := context.Background()
	svc := signingdevice.Default()
	if got := svc.Status().State; got != signingdevice.StateReady {
		t.Fatalf("after the wizard: %s", got)
	}
	store := fiscal.NewSigningDeviceCredentialStore()
	cred, ok, err := fiscal.LoadDeviceCredential(store)
	if err != nil || !ok || cred.Serial == "" {
		t.Fatalf("credential: %v %v %+v", err, ok, cred.Serial)
	}
	// The stored PIN goes stale (a restored backup, a hand edit).
	if err := fiscal.SaveDeviceCredential(store, fiscal.DeviceCredential{Serial: cred.Serial, TimeAdminPIN: tse.SecretFromString("00000000")}); err != nil {
		t.Fatal(err)
	}
	svc.Reload(ctx)
	for i := 0; i < 4; i++ {
		svc.Refresh(ctx)
	}
	if got := svc.Status().State; got != signingdevice.StatePinLocked {
		t.Fatalf("state = %s, want pin_locked", got)
	}
	if got := sdGet(ctx, e.dp, keySDTimeAdminRefused); got != "1" {
		t.Fatalf("%s = %q, want 1", keySDTimeAdminRefused, got)
	}
	if got := sdGet(ctx, e.dp, keySDFailTimeAdmin); got != "1" {
		t.Fatalf("wrong-PIN count = %q, want 1 (one automatic try, never one per poll)", got)
	}
	puk := strings.ReplaceAll(sh.timeAdminPUK, " ", "")
	un := e.do(t, "POST", "/api/fiscal/device/unblock", url.Values{
		"user": {string(tse.UserTimeAdmin)}, "puk": {puk}, "new_pin": {"24681357"}, "new_pin2": {"24681357"},
	}, true)
	if un.Code != 200 {
		t.Fatalf("unblock: %d %s", un.Code, un.Body.String())
	}
	if got := svc.Status().State; got != signingdevice.StateReady {
		t.Fatalf("after the unblock: %s", got)
	}
	if got := sdGet(ctx, e.dp, keySDTimeAdminRefused); got != "" {
		t.Fatalf("%s = %q, want cleared", keySDTimeAdminRefused, got)
	}
	if strings.Contains(sdSettingsDump(t, e.dp), "24681357") || strings.Contains(e.logs.String(), "24681357") {
		t.Fatal("the new PIN reached settings or logs")
	}
}

// R9: with the card in pin_locked (always the TimeAdmin PIN) the unblock form
// preselects TimeAdmin, so the owner does not spend the TimeAdmin PUK against
// the Admin user by leaving the default.
func TestSigningDevice_UnblockFormPreselectsTimeAdminWhenPinLocked(t *testing.T) {
	e := newSDEnv(t)
	if _, rec := e.runWizard(t); rec.Code != 200 {
		t.Fatalf("wizard: %d", rec.Code)
	}
	const selected = `<option value="TimeAdmin" selected>`
	if body := e.do(t, "GET", "/ui/fiscal/device/unblock", nil, true).Body.String(); strings.Contains(body, selected) || !strings.Contains(body, "Which PIN to unblock") {
		t.Fatal("a ready card must not preselect TimeAdmin, and the field must carry its own label")
	}
	store := fiscal.NewSigningDeviceCredentialStore()
	cred, _, _ := fiscal.LoadDeviceCredential(store)
	if err := fiscal.SaveDeviceCredential(store, fiscal.DeviceCredential{Serial: cred.Serial, TimeAdminPIN: tse.SecretFromString("00000000")}); err != nil {
		t.Fatal(err)
	}
	signingdevice.Default().Reload(context.Background())
	if got := signingdevice.Default().Status().State; got != signingdevice.StatePinLocked {
		t.Fatalf("state = %s, want pin_locked", got)
	}
	if body := e.do(t, "GET", "/ui/fiscal/device/unblock", nil, true).Body.String(); !strings.Contains(body, selected) {
		t.Fatal("pin_locked must preselect TimeAdmin")
	}
}
