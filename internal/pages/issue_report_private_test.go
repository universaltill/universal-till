package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/issuereport"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8773: from a real shop database to the meta.json that is uploaded,
// a log line loses every name, till, device and voucher number of the shop.
// The lines are of a kind no shape rule knows.
func TestIssueReportPost_LogsCarryNoShopValues(t *testing.T) {
	withTempIssueReportDir(t)
	logging.ResetRecent()
	t.Cleanup(logging.ResetRecent)
	mux, d := newIssueReportTestMuxDeps(t)
	db := d.Db
	repo := data.NewPOSRepo(db)
	for _, q := range []string{
		`INSERT INTO users(id,username,display_name,role,is_active) VALUES('u1','jdoe','Jordan Example','cashier',1)`,
		`INSERT INTO tills(id,name,bearer_hash,enrolled_at,device_id) VALUES('t1','Bar South','h','2024-01-01T00:00:00Z','till-aabbccddeeff')`,
		`INSERT INTO settings(key,value) VALUES('till.name','Front Desk') ON CONFLICT(key) DO UPDATE SET value='Front Desk'`,
		`INSERT INTO registers(id,name,is_active) VALUES('r-old','Old Kiosk',0)`,
		`INSERT INTO customers(id,name,email,phone) VALUES('c1','Robin Sample','robin@localhost','020 555 0142')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := repo.CreateVoucher(t.Context(), nil, data.Voucher{ID: "GS-2026-004711", OriginalAmountMinor: 1000,
		BalanceMinor: 1000, Currency: "EUR", IssuedSaleID: "s1", CreatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	orig := issuereport.PrivateValuesLookup
	t.Cleanup(func() { issuereport.PrivateValuesLookup = orig })
	issuereport.PrivateValuesLookup = func(text string) (issuereport.PrivateValues, error) {
		return reportPrivateValues(t.Context(), d, text)
	}
	private := []string{"jdoe", "Jordan Example", "Bar South", "till-aabbccddeeff", "Front Desk", "Old Kiosk", "GS-2026-004711", "Robin Sample", "robin@localhost", "020 555 0142", "205550142"}
	for _, v := range private {
		logging.L().Errorf("odd line about %s here", v)
	}

	body, ctype := multipartIssueReport(t, "it broke", false, false)
	req := httptest.NewRequest(http.MethodPost, "/api/issue-reports", body)
	req.Header.Set("Content-Type", ctype)
	req = auth.WithUser(req, auth.User{ID: "u1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	bundles, err := issuereport.Pending()
	if err != nil || len(bundles) != 1 {
		t.Fatalf("pending: %v %d", err, len(bundles))
	}
	raw, err := os.ReadFile(filepath.Join(bundles[0].Dir, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "odd line about "); n != len(private) {
		t.Fatalf("%d of %d lines in the report", n, len(private))
	}
	for _, v := range private {
		if strings.Contains(string(raw), v) {
			t.Errorf("the report carries %q", v)
		}
	}
	if !strings.Contains(string(raw), "odd line about …4711 here") {
		t.Errorf("the voucher's last 4 characters are gone")
	}
}

// What can be read is used when a table cannot be.
func TestReportPrivateValues_KeepsWhatItCouldRead(t *testing.T) {
	_, d := newIssueReportTestMuxDeps(t)
	db := d.Db
	if _, err := db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('u1','jdoe','Jordan Example','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE tills`); err != nil {
		t.Fatal(err)
	}
	got, err := reportPrivateValues(t.Context(), d, "x")
	if err == nil {
		t.Error("the missing table was not reported")
	}
	if !strings.Contains(strings.Join(got.People, ","), "jdoe") {
		t.Errorf("People = %q", got.People)
	}
}

// The hook the running till installs, not one a test wrote: Init sets it, and
// it reads this shop's database.
func TestInitInstallsThePrivateValuesLookup(t *testing.T) {
	chdirRoot(t)
	paths.Init(t.TempDir())
	d := &db.DB{DB: openPagesTestDB(t)}
	defer d.Close()
	if _, err := d.DB.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('u1','jdoe','Jordan Example','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	orig := issuereport.PrivateValuesLookup
	t.Cleanup(func() { issuereport.PrivateValuesLookup = orig })
	issuereport.PrivateValuesLookup = nil
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	cfg := &config.Config{Theme: "default", Locales: config.Locales{Currency: "GBP", TaxRateBP: 2000}}
	pm, err := plugins.Init(ctx, cfg, d.DB)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	Init(ctx, ctx, cfg, pm, d.DB, nil, &wg)
	t.Cleanup(func() { httpx.InitRailVisibility(nil) })
	if issuereport.PrivateValuesLookup == nil {
		t.Fatal("Init installs no lookup")
	}
	got, err := issuereport.MaskLogs([]logging.Problem{{Msg: "odd line about Jordan Example"}})
	if err != nil || got[0].Msg != "odd line about [name]" {
		t.Fatalf("got %+v, %v", got, err)
	}
}
