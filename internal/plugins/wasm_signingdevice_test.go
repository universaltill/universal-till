package plugins

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// countingDevice is a tse.Device that answers the few calls the service makes
// and counts every call, so a test can prove "the card was never reached".
type countingDevice struct {
	tse.Device // nil: any call not overridden panics, which the test would show
	calls      atomic.Int32
	starts     atomic.Int32
}

func (d *countingDevice) hit()                               { d.calls.Add(1) }
func (d *countingDevice) Open(context.Context, string) error { d.hit(); return nil }
func (d *countingDevice) Close() error                       { return nil }
func (d *countingDevice) Capabilities() tse.Capabilities     { return tse.Capabilities{} }
func (d *countingDevice) Health(context.Context) (tse.Health, error) {
	d.hit()
	return tse.Health{LifeCycle: tse.LifeCycleActive, Connected: true}, nil
}
func (d *countingDevice) GetRegisteredClients(context.Context) ([]string, error) {
	d.hit()
	return []string{"ut-test"}, nil
}
func (d *countingDevice) GetStorage(context.Context) (tse.Storage, error) {
	d.hit()
	return tse.Storage{Total: 100, Available: 100}, nil
}
func (d *countingDevice) GetEndOfUsageDate(context.Context) (time.Time, error) {
	return time.Time{}, &tse.Error{Kind: tse.KindNotImplemented, Op: "x", RemainingTries: -1}
}
func (d *countingDevice) AuthenticateUser(context.Context, tse.UserID, tse.Secret) (tse.AuthResult, error) {
	d.hit()
	return tse.AuthResult{}, nil
}
func (d *countingDevice) LogOut(context.Context, tse.UserID) error { return nil }
func (d *countingDevice) UpdateTime(context.Context, time.Time) error {
	d.hit()
	return nil
}
func (d *countingDevice) StartTransaction(_ context.Context, client string, _ []byte, _ string, _ []byte) (tse.TransactionResult, error) {
	d.hit()
	d.starts.Add(1)
	return tse.TransactionResult{TransactionNumber: 7, SignatureCounter: 1, LogTime: []byte{0, 0, 0, 1}, Signature: []byte("sig"), SerialNumber: []byte{0xab}}, nil
}

type locStub struct{}

func (locStub) Locate(context.Context, string) (signingdevice.Volume, error) {
	return signingdevice.Volume{ID: "v", Path: "/x"}, nil
}

func buildSigningGuest(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "guest.wasm")
	cmd := exec.Command("go", "build", "-o", out, "./testdata/signingdevice_guest")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build guest: %v\n%s", err, raw)
	}
	return out
}

type sdFixture struct {
	w   *WasmRuntime
	d   *sql.DB
	id  string
	dev *countingDevice
	svc *signingdevice.Service
	on  atomic.Bool
}

// newSigningFixture: a plugin with device:signing, the fiscal.sign.ask hook,
// a started service with a counting device.
func newSigningFixture(t *testing.T, grant, owner bool) *sdFixture {
	t.Helper()
	guest := buildSigningGuest(t)
	d := hostfnTestDB(t)
	const id = "com.test.signer"
	f := &sdFixture{d: d, id: id, dev: &countingDevice{}}
	f.on.Store(true)
	f.w = newDeviceInfoRuntime(t, guest, d, id, func() {
		if grant {
			grantPerm(t, d, id, SigningDevicePermission)
		}
		if owner {
			if _, err := d.Exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES ('h-ask', ?, ?, 'sign', 1)`, id, FiscalSignAskEvent); err != nil {
				t.Fatal(err)
			}
		}
	})
	f.svc = signingdevice.New()
	err := f.svc.Start(context.Background(), signingdevice.Deps{
		Dev: f.dev, Locator: locStub{}, ClientID: "ut-test", PollInterval: time.Hour,
		Configured:   func() bool { return true },
		Enabled:      func(context.Context) bool { return f.on.Load() },
		TimeAdminPIN: func() (tse.Secret, bool) { return tse.SecretFromString("87654321"), true },
	})
	if err != nil {
		t.Fatal(err)
	}
	prev := signingdevice.Default()
	signingdevice.SetDefault(f.svc)
	t.Cleanup(func() { signingdevice.SetDefault(prev); f.svc.Stop() })
	return f
}

func (f *sdFixture) call(t *testing.T, device, body string) (int, string) {
	t.Helper()
	res := runGuestPayload(t, f.w, f.d, f.id, map[string]any{"device": device, "body": json.RawMessage(body)})
	code, _ := res["code"].(float64)
	ans, _ := res["answer"].(string)
	return int(code), ans
}

const startReq = `{"op":"start","process_type":"Kassenbeleg-V1","process_data":"eA=="}`

func TestSigningDevice_HappyPathThroughTheSeam(t *testing.T) {
	f := newSigningFixture(t, true, true)
	code, ans := f.call(t, "signing", startReq)
	if code != 0 || !strings.Contains(ans, `"class":"ok"`) || !strings.Contains(ans, `"tx":"7"`) || f.dev.starts.Load() != 1 {
		t.Fatalf("code %d answer %s starts %d", code, ans, f.dev.starts.Load())
	}
	if _, ans := f.call(t, "signing", `{"op":"status"}`); !strings.Contains(ans, `"state":"ready"`) {
		t.Fatalf("status %s", ans)
	}
}

// Test 10: no device:signing grant -> denied, zero card I/O.
func TestSigningDevice_NoGrantDenied(t *testing.T) {
	f := newSigningFixture(t, false, true)
	before := f.dev.calls.Load()
	if code, _ := f.call(t, "signing", startReq); code != int(hostErrDenied) {
		t.Fatalf("code %d, want denied", code)
	}
	if f.dev.calls.Load() != before {
		t.Fatal("the card was reached without the grant")
	}
}

// Test 11: granted but not the fiscal.sign.ask owner.
func TestSigningDevice_NotOwnerDenied(t *testing.T) {
	f := newSigningFixture(t, true, false)
	before := f.dev.calls.Load()
	if code, _ := f.call(t, "signing", startReq); code != int(hostErrDenied) {
		t.Fatalf("code %d, want denied", code)
	}
	if f.dev.calls.Load() != before {
		t.Fatal("the card was reached by a non-owner")
	}
}

func TestSigningDevice_UnknownDeviceAndProviderOffDenied(t *testing.T) {
	f := newSigningFixture(t, true, true)
	before := f.dev.calls.Load()
	if code, _ := f.call(t, "printer", startReq); code != int(hostErrDenied) {
		t.Fatalf("unknown device code %d", code)
	}
	f.on.Store(false)
	if code, _ := f.call(t, "signing", startReq); code != int(hostErrDenied) {
		t.Fatalf("provider off code %d", code)
	}
	if f.dev.calls.Load() != before {
		t.Fatal("card reached while denied")
	}
}

// Test 12: bad requests are error answers with no card I/O.
func TestSigningDevice_BadRequestsNoIO(t *testing.T) {
	f := newSigningFixture(t, true, true)
	before := f.dev.calls.Load()
	for _, body := range []string{
		`{"op":"erase"}`, `{"op":"start","process_type":"x","process_data":"@@@"}`,
		`{"op":"finish","tx":"zero","process_type":"x","process_data":"eA=="}`,
		`{"op":"start","process_type":"x","process_data":"` + strings.Repeat("QUFB", signingdevice.MaxRequestBytes/3) + `"}`,
	} {
		code, ans := f.call(t, "signing", body)
		if code != 0 && code != len(ans) || !strings.Contains(ans, `"class":"error"`) {
			t.Fatalf("body %.50s: code %d answer %.80s", body, code, ans)
		}
	}
	if f.dev.calls.Load() != before || f.dev.starts.Load() != 0 {
		t.Fatal("a malformed request reached the card")
	}
}

// Test 13: answers never carry a path, PIN or vendor code.
func TestSigningDevice_AnswerHygiene(t *testing.T) {
	f := newSigningFixture(t, true, true)
	_, ans := f.call(t, "signing", startReq)
	for _, banned := range []string{"/x", "87654321", "0x80", "detail", "path"} {
		if strings.Contains(ans, banned) {
			t.Fatalf("answer leaks %q: %s", banned, ans)
		}
	}
}

// Test 14: a device:signing signer is not "needs the network"; a net: signer is.
func TestSigningDevice_KnownOfflineDirections(t *testing.T) {
	d := hostfnTestDB(t)
	const local, net = "com.test.local", "com.test.cloud"
	seedPlugin(t, d, local)
	seedPlugin(t, d, net)
	grantPerm(t, d, local, SigningDevicePermission)
	grantPerm(t, d, net, "net:signer.example.test")
	ln, err := PluginNetworkNeeds(context.Background(), d, local)
	if err != nil || ln.Any || ln.Unprobeable || len(ln.Hosts) != 0 {
		t.Fatalf("device:signing must need no network: %+v %v", ln, err)
	}
	nn, err := PluginNetworkNeeds(context.Background(), d, net)
	if err != nil || !nn.Any || len(nn.Hosts) != 1 {
		t.Fatalf("a net: signer needs the network: %+v %v", nn, err)
	}
}

func TestSigningDevicePermissionIsKnown(t *testing.T) {
	if !isKnownPermission(SigningDevicePermission) {
		t.Fatal("device:signing must be an allowed manifest permission")
	}
	if isKnownPermission("device:signing:erase") {
		t.Fatal("no parameter form")
	}
}
