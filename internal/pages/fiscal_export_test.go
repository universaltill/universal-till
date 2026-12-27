package pages

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/dayrecords"
	"github.com/universaltill/universal-till/internal/diskspace"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/plugins"
)

// exportEnv is a shop that signs for real, a signer that describes downloads,
// and an archive.
type exportEnv struct {
	*pfEnv
	x      *fiscalExports
	asks   []map[string]string
	files  map[string][]byte // by export: what the signing service answers
	takes  bool
	refuse error
	sent   []sentExport
	disk   func() diskspace.Usage
	busy   bool
	during func(context.Context) error // while a file downloads
}

type sentExport struct {
	kind, period string
	files        map[string][]byte
	manifest     map[string]any
}

func newExportEnv(t *testing.T) *exportEnv {
	t.Helper()
	e := &exportEnv{pfEnv: newPFEnv(t), takes: true, files: map[string][]byte{}}
	const id = "com.test.signer"
	if _, err := e.dp.Db.Exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES ('hook-export', ?, ?, 'export', 1)`, id, plugins.FiscalExportAskEvent); err != nil {
		t.Fatal(err)
	}
	h := func(_ context.Context, ev plugins.Event) (json.RawMessage, error) {
		m := map[string]string{}
		if err := json.Unmarshal(ev.Payload, &m); err != nil {
			t.Error(err)
		}
		e.asks = append(e.asks, m)
		return json.RawMessage(fmt.Sprintf(`{"status":"ready","request":{"method":"POST","url":"https://files.example.com/%s","headers":{"accesstoken":"TOKEN-1"}}}`, m["export"])), nil
	}
	if _, err := plugins.SharedBus(e.dp.Db).SubscribeWithHandler(context.Background(), id, []string{plugins.FiscalExportAskEvent}, h); err != nil {
		t.Fatal(err)
	}
	e.dp.Cfg.DataDir = t.TempDir()
	e.x = &fiscalExports{d: e.dp,
		fetch: func(ctx context.Context, signer string, dl plugins.Download, w io.Writer, _ int64) (int64, error) {
			if signer != id || dl.Method != "POST" || dl.Headers["accesstoken"] != "TOKEN-1" {
				t.Errorf("fetch %s %+v", signer, dl)
			}
			if e.during != nil {
				if err := e.during(ctx); err != nil {
					return 0, err
				}
			}
			n, err := w.Write(e.files[dl.URL[strings.LastIndex(dl.URL, "/")+1:]])
			return int64(n), err
		},
		takes: func(context.Context) (bool, error) { return e.takes, nil },
		send: func(_ context.Context, kind string, p dayrecords.Package) error {
			if e.refuse != nil {
				return e.refuse
			}
			s := sentExport{kind: kind, period: p.Period, files: map[string][]byte{}}
			zr, err := zip.NewReader(bytes.NewReader(p.ZIP), int64(len(p.ZIP)))
			if err != nil {
				t.Error(err)
				return err
			}
			for _, f := range zr.File {
				r, _ := f.Open()
				s.files[f.Name], _ = io.ReadAll(r)
			}
			_ = json.Unmarshal(s.files["manifest.json"], &s.manifest)
			e.sent = append(e.sent, s)
			return nil
		},
		store: func() string { return "store-1" },
		probe: func(string) (diskspace.Usage, error) { return e.disk(), nil },
		busy:  func(context.Context) bool { return e.busy },
	}
	e.disk = func() diskspace.Usage { return diskspace.Usage{Free: 20 << 30, Total: 32 << 30} }
	return e
}

func (e *exportEnv) close(t *testing.T, ref, at string) {
	t.Helper()
	acc, ok := signingAccount(t.Context(), e.dp)
	if !ok {
		t.Fatal("no account")
	}
	if err := data.NewPOSRepo(e.dp.Db).KeepFiscalOtherReceipt(t.Context(), data.FiscalOtherReceipt{Ref: ref, Kind: "day_close", Provider: acc.Provider,
		Environment: acc.Environment, ReceiptNo: "ft#" + ref, QueueID: "q-1", SignedAt: at, Signatures: "[]"}); err != nil {
		t.Fatal(err)
	}
}

func (e *exportEnv) kinds() (out []string) {
	for _, s := range e.sent {
		out = append(out, fmt.Sprintf("%s %s %v", s.period[:10], s.kind, s.manifest["content"]))
	}
	return out
}

func closingZIP(folders ...string) []byte {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, f := range folders {
		w, _ := zw.Create(f + "/cashpointclosing.csv")
		_, _ = w.Write([]byte(f))
	}
	_ = zw.Close()
	return b.Bytes()
}

func deviceTAR(ats ...int64) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, at := range ats {
		body := fmt.Sprintf("entry %d", at)
		_ = tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("Unixt_%d_Sig-1_x.log", at), Mode: 0o600, Size: int64(len(body))})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	return b.Bytes()
}

func unix(s string) int64 {
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return at.Unix()
}

func TestFiscalExports_AfterEachClosing(t *testing.T) {
	e := newExportEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	now := time.Date(2027, 1, 15, 12, 30, 0, 0, time.UTC)
	if e.x.round(t.Context(), now); len(e.asks) != 0 {
		t.Fatalf("asked without a closing: %v", e.asks)
	}
	e.close(t, "day-1", "2027-01-15T12:00:00Z")
	e.files["closing"] = closingZIP("2027-01-15_00001")
	first := deviceTAR(unix("2027-01-10T10:00:00Z"), unix("2027-01-15T11:59:00Z"))
	e.files["device"] = first
	e.x.round(t.Context(), now)
	want := "2027-01-15 closing_export closing|2027-01-15 device_export whole_device_log"
	if got := strings.Join(e.kinds(), "|"); got != want {
		t.Fatalf("sent %s", got)
	}
	if !bytes.Equal(e.sent[0].files["closing-export.zip"], e.files["closing"]) || !bytes.Equal(e.sent[1].files["device-log.tar"], first) {
		t.Error("the files are not the originals")
	}
	if m := e.sent[0].manifest; m["closing_ref"] != "day-1" || m["closing_no"] != "ft#day-1" || m["store_id"] != "store-1" {
		t.Errorf("manifest %v", m)
	}
	// The window reaches past the closing, whose own time the service rounds.
	if e.asks[0]["export"] != "closing" || e.asks[0]["to"] <= "2027-01-15T12:00:00Z" || e.asks[0]["from"] >= "2027-01-15T00:00:00Z" {
		t.Errorf("asked %v", e.asks[0])
	}
	asked := len(e.asks)
	if e.x.round(t.Context(), now.Add(time.Hour)); len(e.asks) != asked || len(e.sent) != 2 {
		t.Error("fetched again without a new closing")
	}

	// Next day: only what is new on the device, the days before it overlapping.
	e.close(t, "day-2", "2027-01-16T12:00:00Z")
	e.files["closing"] = closingZIP("2027-01-16_00002")
	e.files["device"] = deviceTAR(unix("2027-01-10T10:00:00Z"), unix("2027-01-15T11:59:00Z"), unix("2027-01-16T11:59:00Z"))
	e.x.round(t.Context(), now.AddDate(0, 0, 1))
	if got := strings.Join(e.kinds()[2:], "|"); got != "2027-01-16 closing_export closing|2027-01-16 device_export new_device_entries" {
		t.Fatalf("sent %s", got)
	}
	if e.asks[asked]["from"] <= "2027-01-15T12:00:00Z" || e.asks[asked]["from"] >= "2027-01-15T12:01:00Z" {
		t.Errorf("the second window starts at %s", e.asks[asked]["from"])
	}
	if body := e.sent[3].files["device-log.tar"]; bytes.Contains(body, []byte("entry 1799575200")) || !bytes.Contains(body, []byte(fmt.Sprintf("entry %d", unix("2027-01-16T11:59:00Z")))) {
		t.Error("the new entries are not the new ones")
	}

	// A new month: the whole log again.
	e.close(t, "day-3", "2027-02-01T12:00:00Z")
	e.files["device"] = deviceTAR(unix("2027-01-10T10:00:00Z"), unix("2027-02-01T11:59:00Z"))
	e.x.round(t.Context(), time.Date(2027, 2, 1, 12, 30, 0, 0, time.UTC))
	if got := e.kinds(); got[len(got)-1] != "2027-02-01 device_export whole_device_log" {
		t.Fatalf("sent %v", got)
	}
}

// A device log that no longer reaches back to what is stored is another
// device: all of it is new.
func TestFiscalExports_AnotherDevice(t *testing.T) {
	e := newExportEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.files["closing"] = closingZIP("2027-01-15_00001")
	e.close(t, "day-1", "2027-01-15T12:00:00Z")
	e.files["device"] = deviceTAR(unix("2027-01-15T11:00:00Z"))
	e.x.round(t.Context(), time.Date(2027, 1, 15, 12, 30, 0, 0, time.UTC))
	e.close(t, "day-2", "2027-01-16T12:00:00Z")
	e.files["device"] = deviceTAR(unix("2027-01-16T11:00:00Z"))
	e.x.round(t.Context(), time.Date(2027, 1, 16, 12, 30, 0, 0, time.UTC))
	if got := e.kinds(); len(got) != 4 || got[3] != "2027-01-16 device_export whole_device_log" {
		t.Fatalf("sent %v", got)
	}
}

// An empty answer is a gap, never a success, and it does not hold back the
// other files; a refused upload is tried again.
func TestFiscalExports_AGapStaysOpen(t *testing.T) {
	e := newExportEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.close(t, "day-1", "2027-01-15T12:00:00Z")
	now := time.Date(2027, 1, 15, 12, 30, 0, 0, time.UTC)
	e.files["device"] = deviceTAR(unix("2027-01-15T11:00:00Z"))
	wait := e.x.round(t.Context(), now)
	if got := e.kinds(); len(got) != 1 || got[0] != "2027-01-15 device_export whole_device_log" {
		t.Fatalf("sent %v", got)
	}
	if wait < 30*time.Minute {
		t.Errorf("tries again after %v: a large file must not be fetched every few minutes", wait)
	}
	e.files["closing"] = closingZIP("2027-01-15_00001")
	e.refuse = errors.New("offline")
	e.x.round(t.Context(), now.Add(time.Hour))
	if len(e.sent) != 1 {
		t.Fatal("sent while refused")
	}
	e.refuse = nil
	e.x.round(t.Context(), now.Add(2*time.Hour))
	if got := e.kinds(); len(got) != 2 || got[1] != "2027-01-15 closing_export closing" {
		t.Fatalf("sent %v", got)
	}
}

func TestFiscalExports_NothingForATestAccountOrAnArchiveThatIsOff(t *testing.T) {
	e := newExportEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvSandbox)
	e.close(t, "day-1", "2027-01-15T12:00:00Z")
	now := time.Date(2027, 1, 15, 12, 30, 0, 0, time.UTC)
	e.x.round(t.Context(), now)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.close(t, "day-1", "2027-01-15T12:00:00Z")
	e.takes = false
	e.x.round(t.Context(), now)
	if len(e.asks) != 0 || len(e.sent) != 0 {
		t.Fatalf("asked %v, sent %v", e.asks, e.kinds())
	}
}

// A full disk stops sales, so an export never takes the last space: not at the
// start and not while it downloads.
func TestFiscalExports_NeverFillTheDisk(t *testing.T) {
	const total = 32 << 30
	floor := diskspace.Floor(total)
	now := time.Date(2027, 1, 15, 12, 30, 0, 0, time.UTC)
	for name, free := range map[string][]uint64{
		"already low":       {floor - 1},
		"no room for more":  {floor + 10},
		"low while loading": {floor + 1<<30, floor - 1},
	} {
		e := newExportEnv(t)
		e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
		e.close(t, "day-1", "2027-01-15T12:00:00Z")
		e.files["closing"] = closingZIP("2027-01-15_00001")
		e.files["device"] = deviceTAR(unix("2027-01-15T11:00:00Z"))
		looks := 0
		e.disk = func() diskspace.Usage {
			f := free[min(looks, len(free)-1)]
			looks++
			return diskspace.Usage{Free: f, Total: total}
		}
		if wait := e.x.round(t.Context(), now); len(e.sent) != 0 || wait < fiscalExportAgain {
			t.Errorf("%s: sent %v, again after %v", name, e.kinds(), wait)
		}
		if left, _ := os.ReadDir(e.dp.Cfg.DataDir); len(left) != 0 {
			t.Errorf("%s: files left on the till: %v", name, left)
		}
		if name == "already low" && len(e.asks) != 0 {
			t.Errorf("%s: asked for a download", name)
		}
		e.disk = func() diskspace.Usage { return diskspace.Usage{Free: 20 << 30, Total: total} }
		if e.x.round(t.Context(), now.Add(48*time.Hour)); len(e.sent) != 2 {
			t.Errorf("%s: with room again sent %v", name, e.kinds())
		}
	}
}

// The new entries of a device log are a second file beside the whole one.
func TestFiscalExports_TheSecondDeviceFileNeedsRoomToo(t *testing.T) {
	e := newExportEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.close(t, "day-1", "2027-01-15T12:00:00Z")
	e.files["closing"] = closingZIP("2027-01-15_00001")
	e.files["device"] = deviceTAR(unix("2027-01-15T11:00:00Z"))
	now := time.Date(2027, 1, 15, 12, 30, 0, 0, time.UTC)
	e.x.round(t.Context(), now)
	e.close(t, "day-2", "2027-01-16T12:00:00Z")
	e.files["device"] = deviceTAR(unix("2027-01-15T11:00:00Z"), unix("2027-01-16T11:00:00Z"))
	e.disk = func() diskspace.Usage {
		if files, _ := os.ReadDir(e.dp.Cfg.DataDir); len(files) > 1 {
			return diskspace.Usage{Total: 32 << 30}
		}
		return diskspace.Usage{Free: 20 << 30, Total: 32 << 30}
	}
	e.x.round(t.Context(), now.Add(24*time.Hour))
	if got := e.kinds(); len(got) != 3 || !strings.Contains(got[2], "closing_export") {
		t.Errorf("sent %v, want the second closing but not its device log", got)
	}
	if left, _ := os.ReadDir(e.dp.Cfg.DataDir); len(left) != 0 {
		t.Errorf("files left on the till: %v", left)
	}
}

// Each try sends the parts of a grown log again, and they stay for ten years:
// the device log waits longer after every failure in a row.
func TestFiscalExports_ADeviceLogThatFailsWaitsLonger(t *testing.T) {
	e := newExportEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.close(t, "day-1", "2027-01-15T12:00:00Z")
	e.files["closing"] = closingZIP("2027-01-15_00001")
	e.files["device"] = []byte("not a log")
	device := func() (n int) {
		for _, a := range e.asks {
			if a["export"] == "device" {
				n++
			}
		}
		return n
	}
	start := time.Date(2027, 1, 15, 12, 30, 0, 0, time.UTC)
	var at []int
	for h := range 60 {
		before := device()
		if e.x.round(t.Context(), start.Add(time.Duration(h)*time.Hour)); device() > before {
			at = append(at, h)
		}
	}
	if fmt.Sprint(at) != "[0 1 4 13 37]" {
		t.Errorf("tried at hours %v", at)
	}
	e.files["device"] = deviceTAR(unix("2027-01-15T11:00:00Z"))
	if e.x.round(t.Context(), start.Add(100*time.Hour)); len(e.sent) != 2 || e.x.deviceFails != 0 {
		t.Errorf("sent %v, failures %d", e.kinds(), e.x.deviceFails)
	}
}

// The signer's answer holds the account's access token (ut-docs#8977). It
// serves that one request: nothing keeps it in the database, which the pages
// and the cloud read, in an upload or in a file on the till.
func TestFiscalExports_TheTokenIsKeptNowhere(t *testing.T) {
	e := newExportEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.close(t, "day-1", "2027-01-15T12:00:00Z")
	e.files["device"] = deviceTAR(unix("2027-01-15T11:00:00Z")) // and a closing that fails: its error is kept
	e.x.round(t.Context(), time.Date(2027, 1, 15, 12, 30, 0, 0, time.UTC))
	if len(e.asks) != 2 || len(e.sent) != 1 {
		t.Fatalf("asks %v, sent %v", e.asks, e.kinds())
	}
	if s := fmt.Sprintf("%s", e.sent); strings.Contains(s, "TOKEN-1") {
		t.Error("an upload holds the token")
	}
	if left, _ := os.ReadDir(e.dp.Cfg.DataDir); len(left) != 0 {
		t.Errorf("files left on the till: %v", left)
	}
	if got := tablesHolding(t, e.dp.Db, "TOKEN-1"); len(got) != 0 {
		t.Errorf("tables that hold the token: %v", got)
	}
	if got := tablesHolding(t, e.dp.Db, "ft#day-1"); len(got) == 0 {
		t.Error("the search finds nothing at all")
	}
}

func tablesHolding(t *testing.T, db *sql.DB, text string) (out []string) {
	t.Helper()
	query := func(q string) (rows [][]any) {
		r, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		cols, _ := r.Columns()
		for r.Next() {
			row, ptr := make([]any, len(cols)), make([]any, len(cols))
			for i := range row {
				ptr[i] = &row[i]
			}
			if err := r.Scan(ptr...); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		}
		return rows
	}
	for _, tb := range query(`SELECT name FROM sqlite_master WHERE type = 'table'`) {
		name := fmt.Sprintf("%s", tb[0])
		for _, row := range query(`SELECT * FROM "` + name + `"`) {
			if strings.Contains(fmt.Sprintf("%s", row), text) {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// A shop that the cloud marks as a test shop tries the whole way out with a
// test account; a real shop's tests never go into the archive.
func TestFiscalExports_ATestShopMayUseATestAccount(t *testing.T) {
	e := newExportEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvSandbox)
	e.close(t, "day-1", "2027-01-15T12:00:00Z")
	e.files["closing"] = closingZIP("2027-01-15_00001")
	e.files["device"] = deviceTAR(unix("2027-01-15T11:00:00Z"))
	now := time.Date(2027, 1, 15, 12, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		mark string
		sent int
	}{{"", 0}, {"false", 0}, {"true", 2}} {
		if c.mark != "" {
			if err := e.dp.Settings.Set(t.Context(), entitlement.KeyTestShop, c.mark); err != nil {
				t.Fatal(err)
			}
		}
		if e.x.round(t.Context(), now); len(e.sent) != c.sent {
			t.Errorf("test shop %q: sent %v", c.mark, e.kinds())
		}
	}
}

// The signing service may do one thing at a time, and an export takes longer
// than a sale waits for its signature (ut-docs#9002): the sale goes first.
func TestFiscalExports_SalesGoFirst(t *testing.T) {
	e := newExportEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.close(t, "day-1", "2027-01-15T12:00:00Z")
	e.files["closing"] = closingZIP("2027-01-15_00001")
	e.files["device"] = deviceTAR(unix("2027-01-15T11:00:00Z"))
	now := time.Date(2027, 1, 15, 12, 30, 0, 0, time.UTC)

	e.busy = true
	if wait := e.x.round(t.Context(), now); len(e.asks) != 0 || wait > 2*time.Minute {
		t.Fatalf("something is being sold: asked %v, looks again after %v", e.asks, wait)
	}

	// A sale that starts during the download: it stops at once, and the sale
	// waits longer, because the service may not have noticed yet.
	e.busy = false
	t.Cleanup(func() { fiscalAsks.Store(0); fiscalExportUntil.Store(0) })
	e.during = func(ctx context.Context) error {
		if fiscalWait(time.Second) != fiscalClosingWait {
			t.Error("a sale during the download waits the usual time only")
		}
		fiscalAsks.Store(1)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
			t.Error("the download goes on beside a sale")
			return nil
		}
	}
	wait := e.x.round(t.Context(), now)
	if len(e.sent) != 0 || wait > 2*time.Minute || e.x.deviceFails != 0 || len(e.asks) != 1 {
		t.Errorf("sent %v, asked %v, again after %v, failures %d", e.kinds(), e.asks, wait, e.x.deviceFails)
	}
	if fiscalWait(time.Second) != fiscalClosingWait {
		t.Error("right after the stop a sale waits the usual time only")
	}
	if left, _ := os.ReadDir(e.dp.Cfg.DataDir); len(left) != 0 {
		t.Errorf("files left on the till: %v", left)
	}

	fiscalAsks.Store(0)
	e.during = nil
	if e.x.round(t.Context(), now.Add(time.Minute)); len(e.sent) != 2 {
		t.Errorf("after the sale: sent %v", e.kinds())
	}
	if fiscalWait(time.Second) != time.Second {
		t.Error("the longer wait does not end with the download")
	}
}
