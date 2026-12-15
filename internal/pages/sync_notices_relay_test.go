package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/clock"
	"github.com/universaltill/universal-till/internal/cloudnotice"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7579: the main till's GET /api/sync/notices and the satellite's
// pull step.

func relayRow(id string, rev int, sev string) data.CloudNotice {
	now := time.Now().UTC()
	return data.CloudNotice{
		ID: id, Rev: rev, SenderKind: "platform", SenderName: "Universal Till", Severity: sev, Lang: "en-gb",
		Title: "Title " + id, Body: "Body " + id,
		LinkJSON: `{"kind":"route","target":"/help","label":"Help"}`,
		StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(48 * time.Hour), CreatedAt: now.Add(-time.Hour),
	}
}

func mirrorOnMain(t *testing.T, d *common.Deps, rows ...data.CloudNotice) {
	t.Helper()
	if err := data.NewNotificationRepo(d.Db).Mirror(t.Context(), rows, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
}

func setRoleOnMain(t *testing.T, p *pullTestPrimary, role string) {
	t.Helper()
	if _, ok, err := data.NewTillsRepo(p.dp.Db).SetRole(t.Context(), p.tillID, role); err != nil || !ok {
		t.Fatalf("set role: ok=%v err=%v", ok, err)
	}
}

// newSatellite is a replica pointed at the primary with notices.enabled on.
func newSatellite(t *testing.T, p *pullTestPrimary, on bool) *common.Deps {
	t.Helper()
	sat := newPullTestReplica(t, p.server.URL)
	if on {
		if err := sat.Settings.Set(t.Context(), cloudnotice.SettingEnabled, "1"); err != nil {
			t.Fatal(err)
		}
	}
	return sat
}

func relayGet(t *testing.T, base, bearer, query string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+"/api/sync/notices"+query, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp.StatusCode, b.String()
}

func tickOnce(t *testing.T, d *common.Deps) {
	t.Helper()
	syncPullTick(t.Context(), d, &http.Client{Timeout: 5 * time.Second}, func(context.Context) {})
}

func heldIDs(t *testing.T, d *common.Deps) string {
	t.Helper()
	got, err := data.NewNotificationRepo(d.Db).CloudList(t.Context(), time.Now().UTC(), data.NoticeAll)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(got))
	for i, n := range got {
		ids[i] = n.ID
	}
	return strings.Join(sortedStrings(ids), ",")
}

func sortedStrings(in []string) []string {
	out := append([]string(nil), in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestSyncNotices_Auth(t *testing.T) {
	p := newPullTestPrimary(t)
	mirrorOnMain(t, p.dp, relayRow("a", 1, "info"))

	if code, _ := relayGet(t, p.server.URL, "", ""); code != http.StatusUnauthorized {
		t.Fatalf("no bearer = %d, want 401", code)
	}
	if code, _ := relayGet(t, p.server.URL, "wrong", ""); code != http.StatusUnauthorized {
		t.Fatalf("bad bearer = %d, want 401", code)
	}
	if code, body := relayGet(t, p.server.URL, "token-abc", ""); code != http.StatusForbidden || !strings.Contains(body, "not_satellite") {
		t.Fatalf("additional = %d %s, want 403 not_satellite", code, body)
	}
	setRoleOnMain(t, p, data.TillRoleSatellite)
	code, body := relayGet(t, p.server.URL, "token-abc", "")
	if code != http.StatusOK {
		t.Fatalf("satellite = %d %s", code, body)
	}
	var out struct {
		Data  map[string]any `json:"data"`
		Error any            `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.Error != nil || out.Data["version"] == "" {
		t.Fatalf("envelope = %s (%v)", body, err)
	}
	// A till that is itself a replica serves no relay set.
	if err := p.dp.Settings.Set(t.Context(), "sync.primary_url", "http://other.lan:8080"); err != nil {
		t.Fatal(err)
	}
	if code, body := relayGet(t, p.server.URL, "token-abc", ""); code != http.StatusConflict || !strings.Contains(body, "not_main") {
		t.Fatalf("replica main = %d %s, want 409 not_main", code, body)
	}
}

func TestSyncNotices_ContentOnly(t *testing.T) {
	p := newPullTestPrimary(t)
	ctx := t.Context()
	setRoleOnMain(t, p, data.TillRoleSatellite)
	mirrorOnMain(t, p.dp, relayRow("a", 1, "important"))
	repo := data.NewNotificationRepo(p.dp.Db)
	now := time.Now().UTC()
	_ = repo.MarkRead(ctx, "a", now)
	_ = repo.Dismiss(ctx, "a", now)
	_ = repo.MarkToasted(ctx, "a", now)
	if _, err := p.dp.Db.ExecContext(ctx, `UPDATE notifications SET acked_at = ?, reported_at = ? WHERE id = 'a'`, "2026-01-01T00:00:00.000000Z", "2026-01-01T00:00:00.000000Z"); err != nil {
		t.Fatal(err)
	}
	// A local-source row on the main must not appear.
	localID, _, err := repo.Upsert(ctx, notify.Record{Kind: "update_available", Key: "k", Source: notify.SourceUpdate,
		Severity: notify.SevInfo, ParamsJSON: "{}", Permission: "settings.manage", ExpiresAt: now.Add(24 * time.Hour)},
		notify.DefaultLimits(), now)
	if err != nil {
		t.Fatal(err)
	}
	code, body := relayGet(t, p.server.URL, "token-abc", "")
	if code != http.StatusOK {
		t.Fatalf("code %d %s", code, body)
	}
	for _, bad := range []string{"read_at", "dismissed_at", "acked_at", "toasted_at", "reported_at", localID} {
		if strings.Contains(body, bad) {
			t.Fatalf("relay answer leaks %q: %s", bad, body)
		}
	}
	if !strings.Contains(body, `"id":"a"`) {
		t.Fatalf("relay answer lacks the cloud row: %s", body)
	}
}

func TestSyncPullTick_RelaysMainNotices(t *testing.T) {
	p := newPullTestPrimary(t)
	setRoleOnMain(t, p, data.TillRoleSatellite)
	mirrorOnMain(t, p.dp, relayRow("a", 1, "info"), relayRow("b", 2, "important"), relayRow("c", 1, "critical"))
	sat := newSatellite(t, p, true)

	tickOnce(t, sat)

	if got := heldIDs(t, sat); got != "a,b,c" {
		t.Fatalf("satellite holds %q, want a,b,c", got)
	}
	n, ok, _ := data.NewNotificationRepo(sat.Db).CloudGet(t.Context(), "b")
	if !ok || n.Rev != 2 || n.Title != "Title b" || n.Body != "Body b" || n.Severity != "important" || !strings.Contains(n.LinkJSON, "/help") {
		t.Fatalf("row b = %+v", n)
	}
}

func TestSyncPullTick_RelayRemovesAndRevResets(t *testing.T) {
	p := newPullTestPrimary(t)
	ctx := t.Context()
	setRoleOnMain(t, p, data.TillRoleSatellite)
	mirrorOnMain(t, p.dp, relayRow("gone", 1, "info"), relayRow("exp", 1, "info"), relayRow("bump", 1, "info"), relayRow("same", 1, "info"))
	sat := newSatellite(t, p, true)
	tickOnce(t, sat)
	repo := data.NewNotificationRepo(sat.Db)
	now := time.Now().UTC()
	for _, id := range []string{"bump", "same"} {
		if err := repo.MarkRead(ctx, id, now); err != nil {
			t.Fatal(err)
		}
	}

	mirrorOnMain(t, p.dp, relayRow("exp", 1, "info"), relayRow("bump", 2, "info"), relayRow("same", 1, "info"))
	if _, err := p.dp.Db.ExecContext(ctx, `UPDATE notifications SET expires_at = ? WHERE id = 'exp'`, "2020-01-01T00:00:00.000000Z"); err != nil {
		t.Fatal(err)
	}
	tickOnce(t, sat)

	if got := heldIDs(t, sat); got != "bump,same" {
		t.Fatalf("held %q, want bump,same", got)
	}
	bump, _, _ := repo.CloudGet(ctx, "bump")
	same, _, _ := repo.CloudGet(ctx, "same")
	if bump.ReadAt != nil || bump.Rev != 2 {
		t.Fatalf("a rev bump must reset the marks: %+v", bump)
	}
	if same.ReadAt == nil {
		t.Fatal("an unchanged row keeps its read mark")
	}
}

func TestSyncPullTick_RelayMarksStayPerTill(t *testing.T) {
	p := newPullTestPrimary(t)
	ctx := t.Context()
	setRoleOnMain(t, p, data.TillRoleSatellite)
	mirrorOnMain(t, p.dp, relayRow("a", 1, "info"), relayRow("b", 1, "info"))
	sat := newSatellite(t, p, true)
	tickOnce(t, sat)

	srepo, mrepo := data.NewNotificationRepo(sat.Db), data.NewNotificationRepo(p.dp.Db)
	now := time.Now().UTC()
	_ = srepo.MarkRead(ctx, "a", now)
	_ = srepo.Dismiss(ctx, "b", now)
	if a, _, _ := mrepo.CloudGet(ctx, "a"); a.ReadAt != nil {
		t.Fatal("main's read mark moved when the satellite read")
	}
	if b, _, _ := mrepo.CloudGet(ctx, "b"); b.DismissedAt != nil {
		t.Fatal("main's dismiss mark moved when the satellite dismissed")
	}
	tickOnce(t, sat) // unchanged answer
	if a, _, _ := srepo.CloudGet(ctx, "a"); a.ReadAt == nil {
		t.Fatal("an unchanged tick must keep the satellite's marks")
	}
	// The reverse: the main reads, the satellite does not see it.
	_ = mrepo.MarkRead(ctx, "b", now)
	tickOnce(t, sat)
	if b, _, _ := srepo.CloudGet(ctx, "b"); b.ReadAt != nil {
		t.Fatal("main's read mark reached the satellite")
	}
}

func TestSyncPullNotices_OversizeBodyKeepsPrevious(t *testing.T) {
	p := newPullTestPrimary(t)
	setRoleOnMain(t, p, data.TillRoleSatellite)
	mirrorOnMain(t, p.dp, relayRow("a", 1, "info"))
	sat := newSatellite(t, p, true)
	tickOnce(t, sat)
	p.notices = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"data":{"version":"n1:evil","unchanged":false,"items":[{"id":"x","pad":"%s"}]},"error":null}`, strings.Repeat("z", 300<<10))
	}
	tickOnce(t, sat)
	if got := heldIDs(t, sat); got != "a" {
		t.Fatalf("held %q, want the previous set (a)", got)
	}
}

func TestSyncPullTick_MainUnreachableKeepsRowsPurgesExpired(t *testing.T) {
	p := newPullTestPrimary(t)
	ctx := t.Context()
	setRoleOnMain(t, p, data.TillRoleSatellite)
	mirrorOnMain(t, p.dp, relayRow("keep", 1, "info"), relayRow("soon", 1, "info"))
	sat := newSatellite(t, p, true)
	tickOnce(t, sat)
	if got := heldIDs(t, sat); got != "keep,soon" {
		t.Fatalf("setup: %q", got)
	}
	p.server.Close()
	if _, err := sat.Db.ExecContext(ctx, `UPDATE notifications SET expires_at = ? WHERE id = 'soon'`, "2020-01-01T00:00:00.000000Z"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := 0; i < 3; i++ {
		tickOnce(t, sat)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("unreachable main stalled the pull: %v", time.Since(start))
	}
	if got := heldIDs(t, sat); got != "keep" {
		t.Fatalf("held %q, want keep (expired row purged locally, the rest kept)", got)
	}
}

func TestSyncPullNotices_FlagOffNoRequest(t *testing.T) {
	p := newPullTestPrimary(t)
	setRoleOnMain(t, p, data.TillRoleSatellite)
	mirrorOnMain(t, p.dp, relayRow("a", 1, "info"))
	sat := newSatellite(t, p, false)
	tickOnce(t, sat)
	if p.hitPath("/api/sync/notices") {
		t.Fatal("flag off: the satellite must make no relay request")
	}
	if got := heldIDs(t, sat); got != "" {
		t.Fatalf("flag off stores nothing: %q", got)
	}

	// An additional till with the flag on keeps its own pull: no relay request.
	p2 := newPullTestPrimary(t)
	mirrorOnMain(t, p2.dp, relayRow("a", 1, "info"))
	add := newSatellite(t, p2, true)
	tickOnce(t, add)
	if p2.hitPath("/api/sync/notices") {
		t.Fatal("an additional till must not relay")
	}
}

func TestSyncPullNotices_RoleBackToSatelliteFullSet(t *testing.T) {
	p := newPullTestPrimary(t)
	setRoleOnMain(t, p, data.TillRoleSatellite)
	mirrorOnMain(t, p.dp, relayRow("a", 1, "info"), relayRow("b", 1, "info"))
	sat := newSatellite(t, p, true)
	// The held rows are identical to the main's but never came from a relay
	// (notices.relayed unset): the satellite still asks for the full set.
	mirrorOnMain(t, sat, relayRow("a", 1, "info"), relayRow("b", 1, "info"))
	tickOnce(t, sat)
	if len(p.noticeQueries) != 1 || p.noticeQueries[0] != "have=" {
		t.Fatalf("queries = %v, want one with an empty have", p.noticeQueries)
	}
	if got := heldIDs(t, sat); got != "a,b" {
		t.Fatalf("held %q, want the full set", got)
	}
}

// H2: notices turned off and on again on a satellite must bring the set back.
func TestSyncPullNotices_OffThenOnRestoresSet(t *testing.T) {
	p := newPullTestPrimary(t)
	ctx := t.Context()
	setRoleOnMain(t, p, data.TillRoleSatellite)
	mirrorOnMain(t, p.dp, relayRow("a", 1, "info"), relayRow("b", 1, "info"))
	sat := newSatellite(t, p, true)
	tickOnce(t, sat)
	if got := heldIDs(t, sat); got != "a,b" {
		t.Fatalf("setup: %q", got)
	}
	// What the notices page does when a manager turns the feature off.
	if err := data.NewNotificationRepo(sat.Db).ResetCloud(ctx); err != nil {
		t.Fatal(err)
	}
	if err := sat.Settings.SetMany(ctx, map[string]string{cloudnotice.SettingRev: "", cloudnotice.SettingLang: ""}); err != nil {
		t.Fatal(err)
	}
	tickOnce(t, sat)
	if got := heldIDs(t, sat); got != "a,b" {
		t.Fatalf("after off and on the satellite holds %q, want a,b", got)
	}
}

// M1: a language change on the main reaches the satellite under the same id and rev.
func TestSyncPullNotices_LangChangeDelivers(t *testing.T) {
	p := newPullTestPrimary(t)
	setRoleOnMain(t, p, data.TillRoleSatellite)
	mirrorOnMain(t, p.dp, relayRow("a", 1, "info"))
	sat := newSatellite(t, p, true)
	tickOnce(t, sat)
	de := relayRow("a", 1, "info")
	de.Lang, de.Title, de.Body = "de", "Titel a", "Text a"
	mirrorOnMain(t, p.dp, de)
	tickOnce(t, sat)
	n, ok, _ := data.NewNotificationRepo(sat.Db).CloudGet(t.Context(), "a")
	if !ok || n.Title != "Titel a" || n.Lang != "de" {
		t.Fatalf("row a = %+v, want the German text", n)
	}
}

// M2: a 200 answer without a version never empties the held set.
func TestSyncPullNotices_NoVersionAnswerIgnored(t *testing.T) {
	for _, body := range []string{`{"data":null,"error":null}`, `{"data":{},"error":null}`, `{"data":{"version":"","items":[]},"error":null}`} {
		p := newPullTestPrimary(t)
		setRoleOnMain(t, p, data.TillRoleSatellite)
		mirrorOnMain(t, p.dp, relayRow("a", 1, "info"))
		sat := newSatellite(t, p, true)
		tickOnce(t, sat)
		p.notices = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, body)
		}
		tickOnce(t, sat)
		if got := heldIDs(t, sat); got != "a" {
			t.Fatalf("answer %s: held %q, want a", body, got)
		}
	}
}

// L1: a persistent 403 logs one Warn, not one per tick.
func TestSyncPullNotices_RefusalWarnsOnce(t *testing.T) {
	logging.ResolveProblems("notice-relay-refused")
	var buf lockedBuf
	t.Cleanup(logging.CaptureForTest(&buf))
	p := newPullTestPrimary(t)
	setRoleOnMain(t, p, data.TillRoleSatellite)
	mirrorOnMain(t, p.dp, relayRow("a", 1, "info"))
	sat := newSatellite(t, p, true)
	tickOnce(t, sat) // learns its role
	p.notices = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }
	for i := 0; i < 4; i++ {
		tickOnce(t, sat)
	}
	if n := strings.Count(buf.String(), "[WARN] notice relay"); n != 1 {
		t.Fatalf("%d notice relay warnings, want 1:\n%s", n, buf.String())
	}
}

// L2: expired relayed rows go even while the notice feature is off.
func TestSyncPullNotices_PurgeWhileFeatureOff(t *testing.T) {
	p := newPullTestPrimary(t)
	ctx := t.Context()
	setRoleOnMain(t, p, data.TillRoleSatellite)
	mirrorOnMain(t, p.dp, relayRow("a", 1, "info"))
	sat := newSatellite(t, p, true)
	tickOnce(t, sat)
	if _, err := sat.Db.ExecContext(ctx, `UPDATE notifications SET expires_at = ? WHERE id = 'a'`, "2020-01-01T00:00:00.000000Z"); err != nil {
		t.Fatal(err)
	}
	if err := sat.Settings.Set(ctx, cloudnotice.SettingEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	tickOnce(t, sat)
	var n int
	if err := sat.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notifications WHERE id = 'a'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired relayed row kept with the feature off: n=%d err=%v", n, err)
	}
}

// R6: relayed rows are shown through the unchanged per-till gates.
func TestSatelliteRelayedRowsRespectViewGate(t *testing.T) {
	r := newNoticesRig(t, true)
	r.now = time.Now().UTC()
	ctx := t.Context()
	raw, _ := json.Marshal(map[string]any{
		"id": "relayed-1", "rev": 1,
		"sender":    map[string]any{"kind": "platform", "name": "Universal Till"},
		"severity":  "important",
		"texts":     map[string]any{"en-gb": map[string]any{"title": "Relayed title", "body": "Relayed body"}},
		"starts_at": r.now.Add(-time.Hour), "expires_at": r.now.Add(48 * time.Hour), "created_at": r.now.Add(-time.Hour),
	})
	if err := cloudsync.ApplyNoticeRelay(ctx, r.db, []json.RawMessage{raw}, clock.Now()); err != nil {
		t.Fatal(err)
	}
	if rec := r.do("GET", "/notices/bell", nCash, nil); strings.TrimSpace(rec.Body.String()) != "" {
		t.Errorf("cashier must get no bell for relayed rows: %q", rec.Body.String())
	}
	if rec := r.do("POST", "/notices/relayed-1/read", nCash, nil); rec.Code != 403 {
		t.Errorf("cashier write = %d, want 403", rec.Code)
	}
	if rec := r.do("GET", "/notices", nMgr, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Relayed title") {
		t.Errorf("manager must see the relayed row: %d %s", rec.Code, rec.Body.String())
	}
	withChannel(t, buildinfo.ChannelPlay)
	if rec := r.do("GET", "/notices", nMgr, nil); strings.Contains(rec.Body.String(), "Relayed title") {
		t.Error("a store channel must not show relayed rows")
	}
}
