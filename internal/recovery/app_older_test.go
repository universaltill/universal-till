package recovery

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/httpx"
)

func TestClassify_DatabaseNewerThanApp(t *testing.T) {
	err := fmt.Errorf("run migrations: %w", fmt.Errorf("%w (data at migration 115, this app has up to 107)", db.ErrDatabaseNewerThanApp))
	f, ok := Classify(err)
	if !ok {
		t.Fatal("must be recoverable")
	}
	if f.Kind != KindAppOlderThanData {
		t.Fatalf("Kind = %q, want %q", f.Kind, KindAppOlderThanData)
	}
	if f.RefCode == "" || f.Detail == "" {
		t.Fatalf("Detail/RefCode must still be set: %+v", f)
	}
}

func TestMessageKey_AppOlderThanData(t *testing.T) {
	if got := messageKey(KindAppOlderThanData); got != "recovery.app_older_than_data" {
		t.Fatalf("messageKey = %q", got)
	}
}

func appOlderPage(t *testing.T, kind Kind, detail string) string {
	t.Helper()
	addr := freeAddr(t)
	cfg := testConfig(t, addr)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		_, _ = Serve(ctx, cfg, Failure{Kind: kind, Detail: detail, RefCode: "AAAA-BBBB"})
	}()
	waitListening(t, addr)
	resp, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestServe_AppOlderThanDataPage(t *testing.T) {
	detail := "run migrations: " + db.ErrDatabaseNewerThanApp.Error() + " (data at migration 115, this app has up to 107)"
	page := appOlderPage(t, KindAppOlderThanData, detail)
	msg := httpx.T("en", "recovery.app_older_than_data")
	if msg == "recovery.app_older_than_data" || msg == "" {
		t.Fatalf("en text for the key is missing: %q", msg)
	}
	if !strings.Contains(page, strings.ReplaceAll(msg, "'", "&#39;")) && !strings.Contains(page, msg) {
		t.Errorf("page lacks the app-older message\n%s", page)
	}
	if strings.Contains(page, `id="retry-btn"`) {
		t.Error("Retry must be hidden for app-older-than-data (it can only fail the same way)")
	}
	if strings.Contains(strings.ToLower(page), "delete the data directory") {
		t.Error("page must never advise deleting the data directory")
	}
	if !strings.Contains(page, "AAAA-BBBB") {
		t.Error("ref code missing")
	}
}

// #8151: Retry re-runs the same code against the same data and can only fail
// the same way, so no kind offers it; the page shows a calm status chip and
// the reference code instead, and never advises deleting data.
func TestServe_NoKindOffersRetryAndEveryKindHasAChip(t *testing.T) {
	for _, k := range []Kind{KindMigration, KindDBOpen, KindDiskFull, KindAppOlderThanData, Kind("other")} {
		page := appOlderPage(t, k, "exec migration 42: syntax error")
		if strings.Contains(page, `id="retry-btn"`) || strings.Contains(page, "/api/recovery/retry") {
			t.Errorf("%s: the page still offers Retry", k)
		}
		if !strings.Contains(page, `data-testid="recovery-status"`) {
			t.Errorf("%s: no status chip", k)
		}
		chip := httpx.T("en", chipKey(k))
		if chip == chipKey(k) || chip == "" || !strings.Contains(page, chip) {
			t.Errorf("%s: chip text %q missing", k, chip)
		}
		if !strings.Contains(page, "AAAA-BBBB") {
			t.Errorf("%s: reference code missing", k)
		}
		low := strings.ToLower(page)
		for _, bad := range []string{"delete the data", "delete data", "retry"} {
			if strings.Contains(low, bad) {
				t.Errorf("%s: page says %q", k, bad)
			}
		}
	}
}

// #8151: the raw error goes to the log only, never the page; the heading says
// the till is paused rather than naming a "recovery mode".
func TestServe_PageNeverShowsRawErrorOrRecoveryModeTitle(t *testing.T) {
	detail := "exec migration 42: syntax error near \"CREATE\""
	page := appOlderPage(t, KindMigration, detail)
	if strings.Contains(page, "syntax error") || strings.Contains(page, "migration 42") {
		t.Errorf("page leaks the raw error text:\n%s", page)
	}
	if strings.Contains(page, "Recovery mode") {
		t.Error(`page still says "Recovery mode"`)
	}
	if want := httpx.T("en", "recovery.auto.title"); want == "recovery.auto.title" || !strings.Contains(page, want) {
		t.Errorf("heading %q missing", want)
	}
	if !strings.Contains(page, "AAAA-BBBB") || !strings.Contains(page, `data-testid="recovery-status"`) {
		t.Error("ref code or status chip missing")
	}
}
