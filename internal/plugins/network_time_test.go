package plugins

import (
	"context"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal"
)

// permitted is a permission check that could be read and said yes.
func permitted(ok bool, err error) bool { return err == nil && ok }

// ut-docs#8546: a grant or a revoke reads the permissions again. When that
// read fails, a working card plugin must keep its time: with 2 s its next
// payment is cut off and ends as "may have been charged".
func TestRefreshNetworkTime_AFailedReadKeepsTheTime(t *testing.T) {
	for _, perm := range []string{"net:api.example.com", "tcp:192.168.1.50:20007"} {
		t.Run(perm, func(t *testing.T) {
			d := hostfnTestDB(t)
			const id = "com.test.card"
			seedPlugin(t, d, id)
			grantPerm(t, d, id, perm)
			w := NewWasmRuntime(t.TempDir())
			w.RefreshNetworkTime(t.Context(), d, id)
			if !w.NetworkTime(id) {
				t.Fatal("no network time with the permission granted")
			}

			// The browser left right after the permission was saved.
			gone, cancel := context.WithCancel(t.Context())
			cancel()
			w.RefreshNetworkTime(gone, d, id)
			if !w.NetworkTime(id) {
				t.Error("the network time is lost when the browser leaves")
			}
			if _, err := d.Exec(`UPDATE plugin_permissions SET granted = 0 WHERE plugin_id = ?`, id); err != nil {
				t.Fatal(err)
			}
			w.RefreshNetworkTime(gone, d, id)
			if w.NetworkTime(id) {
				t.Error("a revoke is not seen when the browser leaves")
			}

			if _, err := d.Exec(`UPDATE plugin_permissions SET granted = 1 WHERE plugin_id = ?`, id); err != nil {
				t.Fatal(err)
			}
			w.RefreshNetworkTime(t.Context(), d, id)
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			w.RefreshNetworkTime(t.Context(), d, id)
			if !w.NetworkTime(id) {
				t.Error("the network time is lost when the database cannot be read")
			}
		})
	}
}

// The plugin sync follows the same rule: the plugins can be read, their
// permissions cannot.
func TestSync_AFailedPermissionReadKeepsTheNetworkTime(t *testing.T) {
	d := managerTestDB(t)
	const id = "com.test.card"
	seedInstalledPlugin(t, d, id, "Card", "1.0.0", "wasm", true)
	for _, q := range []string{
		`INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES ('n1', 'com.test.card', 'net:api.example.com', 1)`,
		`ALTER TABLE plugin_permissions RENAME TO plugin_permissions_away`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	w := NewWasmRuntime(t.TempDir())
	w.mu.Lock()
	w.hasNet[id] = true
	w.mu.Unlock()
	w.Sync(t.Context(), d)
	if !w.NetworkTime(id) {
		t.Fatal("a failed read took the network time away")
	}
}

// ut-docs#8922, seen in the sandbox: the shop chose its signing service after
// the add-on was loaded, so every call to it was stopped after 2 seconds.
func TestCallDeadline_SignerChosenAfterTheAddOnWasLoaded(t *testing.T) {
	d := hostfnTestDB(t)
	const id = "com.test.prov"
	seedPlugin(t, d, id)
	grantPerm(t, d, id, provRow(ftProvider, ftSandbox))
	setProviderState(t, d, fiscal.ProviderNone, "")
	w := NewWasmRuntime(t.TempDir())
	w.db = d
	w.RefreshNetworkTime(t.Context(), d, id)
	at := func(event string) time.Duration {
		got, _ := w.callDeadline(id, Event{Type: event})
		return got
	}
	if got := at(FiscalSignAskEvent); got != w.timeout {
		t.Fatalf("without the provider: %v", got)
	}
	setProviderState(t, d, ftProvider, "sandbox")
	// A sale behind a day closing waits up to 30 seconds. The till itself stops
	// after 10 at every other time (ut-docs#9002).
	if got := at(FiscalSignAskEvent); got != 30*time.Second {
		t.Errorf("sign: %v", got)
	}
	// A day closing takes the provider 9 seconds and more (ut-docs#9002).
	if got := at(FiscalRecordAskEvent); got != 45*time.Second {
		t.Errorf("record: %v", got)
	}
	// A test may send a health check and then the start receipt.
	if got := at(FiscalProviderStatusAskEvent); got != 30*time.Second {
		t.Errorf("status: %v", got)
	}
	setProviderState(t, d, fiscal.ProviderNone, "")
	if got := at(FiscalProviderStatusAskEvent); got != w.timeout {
		t.Errorf("after another choice: %v", got)
	}
}
