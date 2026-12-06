package cloudsync

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudnotice"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// ut-docs#7579: satellites relay the main till's cloud rows; they never pull.

func rawItems(t *testing.T, items ...map[string]any) []json.RawMessage {
	t.Helper()
	var out []json.RawMessage
	for _, it := range items {
		b, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

func setSatellite(t *testing.T, s *data.SettingsRepo, role string) {
	t.Helper()
	ctx := context.Background()
	if err := s.SetMany(ctx, map[string]string{"sync.primary_url": "https://main.lan:8080", "sync.till_role": role}); err != nil {
		t.Fatal(err)
	}
}

func TestApplyNoticeRelay_HostileMain(t *testing.T) {
	d, repo, _ := noticeSetup(t, true)
	ctx := context.Background()
	var buf lockedBuf
	t.Cleanup(logging.CaptureForTest(&buf))

	var items []map[string]any
	for i := 0; i < 150; i++ {
		items = append(items, noticeItem(fmt.Sprintf("n%03d", i), 1, "info"))
	}
	items = append(items, noticeItem("crit", 1, "critical"))
	if err := ApplyNoticeRelay(ctx, d, rawItems(t, items...), tNow); err != nil {
		t.Fatal(err)
	}
	p, _ := repo.Pairs(ctx)
	if len(p) != cloudnotice.MaxItems {
		t.Fatalf("held %d, want cap %d", len(p), cloudnotice.MaxItems)
	}
	held := map[string]bool{}
	for _, x := range p {
		held[x.ID] = true
	}
	if !held["crit"] {
		t.Fatalf("critical must survive the cap: %v", held)
	}

	// Bad severity, javascript: link (stripped, row kept), expired, over-long title.
	bad := noticeItem("badsev", 1, "urgent")
	jsl := noticeItem("jslink", 1, "info")
	jsl["link"] = map[string]any{"kind": "url", "target": "javascript:alert(1)", "label": "x"}
	exp := noticeItem("expired", 1, "info")
	exp["expires_at"] = tNow.Add(-time.Hour).Format(time.RFC3339)
	long := noticeItem("longtitle", 1, "info")
	long["texts"] = map[string]any{"en-gb": map[string]any{"title": strings.Repeat("SECRETTITLE", 40), "body": "b"}}
	ok := noticeItem("ok", 1, "info")
	if err := ApplyNoticeRelay(ctx, d, rawItems(t, bad, jsl, exp, long, ok), tNow); err != nil {
		t.Fatal(err)
	}
	got, _ := repo.CloudList(ctx, tNow, data.NoticeAll)
	have := map[string]data.CloudNotice{}
	for _, n := range got {
		have[n.ID] = n
	}
	if len(have) != 2 || have["ok"].ID == "" || have["jslink"].ID == "" {
		t.Fatalf("held = %v, want only ok and jslink", have)
	}
	if have["jslink"].LinkJSON != "" {
		t.Fatalf("unsafe link kept: %q", have["jslink"].LinkJSON)
	}
	if out := buf.String(); strings.Contains(out, "SECRETTITLE") || strings.Contains(out, "Title ok") {
		t.Fatalf("log lines must not carry notice text: %s", out)
	}
	v, _, _ := data.NewSettingsRepo(d).Get(ctx, cloudnotice.SettingRelayed)
	if v != "1" {
		t.Fatalf("notices.relayed = %q, want 1", v)
	}
}

func spyBodyHasNotices(t *testing.T, c *checkinCloud) (map[string]any, string) {
	t.Helper()
	c.fakeCloud.mu.Lock()
	defer c.fakeCloud.mu.Unlock()
	if len(c.fakeCloud.syncBodies) == 0 {
		t.Fatal("no sync POST")
	}
	m, _ := c.fakeCloud.syncBodies[len(c.fakeCloud.syncBodies)-1]["notices"].(map[string]any)
	return m, strings.Join(c.queries, "|")
}

func TestCheckin_SatelliteSendsNoNotices(t *testing.T) {
	fakeClock(t)
	d, repo, s := noticeSetup(t, true)
	ctx := context.Background()
	if err := repo.Mirror(ctx, []data.CloudNotice{{ID: "a", Rev: 1, SenderKind: "platform", SenderName: "UT", Severity: "info", Lang: "en-gb",
		Title: "t", Body: "b", StartsAt: tNow.Add(-time.Hour), ExpiresAt: tNow.Add(time.Hour), CreatedAt: tNow.Add(-time.Hour)}}, tNow); err != nil {
		t.Fatal(err)
	}
	if acks, _ := repo.PendingAcks(ctx, 5); len(acks) != 1 {
		t.Fatalf("setup: want a pending ack, got %v", acks)
	}
	setSatellite(t, s, data.TillRoleSatellite)
	cloud, srv := newCheckinCloud(3)
	defer srv.Close()
	mustTick(t, srv.URL, d, Hooks{})
	if cloud.posts() == 0 {
		t.Fatal("setup: expected a POST")
	}
	m, q := spyBodyHasNotices(t, cloud)
	if m != nil {
		t.Fatalf("satellite POST carries notices: %v", m)
	}
	if strings.Contains(q, "notices") {
		t.Fatalf("satellite GET carries notices query: %q", q)
	}
	if acks, _ := repo.PendingAcks(ctx, 5); len(acks) != 1 {
		t.Fatalf("a satellite must not report acks: %v", acks)
	}
}

func TestCheckin_AdditionalStillAttaches(t *testing.T) {
	fakeClock(t)
	d, _, s := noticeSetup(t, true)
	setSatellite(t, s, data.TillRoleAdditional)
	cloud, srv := newCheckinCloud(3)
	defer srv.Close()
	mustTick(t, srv.URL, d, Hooks{})
	m, q := spyBodyHasNotices(t, cloud)
	if m == nil || !strings.Contains(q, "notices=") {
		t.Fatalf("additional till must still pull its own notices: body=%v query=%q", m, q)
	}
}

func TestAttach_AfterRelayResets(t *testing.T) {
	d, repo, s := noticeSetup(t, true)
	ctx := context.Background()
	if err := ApplyNoticeRelay(ctx, d, rawItems(t, noticeItem("a", 1, "info")), tNow); err != nil {
		t.Fatal(err)
	}
	_ = repo.MarkRead(ctx, "a", tNow)
	if err := s.SetMany(ctx, map[string]string{cloudnotice.SettingRev: "stale", cloudnotice.SettingLang: "en"}); err != nil {
		t.Fatal(err)
	}
	// No sync.primary_url: promoted / unpaired.
	c := &fakeCloud{}
	srv := httptest.NewServer(c.handler())
	defer srv.Close()
	runTick(t, srv.URL, d, "en")
	req := lastNoticesReq(t, c)
	if req == nil || req["have"] != "" || req["rev"] != "" || req["acks"] != nil {
		t.Fatalf("first own pull after a relay must be fresh and ack-free: %v", req)
	}
	if p, _ := repo.Pairs(ctx); len(p) != 0 {
		t.Fatalf("relayed rows must be dropped: %v", p)
	}
	if v, _, _ := s.Get(ctx, cloudnotice.SettingRelayed); v != "" {
		t.Fatalf("notices.relayed = %q, want cleared", v)
	}
}

// H1: a main till whose language is not en-gb relays a single-language item;
// the satellite keeps it.
func TestApplyNoticeRelay_NonEnGbMain(t *testing.T) {
	d, repo, _ := noticeSetup(t, true)
	ctx := context.Background()
	it := noticeItem("a", 1, "critical")
	it["texts"] = map[string]any{"de": map[string]any{"title": "Titel a", "body": "Text a"}}
	if err := ApplyNoticeRelay(ctx, d, rawItems(t, it), tNow); err != nil {
		t.Fatal(err)
	}
	n, ok, _ := repo.CloudGet(ctx, "a")
	if !ok || n.Lang != "de" || n.Title != "Titel a" {
		t.Fatalf("row a = %+v ok=%v, want the German row", n, ok)
	}
	// Other checks still apply: a relayed item with two texts, or a bad one, is dropped.
	bad := noticeItem("bad", 1, "urgent")
	bad["texts"] = map[string]any{"de": map[string]any{"title": "T", "body": "b"}}
	if err := ApplyNoticeRelay(ctx, d, rawItems(t, it, bad), tNow); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := repo.CloudGet(ctx, "bad"); ok {
		t.Fatal("a bad item must still be dropped")
	}
}
