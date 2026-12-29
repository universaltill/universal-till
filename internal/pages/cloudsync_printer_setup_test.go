package pages

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/pages/common"
)

func printerSetting(t *testing.T, d *common.Deps, key string) string {
	t.Helper()
	v, _, err := d.Settings.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func printerAudits(t *testing.T, d *common.Deps) []string {
	t.Helper()
	rows, err := d.Db.QueryContext(t.Context(), `SELECT data_json FROM audit_log WHERE action = 'printer_settings_changed' AND actor_id = 'system'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestCloudSetPrinter_SavesAndIsIdempotent(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	p := cloudsync.ShopSetupPayload{"device_id": "x", "mode": "network", "address": " 192.168.1.50:9100 ", "charset": "cp858", "drawer_pin": "5", "kitchen_address": "10.0.0.9"}
	if msg, err := cloudSetPrinter(t.Context(), d, p); err != nil || msg != "printer saved" {
		t.Fatalf("msg=%q err=%v", msg, err)
	}
	for k, want := range map[string]string{
		keyPrinterMode: "network", keyPrinterAddress: "192.168.1.50:9100", keyPrinterCharset: "cp858",
		keyPrinterDrawerPin: "5", keyPrinterKitchen: "10.0.0.9",
	} {
		if got := printerSetting(t, d, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	audits := printerAudits(t, d)
	if len(audits) != 1 {
		t.Fatalf("audits = %v", audits)
	}
	// The till's rule (ut-docs#866): the audit names no network address.
	if strings.Contains(audits[0], "192.168") || strings.Contains(audits[0], "10.0.0.9") {
		t.Fatalf("the audit holds an address: %s", audits[0])
	}
	if msg, err := cloudSetPrinter(t.Context(), d, p); err != nil || msg != "printer unchanged" {
		t.Fatalf("redelivery: msg=%q err=%v", msg, err)
	}
	if n := len(printerAudits(t, d)); n != 1 {
		t.Fatalf("a redelivery was audited again: %d", n)
	}
}

// Only the fields that are sent change; the kitchen printer can be cleared.
func TestCloudSetPrinter_Partial(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	setNetworkPrinter(t, d, "192.168.1.50")
	if err := d.Settings.Set(t.Context(), keyPrinterKitchen, "10.0.0.9"); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetPrinter(t.Context(), d, cloudsync.ShopSetupPayload{"kitchen_address": ""}); err != nil {
		t.Fatal(err)
	}
	if got := printerSetting(t, d, keyPrinterAddress); got != "192.168.1.50" {
		t.Errorf("address = %q", got)
	}
	if got := printerSetting(t, d, keyPrinterKitchen); got != "" {
		t.Errorf("kitchen = %q, want cleared", got)
	}
	if _, err := cloudSetPrinter(t.Context(), d, cloudsync.ShopSetupPayload{"mode": "off"}); err != nil {
		t.Fatal(err)
	}
	if got := printerSetting(t, d, keyPrinterMode); got != "off" {
		t.Errorf("mode = %q", got)
	}
}

func TestCloudSetPrinter_Refuses(t *testing.T) {
	old := ownLANAddresses
	t.Cleanup(func() { ownLANAddresses = old })
	ownLANAddresses = func() []net.IP { return []net.IP{net.IPv4(192, 168, 1, 7)} }
	for name, tc := range map[string]struct {
		p    cloudsync.ShopSetupPayload
		want string
	}{
		"public address":        {cloudsync.ShopSetupPayload{"mode": "network", "address": "8.8.8.8:9100"}, errPrinterAddress.Error()},
		"host name":             {cloudsync.ShopSetupPayload{"mode": "network", "address": "printer.example.com"}, errPrinterAddress.Error()},
		"this till itself":      {cloudsync.ShopSetupPayload{"mode": "network", "address": "127.0.0.1:9100"}, errPrinterAddress.Error()},
		"cloud metadata":        {cloudsync.ShopSetupPayload{"mode": "network", "address": "169.254.169.254"}, errPrinterAddress.Error()},
		"system port":           {cloudsync.ShopSetupPayload{"mode": "network", "address": "192.168.1.1:80"}, errPrinterAddress.Error()},
		"bad port":              {cloudsync.ShopSetupPayload{"mode": "network", "address": "192.168.1.1:99999"}, errPrinterAddress.Error()},
		"no address":            {cloudsync.ShopSetupPayload{"mode": "network"}, errPrinterAddress.Error()},
		"public kitchen":        {cloudsync.ShopSetupPayload{"kitchen_address": "1.1.1.1"}, errPrinterAddress.Error()},
		"any file as device":    {cloudsync.ShopSetupPayload{"mode": "device", "device": "/etc/passwd"}, errPrinterDevice.Error()},
		"path tricks":           {cloudsync.ShopSetupPayload{"mode": "device", "device": "/dev/usb/../sda"}, errPrinterDevice.Error()},
		"kitchen on a file":     {cloudsync.ShopSetupPayload{"kitchen_address": "/dev/sda"}, errPrinterAddress.Error()},
		"system name as option": {cloudsync.ShopSetupPayload{"mode": "system", "address": "-oraw"}, errPrinterQueue.Error()},
		// A sent address is checked whatever the mode: the till's own form shows
		// it, and a manager who picks Network there would use it.
		"outside address beside a device": {cloudsync.ShopSetupPayload{"mode": "device", "device": "/dev/usb/lp0", "address": "203.0.113.9:9100"}, errPrinterAddress.Error()},
		"outside address while off":       {cloudsync.ShopSetupPayload{"mode": "off", "address": "203.0.113.9:9100"}, errPrinterAddress.Error()},
		"outside address as a queue":      {cloudsync.ShopSetupPayload{"mode": "system", "address": "203.0.113.9"}, errPrinterQueue.Error()},
		"host name as a queue":            {cloudsync.ShopSetupPayload{"mode": "system", "address": "printer.example.com"}, errPrinterQueue.Error()},
		"another service's port":          {cloudsync.ShopSetupPayload{"mode": "network", "address": "192.168.1.20:8080"}, errPrinterAddress.Error()},
		"a database's port":               {cloudsync.ShopSetupPayload{"kitchen_address": "192.168.1.20:6379"}, errPrinterAddress.Error()},
		"port after the last raw one":     {cloudsync.ShopSetupPayload{"kitchen_address": "192.168.1.20:9110"}, errPrinterAddress.Error()},
		"this till's own address":         {cloudsync.ShopSetupPayload{"mode": "network", "address": "192.168.1.7:9100"}, errPrinterAddress.Error()},
		"this till's kitchen address":     {cloudsync.ShopSetupPayload{"kitchen_address": "192.168.1.7"}, errPrinterAddress.Error()},
		"mode":                            {cloudsync.ShopSetupPayload{"mode": "fax"}, "bad mode"},
		"charset":                         {cloudsync.ShopSetupPayload{"charset": "ebcdic"}, "bad charset"},
		"drawer pin":                      {cloudsync.ShopSetupPayload{"drawer_pin": "3"}, "bad drawer_pin"},
		"wrong shape":                     {cloudsync.ShopSetupPayload{"mode": true}, "bad mode"},
		"nothing":                         {cloudsync.ShopSetupPayload{"device_id": "x"}, "nothing to change"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newCloudSyncTestDeps(t)
			if msg, err := cloudSetPrinter(t.Context(), d, tc.p); err == nil || err.Error() != tc.want {
				t.Fatalf("msg=%q err=%v, want %q", msg, err, tc.want)
			}
			if got := printerSetting(t, d, keyPrinterMode); got != "" {
				t.Fatalf("mode was written: %q", got)
			}
			if n := len(printerAudits(t, d)); n != 0 {
				t.Fatalf("%d audits for a refusal", n)
			}
		})
	}
}

// What a manager typed at the till stays, and does not block another field.
func TestCloudSetPrinter_LeavesTheTillsOwnAddress(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	setNetworkPrinter(t, d, "printer.local:8080")
	if _, err := cloudSetPrinter(t.Context(), d, cloudsync.ShopSetupPayload{"charset": "win1250"}); err != nil {
		t.Fatal(err)
	}
	if got := printerSetting(t, d, keyPrinterAddress); got != "printer.local:8080" {
		t.Errorf("address = %q", got)
	}
}

func TestCloudSetPrinter_USBDevice(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	if _, err := cloudSetPrinter(t.Context(), d, cloudsync.ShopSetupPayload{"mode": "device", "device": "/dev/usb/lp0"}); err != nil {
		t.Fatal(err)
	}
	if got := printerSetting(t, d, keyPrinterDevice); got != "/dev/usb/lp0" {
		t.Fatalf("device = %q", got)
	}
}

// resetPrinterSearch forgets the process's last search, before the test and
// after it.
func resetPrinterSearch(t *testing.T) {
	t.Helper()
	reset := func() {
		printerSearch.Lock()
		printerSearch.last = nil
		printerSearch.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

func printerReport(t *testing.T, d *common.Deps) map[string]any {
	t.Helper()
	raw, err := json.Marshal(remotePrinterSetupReport(t.Context(), d))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func waitPrinterSearch(t *testing.T, d *common.Deps, want string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if s, _ := printerReport(t, d)["search"].(map[string]any); s != nil && s["state"] == want {
			return s
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("search never became %q: %v", want, printerReport(t, d)["search"])
	return nil
}

// The search never holds up the check-in: the message is answered while it
// runs, and its end wakes the check-in so my. sees the list.
func TestCloudFindPrinters_RunsInTheBackground(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	d.CloudSyncNow = make(chan struct{}, 1)
	resetPrinterSearch(t)
	release := make(chan struct{})
	calls := make(chan struct{}, 4)
	old := discoveryBrowsePrinters
	t.Cleanup(func() { discoveryBrowsePrinters = old })
	discoveryBrowsePrinters = func(context.Context, time.Duration) ([]discovery.PrinterCandidate, error) {
		calls <- struct{}{}
		<-release
		return []discovery.PrinterCandidate{{Name: "TM-m30", Address: "192.168.1.50:9100"}, {Name: "far", Address: "8.8.8.8:9100"}}, nil
	}
	if msg, err := cloudFindPrinters(t.Context(), d, nil); err != nil || msg != "search started" {
		t.Fatalf("msg=%q err=%v", msg, err)
	}
	waitPrinterSearch(t, d, "searching")
	if msg, err := cloudFindPrinters(t.Context(), d, nil); err != nil || msg != "search already running" {
		t.Fatalf("second: msg=%q err=%v", msg, err)
	}
	close(release)
	s := waitPrinterSearch(t, d, "done")
	found, _ := s["found"].([]any)
	if len(found) != 1 || found[0].(map[string]any)["address"] != "192.168.1.50:9100" || found[0].(map[string]any)["name"] != "TM-m30" {
		t.Fatalf("found = %v, want the one private address", s["found"])
	}
	if len(calls) != 1 {
		t.Fatalf("%d searches ran", len(calls))
	}
	select {
	case <-d.CloudSyncNow:
	case <-time.After(2 * time.Second):
		t.Fatal("the end of the search did not wake the check-in")
	}
}

func TestCloudFindPrinters_FailureIsNotAnEmptyList(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	resetPrinterSearch(t)
	old := discoveryBrowsePrinters
	t.Cleanup(func() { discoveryBrowsePrinters = old })
	discoveryBrowsePrinters = func(context.Context, time.Duration) ([]discovery.PrinterCandidate, error) {
		return nil, errors.New("no network")
	}
	if _, err := cloudFindPrinters(t.Context(), d, nil); err != nil {
		t.Fatal(err)
	}
	if s := waitPrinterSearch(t, d, "failed"); s["found"] != nil {
		t.Fatalf("a failed search reported a list: %v", s)
	}
}

func TestPrinterSetupReport(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	resetPrinterSearch(t)
	if m := printerReport(t, d); m["mode"] != "off" || m["paper_mm"] != float64(80) || m["search"] != nil {
		t.Fatalf("fresh till: %v", m)
	}
	setNetworkPrinter(t, d, "192.168.1.50")
	id, err := data.NewPOSRepo(d.Db).CreateKitchenStation(t.Context(), "Bar", "printer", "192.168.1.60")
	if err != nil {
		t.Fatal(err)
	}
	m := printerReport(t, d)
	if m["mode"] != "network" || m["address"] != "192.168.1.50" || m["charset"] != "utf8" || m["drawer_pin"] != "2" {
		t.Fatalf("report = %v", m)
	}
	got := false
	for _, s := range m["stations"].([]any) {
		row := s.(map[string]any)
		got = got || row["id"] == id && row["address"] == "192.168.1.60"
	}
	if !got {
		t.Fatalf("stations = %v", m["stations"])
	}
}

func TestCloudSetStationPrinter(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	repo := data.NewPOSRepo(d.Db)
	id, err := repo.CreateKitchenStationWithEnabled(t.Context(), "Bar", "printer", "", false)
	if err != nil {
		t.Fatal(err)
	}
	set := func(st, addr string) (string, error) {
		return cloudSetStationPrinter(t.Context(), d, cloudsync.ShopSetupPayload{"station_id": st, "address": addr})
	}
	if msg, err := set(id, "192.168.1.60"); err != nil || msg != "printer of kitchen station Bar saved" {
		t.Fatalf("msg=%q err=%v", msg, err)
	}
	st, _, err := repo.GetKitchenStation(t.Context(), id)
	if err != nil || st.PrinterAddress != "192.168.1.60" || st.Enabled {
		t.Fatalf("station = %+v err=%v", st, err)
	}
	if kitchenAuditCount(t, d, id, "kitchen_station_printer") != 1 {
		t.Fatal("not audited")
	}
	if _, err := set(id, "192.168.1.60"); err != nil {
		t.Fatal(err)
	}
	if kitchenAuditCount(t, d, id, "kitchen_station_printer") != 1 {
		t.Fatal("a redelivery was audited again")
	}
	if _, err := set(id, "8.8.8.8"); err == nil || err.Error() != errPrinterAddress.Error() {
		t.Fatalf("public address: %v", err)
	}
	if _, err := set("nope", "192.168.1.60"); err == nil {
		t.Fatal("an unknown station was accepted")
	}
	// An enabled station without a printer swallows its tickets.
	if err := repo.SetKitchenStationEnabled(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := set(id, ""); err == nil {
		t.Fatal("the printer of a station in use was cleared")
	}
}

func TestCloudSetItemStations(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	repo := data.NewPOSRepo(d.Db)
	if _, err := d.Db.Exec(`INSERT INTO items (id, sku, name, base_price, is_active) VALUES ('it-1', 'S1', 'Latte', 390, 1)`); err != nil {
		t.Fatal(err)
	}
	bar, err := repo.CreateKitchenStation(t.Context(), "Bar", "display", "")
	if err != nil {
		t.Fatal(err)
	}
	set := func(item, ids string) (string, error) {
		return cloudSetItemStations(t.Context(), d, cloudsync.ShopSetupPayload{"item_id": item, "station_ids": ids})
	}
	if msg, err := set("it-1", `["`+bar+`"]`); err != nil || msg != "Latte: 1 kitchen stations" {
		t.Fatalf("msg=%q err=%v", msg, err)
	}
	if got, _ := repo.ItemStationRoutes(t.Context(), "it-1"); len(got) != 1 || got[0] != bar {
		t.Fatalf("routes = %v", got)
	}
	raw, _ := json.Marshal(remoteItemStationsReport(t.Context(), d))
	if string(raw) != `[{"id":"it-1","station_ids":["`+bar+`"]}]` {
		t.Fatalf("report = %s", raw)
	}
	for name, c := range map[string][2]string{
		"unknown item": {"nope", `["` + bar + `"]`}, "unknown station": {"it-1", `["nope"]`}, "no list": {"it-1", `x`}, "missing": {"it-1", ""},
	} {
		if _, err := set(c[0], c[1]); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// An empty list means "as the category says".
	if _, err := set("it-1", `[]`); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.ItemStationRoutes(t.Context(), "it-1"); len(got) != 0 {
		t.Fatalf("routes = %v", got)
	}
	if raw, _ := json.Marshal(remoteItemStationsReport(t.Context(), d)); string(raw) != `[]` {
		t.Fatalf("report = %s, want an empty list that replaces the cloud's copy", raw)
	}
	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://10.0.0.2:8080"); err != nil {
		t.Fatal(err)
	}
	if _, err := set("it-1", `["`+bar+`"]`); err == nil {
		t.Fatal("an additional till changed shared routing")
	}
}

// The network addresses of the printers leave the till only after the cloud
// asked for them (ut-docs#8963).
func TestPrinterSetup_SentOnlyWhenTheCloudAsks(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	resetPrinterSearch(t)
	send := func(asked string) map[string]any {
		t.Helper()
		if err := d.Settings.Set(t.Context(), entitlement.KeySetupReports, asked); err != nil {
			t.Fatal(err)
		}
		extra := map[string]any{}
		(&configReportGate{}).add(t.Context(), d, extra)
		if !hasKey(extra, "categories") {
			t.Fatal("the other lists were held back")
		}
		return extra
	}
	if e := send(""); hasKey(e, "printer_setup") || hasKey(e, "item_stations") {
		t.Fatalf("sent without being asked: %v", e)
	}
	if e := send("printer_setup"); !hasKey(e, "printer_setup") || hasKey(e, "item_stations") {
		t.Fatalf("asked for printer_setup only: %v", e)
	}
}

// A port that is not a raw printing one is taken only for a printer that this
// till's own last search found; never this till, never outside.
func TestCloudSetPrinter_TakesAFoundPrinterOnAnotherPort(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	resetPrinterSearch(t)
	oldOwn, oldBrowse := ownLANAddresses, discoveryBrowsePrinters
	t.Cleanup(func() { ownLANAddresses, discoveryBrowsePrinters = oldOwn, oldBrowse })
	ownLANAddresses = func() []net.IP { return []net.IP{net.IPv4(192, 168, 1, 7)} }
	discoveryBrowsePrinters = func(context.Context, time.Duration) ([]discovery.PrinterCandidate, error) {
		return []discovery.PrinterCandidate{{Name: "Odd", Address: "192.168.1.70:4028"}, {Name: "Self", Address: "192.168.1.7:4028"},
			{Name: "Out", Address: "203.0.113.9:9100"}, {Name: "System", Address: "192.168.1.70:80"}}, nil
	}
	set := func(addr string) error {
		_, err := cloudSetPrinter(t.Context(), d, cloudsync.ShopSetupPayload{"mode": "network", "address": addr, "kitchen_address": addr})
		return err
	}
	if err := set("192.168.1.70:4028"); err == nil {
		t.Fatal("taken before any search")
	}
	if _, err := cloudFindPrinters(t.Context(), d, nil); err != nil {
		t.Fatal(err)
	}
	if s := waitPrinterSearch(t, d, "done"); len(s["found"].([]any)) != 1 {
		t.Fatalf("found = %v", s["found"])
	}
	if err := set("192.168.1.70:4028"); err != nil {
		t.Errorf("the found printer: %v", err)
	}
	for _, bad := range []string{"192.168.1.70:4029", "192.168.1.71:4028", "192.168.1.7:4028", "203.0.113.9:9100", "192.168.1.70:80"} {
		if err := set(bad); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
}
