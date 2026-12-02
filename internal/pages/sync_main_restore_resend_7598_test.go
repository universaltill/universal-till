package pages

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/logging"
)

// ut-docs#7598, ADR-0239: an additional till re-sends what it pushed after
// the main till's backup once the main till advertises a new journal epoch.

func resendFlagOn(t *testing.T, shop *mirrorShop) {
	t.Helper()
	shop.withPing()
	if err := shop.main.d.Settings.Set(t.Context(), data.JournalEpochEnabledKey, "1"); err != nil {
		t.Fatal(err)
	}
	logging.ResolveProblems(MainRestoredResendingProblemKey)
}

// withPing mounts the main till's sync API (the ping) on its mux, once.
func (s *mirrorShop) withPing() {
	if !s.pingMounted {
		registerSyncAPI(s.main.mux, s.main.d)
		s.pingMounted = true
	}
}

// probeMain is one link probe from till to the main till, as the link
// client makes it (probe, then act on the advertised epoch).
func (s *mirrorShop) probeMain(till *mirrorTill) {
	s.t.Helper()
	posRepo := data.NewPOSRepo(till.d.Db)
	if _, err := probeMainTill(s.t.Context(), till.d, posRepo, s.client,
		fleetlink.Target{BaseURL: s.server.URL, Bearer: till.bearer}); err != nil {
		s.t.Fatalf("probe: %v", err)
	}
}

// restoreMain simulates restoring the main till from a backup taken before
// the given sales: they vanish from M, the epoch keys are dropped, and the
// boot jump runs.
func (s *mirrorShop) restoreMain(lost ...string) time.Time {
	s.t.Helper()
	mdb := s.main.d.Db
	for _, id := range lost {
		for _, q := range []string{
			`DELETE FROM stock_movements WHERE sale_line_id IN (SELECT id FROM sale_lines WHERE sale_id = ?)`,
			`DELETE FROM payments WHERE sale_id = ?`,
			`DELETE FROM sale_lines WHERE sale_id = ?`,
			`DELETE FROM sale_discounts WHERE sale_id = ?`,
			`DELETE FROM sales WHERE id = ?`,
		} {
			if _, err := mdb.Exec(q, id); err != nil {
				s.t.Fatalf("%s: %v", q, err)
			}
		}
	}
	for _, k := range db.RestoreDropKeys {
		if _, err := mdb.Exec(`DELETE FROM settings WHERE key = ?`, k); err != nil {
			s.t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := data.NewPOSRepo(mdb).JumpNumbersAfterRestore(s.t.Context(), now, "tok"); err != nil {
		s.t.Fatal(err)
	}
	return now
}

func TestMainRestoreReplicaResendsSalesAfterBackup_7598(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	shop := newMirrorShop(t, "A")
	resendFlagOn(t, shop)
	a := shop.tills["A"]
	mdb, adb := shop.main.d.Db, a.d.Db

	s0 := shop.sell(a, 100)
	shop.push(a)
	shop.probeMain(a)
	if v, _, _ := a.d.Settings.Get(t.Context(), data.SeenJournalEpochKey); v == "" {
		t.Fatal("the replica did not store the main till's epoch")
	}
	// Backup point; then three more sales A pushes before M is restored.
	var lost []string
	for range 3 {
		lost = append(lost, shop.sell(a, 100))
	}
	shop.push(a)
	for _, id := range lost {
		if n := harnessCount(t, adb, `SELECT COUNT(*) FROM sales_pushed WHERE sale_id = ?`, id); n != 1 {
			t.Fatalf("sale %s not marked pushed before the restore", id)
		}
	}
	zBefore := harnessCount(t, mdb, `SELECT COUNT(*) FROM report_archive`)
	restoredAt := shop.restoreMain(lost...)
	if n := harnessCount(t, mdb, `SELECT COUNT(*) FROM sales WHERE id IN (?, ?, ?)`, lost[0], lost[1], lost[2]); n != 0 {
		t.Fatalf("restore simulation left %d lost sales on M", n)
	}

	shop.probeMain(a)
	if !logging.HasOpenProblem(MainRestoredResendingProblemKey) {
		t.Fatal("no re-send Problem raised")
	}
	shop.push(a)

	if n := harnessCount(t, mdb, `SELECT COUNT(*) FROM sales WHERE id IN (?, ?, ?)`, lost[0], lost[1], lost[2]); n != 3 {
		t.Fatalf("M holds %d of the 3 re-sent sales", n)
	}
	if n := harnessCount(t, mdb, `SELECT COUNT(*) FROM sales WHERE id = ?`, s0); n != 1 {
		t.Fatalf("S0 exists %d times on M, want once", n)
	}
	// AC9: the late sales land in the next Z (completed_at is not before the restore).
	for _, id := range lost {
		var completed string
		if err := mdb.QueryRow(`SELECT completed_at FROM sales WHERE id = ?`, id).Scan(&completed); err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse(time.RFC3339, completed)
		if err != nil || at.Before(restoredAt) {
			t.Errorf("re-sent sale %s completed_at %q, want >= restore time %s (%v)", id, completed, restoredAt.Format(time.RFC3339), err)
		}
	}
	if n := harnessCount(t, mdb, `SELECT COUNT(*) FROM report_archive`); n != zBefore {
		t.Fatalf("archived Z count changed %d -> %d", zBefore, n)
	}
	// AC11: the Problem clears once nothing is queued.
	shop.push(a)
	if logging.HasOpenProblem(MainRestoredResendingProblemKey) {
		t.Fatal("the Problem is still open after everything was sent")
	}
}

func TestSameEpochDoesNotRequeue_7598(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	shop := newMirrorShop(t, "A")
	resendFlagOn(t, shop)
	a := shop.tills["A"]
	shop.sell(a, 100)
	shop.push(a)
	shop.probeMain(a)
	before := harnessCount(t, a.d.Db, `SELECT COUNT(*) FROM sales_pushed`)
	shop.probeMain(a)
	shop.push(a)
	if n := harnessCount(t, a.d.Db, `SELECT COUNT(*) FROM sales_pushed`); n != before {
		t.Fatalf("markers %d -> %d", before, n)
	}
	if logging.HasOpenProblem(MainRestoredResendingProblemKey) {
		t.Fatal("a Problem was raised without a restore")
	}

	// After a restore the epoch carries a cut: acted on once, then the same
	// epoch on later contacts deletes nothing (no endless re-send).
	shop.restoreMain()
	shop.probeMain(a)
	shop.push(a)
	shop.push(a)
	if logging.HasOpenProblem(MainRestoredResendingProblemKey) {
		t.Fatal("the re-send Problem stayed open after the queue drained")
	}
	before = harnessCount(t, a.d.Db, `SELECT COUNT(*) FROM sales_pushed`)
	shop.probeMain(a)
	if n := harnessCount(t, a.d.Db, `SELECT COUNT(*) FROM sales_pushed`); n != before {
		t.Fatalf("the same epoch with a cut re-queued again: markers %d -> %d", before, n)
	}
	if logging.HasOpenProblem(MainRestoredResendingProblemKey) {
		t.Fatal("the same epoch raised the re-send Problem again")
	}
}

func TestOlderMainWithoutEpochDoesNothing_7598(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	shop := newMirrorShop(t, "A")
	a := shop.tills["A"]
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"till_id":"x","link":1,"version":"1.0.0"},"error":null}`)
	}))
	t.Cleanup(srv.Close)
	shop.sell(a, 100)
	shop.push(a)
	before := harnessCount(t, a.d.Db, `SELECT COUNT(*) FROM sales_pushed`)
	if _, err := probeMainTill(t.Context(), a.d, data.NewPOSRepo(a.d.Db), srv.Client(),
		fleetlink.Target{BaseURL: srv.URL, Bearer: a.bearer}); err != nil {
		t.Fatal(err)
	}
	if n := harnessCount(t, a.d.Db, `SELECT COUNT(*) FROM sales_pushed`); n != before {
		t.Fatalf("markers %d -> %d", before, n)
	}
	if v, found, _ := a.d.Settings.Get(t.Context(), data.SeenJournalEpochKey); found || v != "" {
		t.Fatalf("seen epoch %q written for a main till that advertises none", v)
	}
}

func TestFlagOffAdvertisesNoEpoch_7598(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	shop := newMirrorShop(t, "A")
	shop.withPing()
	a := shop.tills["A"]
	pingData := func() map[string]any {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, shop.server.URL+"/api/sync/ping", nil)
		req.Header.Set("Authorization", "Bearer "+a.bearer)
		return decodeData(t, shop.client, req)
	}
	salesData := func() map[string]any {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, shop.server.URL+"/api/sync/sales", strings.NewReader("[]"))
		req.Header.Set("Authorization", "Bearer "+a.bearer)
		req.Header.Set("Content-Type", "application/json")
		return decodeData(t, shop.client, req)
	}
	for _, v := range []string{"", "0"} {
		if v != "" {
			_ = shop.main.d.Settings.Set(t.Context(), data.JournalEpochEnabledKey, v)
		}
		for name, m := range map[string]map[string]any{"ping": pingData(), "sales": salesData()} {
			if _, ok := m["journal_epoch"]; ok {
				t.Errorf("flag %q: %s advertises journal_epoch", v, name)
			}
			if _, ok := m["journal_epoch_cut"]; ok {
				t.Errorf("flag %q: %s advertises journal_epoch_cut", v, name)
			}
		}
	}
	// Flag off, the sales 200 is byte for byte what a 1.14.0 main till sent.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, shop.server.URL+"/api/sync/sales", strings.NewReader("[]"))
	req.Header.Set("Authorization", "Bearer "+a.bearer)
	req.Header.Set("Content-Type", "application/json")
	resp, err := shop.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if want := `{"data":{"applied":0,"quarantined":0,"skipped":0},"error":null}` + "\n"; string(raw) != want {
		t.Errorf("flag off: sales 200 body = %q, want %q", raw, want)
	}
	_ = shop.main.d.Settings.Set(t.Context(), data.JournalEpochEnabledKey, "1")
	for name, m := range map[string]map[string]any{"ping": pingData(), "sales": salesData()} {
		if e, _ := m["journal_epoch"].(string); e == "" {
			t.Errorf("flag on: %s lacks journal_epoch", name)
		}
		if _, ok := m["journal_epoch_cut"]; ok {
			t.Errorf("flag on, never restored: %s carries a cut", name)
		}
	}
}

func decodeData(t *testing.T, c *http.Client, req *http.Request) map[string]any {
	t.Helper()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: %s", req.Method, req.URL.Path, resp.Status)
	}
	var out struct {
		Data map[string]any `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Data
}

func TestSalesResponseEpochTriggersRequeue_7598(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	shop := newMirrorShop(t, "A")
	resendFlagOn(t, shop)
	a := shop.tills["A"]
	shop.sell(a, 100)
	shop.push(a)
	shop.probeMain(a) // learns E0
	var lost []string
	for range 2 {
		lost = append(lost, shop.sell(a, 100))
	}
	shop.push(a)
	shop.restoreMain(lost...)
	// No probe after the restore: only the sales 200 carries the new epoch.
	shop.sell(a, 100)
	shop.push(a)
	if n := harnessCount(t, shop.main.d.Db, `SELECT COUNT(*) FROM sales WHERE id IN (?, ?)`, lost[0], lost[1]); n != 0 {
		t.Fatalf("lost sales came back in the same push (%d); the re-queue is for the next one", n)
	}
	if !logging.HasOpenProblem(MainRestoredResendingProblemKey) {
		t.Fatal("the sales response did not trigger the re-queue")
	}
	shop.push(a)
	if n := harnessCount(t, shop.main.d.Db, `SELECT COUNT(*) FROM sales WHERE id IN (?, ?)`, lost[0], lost[1]); n != 2 {
		t.Fatalf("M holds %d of 2 re-sent sales", n)
	}
}

func TestFirstSightingRequeuesOnlyRecentCut_7598(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	rfc := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	cases := []struct {
		name               string
		seen, epoch, cut   string
		wantAct, wantSince bool
		wantSinceAt        time.Time
	}{
		{"same epoch", "E", "E", rfc(-72 * time.Hour), false, false, time.Time{}},
		{"3 day cut, first sighting", "", "E", rfc(-72 * time.Hour), true, true, now.Add(-72*time.Hour - 24*time.Hour)},
		{"20 day cut, first sighting", "", "E", rfc(-20 * 24 * time.Hour), true, false, time.Time{}},
		{"empty cut", "", "E", "", true, false, time.Time{}},
		{"rotation with cut after a seen epoch", "D", "E", rfc(-20 * 24 * time.Hour), true, true, now.Add(-20*24*time.Hour - 24*time.Hour)},
	}
	for _, c := range cases {
		since, act := journalEpochRequeueSince(c.seen, c.epoch, c.cut, now)
		if act != c.wantAct || (since != nil) != c.wantSince {
			t.Errorf("%s: act=%v since=%v", c.name, act, since)
			continue
		}
		if since != nil && !since.Equal(c.wantSinceAt) {
			t.Errorf("%s: since %s, want %s", c.name, since, c.wantSinceAt)
		}
	}

	// Integration: a first sighting with a 3-day cut deletes the markers.
	t.Setenv("UT_AUTH", "off")
	shop := newMirrorShop(t, "A")
	a := shop.tills["A"]
	shop.sell(a, 100)
	shop.push(a)
	repo := data.NewPOSRepo(a.d.Db)
	applyMainJournalEpoch(t.Context(), a.d, repo, "E", rfc(-72*time.Hour))
	if n := harnessCount(t, a.d.Db, `SELECT COUNT(*) FROM sales_pushed`); n != 0 {
		t.Fatalf("%d markers left after a first sighting with a recent cut", n)
	}
}

func TestInvalidJournalEpochIgnored_7598(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	shop := newMirrorShop(t, "A")
	a := shop.tills["A"]
	shop.sell(a, 100)
	shop.push(a)
	logs := captureLogs(t)
	repo := data.NewPOSRepo(a.d.Db)
	before := harnessCount(t, a.d.Db, `SELECT COUNT(*) FROM sales_pushed`)
	long := strings.Repeat("e", 65)
	for _, c := range [][2]string{{long, ""}, {"a/b", ""}, {"E", "yesterday"}} {
		applyMainJournalEpoch(t.Context(), a.d, repo, c[0], c[1])
	}
	if n := harnessCount(t, a.d.Db, `SELECT COUNT(*) FROM sales_pushed`); n != before {
		t.Fatalf("markers %d -> %d", before, n)
	}
	if v, found, _ := a.d.Settings.Get(context.Background(), data.SeenJournalEpochKey); found || v != "" {
		t.Fatalf("seen epoch %q stored for invalid input", v)
	}
	if n := strings.Count(logs.String(), "[WARN]"); n != 3 {
		t.Fatalf("%d WARN lines for 3 invalid adverts, want 3:\n%s", n, logs.String())
	}
}
