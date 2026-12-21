package pages

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8211 slice 1a: the outage record opens by itself on the first
// unsigned sale, closes on the next approved signature, and shows its length.
// Nothing here signs or edits a sale (ADR-0056).

func TestSigningOutageReasonFor(t *testing.T) {
	cases := []struct {
		name string
		res  fiscalSignResult
		want string
	}{
		{"backend", fiscalSignResult{Outcome: fiscalSignFailedBackend}, "signer_unreachable"},
		{"entry", fiscalSignResult{Outcome: fiscalSignFailedEntry}, "signer_error"},
		{"offline skip, no detail", fiscalSignResult{Outcome: fiscalSignSkippedOffline}, "offline"},
		{"offline skip", fiscalSignResult{Outcome: fiscalSignSkippedOffline, OutageReason: "offline"}, "offline"},
		{"breaker skip", fiscalSignResult{Outcome: fiscalSignSkippedOffline, OutageReason: "breaker"}, "breaker"},
		{"switch skip", fiscalSignResult{Outcome: fiscalSignSkippedOffline, OutageReason: "switch"}, "switch"},
		{"cannot sign", fiscalSignResult{Outcome: fiscalSignCannotSign}, ""},
		{"approved", fiscalSignResult{Outcome: fiscalSignApproved}, ""},
	}
	for _, c := range cases {
		if got := signingOutageReasonFor(c.res); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDeclareUnsigned_OpensOutageAtFailedAt(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	repo := data.NewPOSRepo(dp.Db)
	ctx := context.Background()
	res := fiscalSignResult{Outcome: fiscalSignSkippedOffline, Reason: "till offline", OutageReason: "offline"}
	declareUnsignedFiscalSale(ctx, repo, "sale-a", "", res)
	o, _ := repo.ListSigningOutages(ctx, 5)
	if len(o) != 1 || o[0].EndedAt != "" || o[0].Reason != "offline" {
		t.Fatalf("outage = %+v", o)
	}
	var raw string
	if err := dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE entity_id = 'sale-a' AND action = 'unsigned_fiscal_signing'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	_ = json.Unmarshal([]byte(raw), &p)
	if p["failed_at"] != o[0].StartedAt {
		t.Fatalf("started_at %q != failed_at %v", o[0].StartedAt, p["failed_at"])
	}
	declareUnsignedFiscalSale(ctx, repo, "sale-b", "", res)
	o, _ = repo.ListSigningOutages(ctx, 5)
	if len(o) != 1 || o[0].UnsignedCount != 2 {
		t.Fatalf("second sale: %+v", o)
	}
}

func TestDeclareUnsigned_CannotSignOpensNoOutage(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	repo := data.NewPOSRepo(dp.Db)
	declareUnsignedFiscalSale(context.Background(), repo, "sale-c", "", fiscalSignResult{Outcome: fiscalSignCannotSign, Reason: "x"})
	if o, _ := repo.ListSigningOutages(context.Background(), 5); len(o) != 0 {
		t.Fatalf("cannot-sign opened an outage: %+v", o)
	}
}

func TestDeclareUnsigned_OutageWriteFailureStillJournals(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	if _, err := dp.Db.Exec(`DROP TABLE fiscal_signing_outages`); err != nil {
		t.Fatal(err)
	}
	declareUnsignedFiscalSale(context.Background(), data.NewPOSRepo(dp.Db), "sale-d", "",
		fiscalSignResult{Outcome: fiscalSignFailedBackend, Reason: "x"})
	if n := countAuditRowsFor(t, dp, "sale-d", "unsigned_fiscal_signing"); n != 1 {
		t.Fatalf("journal rows = %d, want 1", n)
	}
}

func TestApprovedSignatureClosesOutage(t *testing.T) {
	var asks int
	mux, dp := breakerTestSetup(t, func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		asks++
		if asks == 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return json.RawMessage(`{"status":"approved"}`), nil
	})
	repo := data.NewPOSRepo(dp.Db)
	ctx := context.Background()
	tenderOne(t, mux, dp)
	o, _ := repo.ListSigningOutages(ctx, 5)
	if len(o) != 1 || o[0].EndedAt != "" || o[0].Reason != "signer_unreachable" {
		t.Fatalf("after one failure: %+v", o)
	}
	tenderOne(t, mux, dp)
	o, _ = repo.ListSigningOutages(ctx, 5)
	if len(o) != 1 || o[0].EndedAt == "" || o[0].UnsignedCount != 1 {
		t.Fatalf("after the approved sale: %+v", o)
	}
}

func TestApprovedSignatureDoesNotCloseWhileSwitchOff(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	repo := data.NewPOSRepo(dp.Db)
	ctx := context.Background()
	_, _, _ = repo.OpenSigningOutage(ctx, "switch", time.Now().Add(-time.Hour))
	_ = dp.Settings.Set(ctx, fiscalSigningSwitchKey, fiscalSigningSwitchOff) // settings-write:allow test
	closeSigningOutageOnApproval(ctx, dp)
	if o, _ := repo.ListSigningOutages(ctx, 5); len(o) != 1 || o[0].EndedAt != "" {
		t.Fatalf("outage closed while the switch is off: %+v", o)
	}
	_ = dp.Settings.Set(ctx, fiscalSigningSwitchKey, "") // settings-write:allow test
	closeSigningOutageOnApproval(ctx, dp)
	if o, _ := repo.ListSigningOutages(ctx, 5); len(o) != 1 || o[0].EndedAt == "" {
		t.Fatalf("outage stayed open with signing on: %+v", o)
	}
}

func TestBreakerTripKeepsOneOutageFromFirstFailure(t *testing.T) {
	mux, dp := breakerTestSetup(t, func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	repo := data.NewPOSRepo(dp.Db)
	before := time.Now().UTC().Add(-time.Second)
	for i := 0; i < fiscalBreakerThreshold; i++ {
		tenderOne(t, mux, dp)
	}
	o, _ := repo.ListSigningOutages(context.Background(), 5)
	if len(o) != 1 || o[0].Reason != "signer_unreachable" || o[0].EndedAt != "" || o[0].UnsignedCount != fiscalBreakerThreshold {
		t.Fatalf("outages = %+v", o)
	}
	started, _ := time.Parse(time.RFC3339, o[0].StartedAt)
	if started.Before(before) {
		t.Fatalf("started_at %v is not from this run", started)
	}
}

func TestUnsignedPage_OutageDurationAndReasonLabels(t *testing.T) {
	e := newUSEnv(t, false)
	repo := data.NewPOSRepo(e.dp.Db)
	ctx := context.Background()
	now := time.Now().UTC()
	t0 := now.Add(-3 * time.Hour)
	_, _, _ = repo.OpenSigningOutage(ctx, "offline", t0)
	_, _ = repo.CloseSigningOutages(ctx, t0.Add(65*time.Minute))
	_, _, _ = repo.OpenSigningOutage(ctx, "legacy_x_code", now.Add(-time.Hour))
	body := e.as(t, usManager, "GET", "/ui/fiscal/unsigned-sales", nil).Body.String()
	for _, want := range []string{"1 h 5 min", "Ongoing", "The till was offline", "Other cause", "Duration"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "legacy_x_code") {
		t.Error("raw reason code leaked to the page")
	}
}

func TestCloseOnApproval_IgnoresACancelledRequest(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	repo := data.NewPOSRepo(dp.Db)
	_, _, _ = repo.OpenSigningOutage(context.Background(), "offline", time.Now().Add(-time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	closeSigningOutageOnApproval(ctx, dp)
	if o, _ := repo.ListSigningOutages(context.Background(), 5); len(o) != 1 || o[0].EndedAt == "" {
		t.Fatalf("a hung-up client kept the outage open: %+v", o)
	}
}
