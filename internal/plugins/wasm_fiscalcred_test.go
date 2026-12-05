package plugins

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paths"
)

const (
	fcToken     = "test-token-placeholder"
	fcAccountID = "3f2b8c1a-0d4e-4a7b-9c11-5e6d7f8a9b0c"
	fcProvider  = fiscal.ProviderFiskaltrust // core-neutral:allow provider value under test
)

func buildFiscalCredGuest(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "guest.wasm")
	cmd := exec.Command("go", "build", "-o", out, "./testdata/fiscalcred_guest")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build guest: %v\n%s", err, raw)
	}
	return out
}

type fcFixture struct {
	w  *WasmRuntime
	d  *sql.DB
	id string
}

// newFiscalCredFixture: a signer with the grant and the fiscal.sign.ask hook
// (each optional), a DE shop whose active provider is fcProvider, a main
// till, and a stored record for fcProvider.
func newFiscalCredFixture(t *testing.T, grant, owner bool) *fcFixture {
	t.Helper()
	guest := buildFiscalCredGuest(t)
	dir := t.TempDir()
	paths.Init(dir)
	t.Cleanup(func() { paths.Init("") })
	d := hostfnTestDB(t)
	const id = "com.test.cloudsigner"
	f := &fcFixture{d: d, id: id}
	f.w = newDeviceInfoRuntime(t, guest, d, id, func() {
		if grant {
			grantPerm(t, d, id, FiscalCredentialPermission)
		}
		if owner {
			if _, err := d.Exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES ('h-ask', ?, ?, 'sign', 1)`, id, FiscalSignAskEvent); err != nil {
				t.Fatal(err)
			}
		}
	})
	f.setting(t, data.StoreCountrySettingsKey, "DE")
	f.setting(t, fiscal.SigningProviderKey("DE"), fcProvider)
	f.store(t, fcProvider)
	return f
}

func (f *fcFixture) setting(t *testing.T, k, v string) {
	t.Helper()
	if err := data.NewSettingsRepo(f.d).Set(context.Background(), k, v); err != nil {
		t.Fatal(err)
	}
}

func (f *fcFixture) store(t *testing.T, provider string) {
	t.Helper()
	err := fiscal.NewCloudAccountCredentialStore().Save(fiscal.CloudAccount{Provider: provider, AccountID: fcAccountID, AccessToken: fcToken, Environment: "sandbox"})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fcFixture) call(t *testing.T) (int, string) {
	t.Helper()
	res := runGuestPayload(t, f.w, f.d, f.id, map[string]any{})
	code, _ := res["code"].(float64)
	ans, _ := res["answer"].(string)
	return int(code), ans
}

func (f *fcFixture) denied(t *testing.T, why string) {
	t.Helper()
	code, ans := f.call(t)
	if code != int(hostErrDenied) || ans != "" {
		t.Fatalf("%s: code %d answer %q, want -2 and nothing", why, code, ans)
	}
}

func TestFiscalCredential_ActiveSignerOnMainTillGetsTheRecord(t *testing.T) {
	f := newFiscalCredFixture(t, true, true)
	code, ans := f.call(t)
	if code != 0 {
		t.Fatalf("code %d, want 0", code)
	}
	var rec map[string]string
	if err := json.Unmarshal([]byte(ans), &rec); err != nil {
		t.Fatalf("answer %q: %v", ans, err)
	}
	want := map[string]string{"kind": "cloud_account", "provider": fcProvider, "account_id": fcAccountID, "access_token": fcToken, "environment": "sandbox"}
	if len(rec) != len(want) {
		t.Fatalf("record %v, want %v", rec, want)
	}
	for k, v := range want {
		if rec[k] != v {
			t.Fatalf("record[%s] = %q, want %q", k, rec[k], v)
		}
	}
}

func TestFiscalCredential_NothingStoredIsMinusOne(t *testing.T) {
	f := newFiscalCredFixture(t, true, true)
	if err := fiscal.NewCloudAccountCredentialStore().Delete(); err != nil {
		t.Fatal(err)
	}
	if code, ans := f.call(t); code != int(hostErrNotFound) || ans != "" {
		t.Fatalf("code %d answer %q, want -1", code, ans)
	}
}

func TestFiscalCredential_NoPermissionDeniedAndAudited(t *testing.T) {
	f := newFiscalCredFixture(t, false, true)
	f.denied(t, "no permission")
	rows := auditRows(t, f.d, f.id, "permission_denied")
	if len(rows) == 0 || rows[0].Permission != FiscalCredentialPermission {
		t.Fatalf("audit rows %+v, want a permission_denied for %s", rows, FiscalCredentialPermission)
	}
}

func TestFiscalCredential_NotActiveOwnerDeniedAndAudited(t *testing.T) {
	f := newFiscalCredFixture(t, true, false)
	f.denied(t, "not the fiscal.sign.ask owner")
	rows := auditRows(t, f.d, f.id, "permission_denied")
	if len(rows) != 1 || !strings.Contains(rows[0].Reason, "fiscal.sign.ask") {
		t.Fatalf("audit rows %+v", rows)
	}
}

func TestFiscalCredential_SatelliteDeniedAndAudited(t *testing.T) {
	f := newFiscalCredFixture(t, true, true)
	f.setting(t, "sync.primary_url", "https://main.example.test")
	f.denied(t, "satellite till")
	rows := auditRows(t, f.d, f.id, "permission_denied")
	if len(rows) != 1 || !strings.Contains(rows[0].Reason, "main till") {
		t.Fatalf("audit rows %+v", rows)
	}
}

func TestFiscalCredential_ProviderMismatchNoneAndHardwareDenied(t *testing.T) {
	cases := map[string]string{
		"record for another provider": fiscal.ProviderFiskalyManaged, // core-neutral:allow provider value under test
		"none":                        fiscal.ProviderNone,
		"hardware":                    fiscal.ProviderHardware,
		"unset":                       "",
	}
	for name, active := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFiscalCredFixture(t, true, true)
			f.setting(t, fiscal.SigningProviderKey("DE"), active)
			f.denied(t, name)
			if rows := auditRows(t, f.d, f.id, "permission_denied"); len(rows) != 1 {
				t.Fatalf("audit rows %+v, want exactly one", rows)
			}
		})
	}
}

func TestFiscalCredential_RecordOfAnotherProviderDenied(t *testing.T) {
	f := newFiscalCredFixture(t, true, true)
	f.store(t, fiscal.ProviderFiskalyManaged) // core-neutral:allow provider value under test
	f.denied(t, "record belongs to another provider")
}

func TestFiscalCredential_UnreadableStoreIsInternal(t *testing.T) {
	f := newFiscalCredFixture(t, true, true)
	if err := os.WriteFile(fiscal.NewCloudAccountCredentialStore().Path(), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.call(t); code != int(hostErrInternal) {
		t.Fatalf("code %d, want -3", code)
	}
}

// The credential is never logged by the host: capture every log line while
// the call runs (success and each refusal).
func TestFiscalCredential_NeverLogged(t *testing.T) {
	var buf bytes.Buffer
	restore := logging.CaptureForTest(&buf)
	defer restore()
	f := newFiscalCredFixture(t, true, true)
	f.call(t)
	f.setting(t, "sync.primary_url", "https://main.example.test")
	f.call(t)
	for _, banned := range []string{fcToken, fcAccountID} {
		if strings.Contains(buf.String(), banned) {
			t.Fatalf("host log carries %q: %s", banned, buf.String())
		}
	}
}

func TestFiscalCredentialPermissionIsKnownAndNamesNoHost(t *testing.T) {
	if !isKnownPermission(FiscalCredentialPermission) {
		t.Fatal("fiscal:credential must be an allowed manifest permission")
	}
	if isKnownPermission(FiscalCredentialPermission + ":x") {
		t.Fatal("no parameter form")
	}
	d := hostfnTestDB(t)
	const id = "com.test.cred"
	seedPlugin(t, d, id)
	grantPerm(t, d, id, FiscalCredentialPermission)
	n, err := PluginNetworkNeeds(context.Background(), d, id)
	if err != nil || n.Any || n.Unprobeable || len(n.Hosts) != 0 {
		t.Fatalf("fiscal:credential must need no network: %+v %v", n, err)
	}
}

// A till with no cloud credential stored (every shop not using a cloud
// provider) asks once per sale: the answer is -1 and no audit row is written,
// whether the till is a satellite or the provider is none or hardware.
func TestFiscalCredential_NothingStoredWritesNoAuditRowWhateverTheRoleOrProvider(t *testing.T) {
	cases := map[string]func(t *testing.T, f *fcFixture){
		"satellite":     func(t *testing.T, f *fcFixture) { f.setting(t, "sync.primary_url", "https://main.example.test") },
		"provider none": func(t *testing.T, f *fcFixture) { f.setting(t, fiscal.SigningProviderKey("DE"), fiscal.ProviderNone) },
		"hardware": func(t *testing.T, f *fcFixture) {
			f.setting(t, fiscal.SigningProviderKey("DE"), fiscal.ProviderHardware)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFiscalCredFixture(t, true, true)
			if err := fiscal.NewCloudAccountCredentialStore().Delete(); err != nil {
				t.Fatal(err)
			}
			setup(t, f)
			if code, _ := f.call(t); code != int(hostErrNotFound) {
				t.Fatalf("code %d, want -1", code)
			}
			if rows := auditRows(t, f.d, f.id, "permission_denied"); len(rows) != 0 {
				t.Fatalf("audit rows %+v, want none", rows)
			}
		})
	}
}
