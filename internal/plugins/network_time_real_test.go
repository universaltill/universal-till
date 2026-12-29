package plugins

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal"
)

// ut-docs#8922, the fault of the sandbox with a compiled add-on: it is loaded
// first, the shop chooses its provider afterwards, and the service answers
// after 3 seconds. When the shop leaves the provider, the short limit is back.
func TestSlowSigner_ProviderChosenAfterLoading(t *testing.T) {
	guest := filepath.Join(t.TempDir(), "guest.wasm")
	cmd := exec.Command("go", "build", "-o", guest, "./testdata/slow_signer_guest")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build guest: %v\n%s", err, raw)
	}
	d := hostfnTestDB(t)
	const id = "com.test.prov"
	setProviderState(t, d, fiscal.ProviderNone, "")
	w := newDeviceInfoRuntime(t, guest, d, id, func() { grantPerm(t, d, id, provRow(ftProvider, ftSandbox)) })
	w.RefreshNetworkTime(t.Context(), d, id)
	ask := func() (string, error) {
		raw, err := w.HandleEvent(t.Context(), id, Event{ID: "ev1", Type: FiscalSignAskEvent, Timestamp: time.Now(), Payload: []byte(`{}`)})
		return string(raw), err
	}
	if raw, err := ask(); err == nil {
		t.Fatalf("without the provider the 3 second answer came through: %q", raw)
	}
	setProviderState(t, d, ftProvider, "sandbox")
	if raw, err := ask(); err != nil || !strings.Contains(raw, "approved") {
		t.Fatalf("answer %q, %v", raw, err)
	}
	setProviderState(t, d, fiscal.ProviderNone, "")
	if raw, err := ask(); err == nil {
		t.Fatalf("after leaving the provider: %q", raw)
	}
}

// A database that does not answer must not hold a sale: the last known time
// is used after about a second.
func TestCallDeadline_ABlockedDatabaseDoesNotHoldTheSale(t *testing.T) {
	d := hostfnTestDB(t)
	const id = "com.test.prov"
	w := NewWasmRuntime(t.TempDir())
	w.mu.Lock()
	w.db, w.hasNet[id] = d, true
	w.mu.Unlock()
	d.SetMaxOpenConns(1)
	conn, err := d.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan time.Duration, 1)
	go func() {
		v, _ := w.callDeadline(id, Event{Type: FiscalSignAskEvent})
		got <- v
	}()
	select {
	case v := <-got:
		if v != FiscalSignTimeout {
			t.Errorf("limit %v, want the last known %v", v, FiscalSignTimeout)
		}
	case <-time.After(5 * time.Second):
		t.Error("the call waits for the database")
	}
	_ = conn.Close()
}
