package notify_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/notify/notifytest"
	"github.com/universaltill/universal-till/internal/testsupport"
)

type rig struct {
	svc  *notify.Service
	db   *db.DB
	repo *data.NotificationRepo
	now  *time.Time
	logs *[]string
	mem  *uint64
}

func newRig(t *testing.T) *rig {
	t.Helper()
	d, err := db.Open(testsupport.MigratedDBFile(t, "notify.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var logs []string
	mem := uint64(1 << 30)
	repo := data.NewNotificationRepo(d.DB)
	svc := notify.NewService(repo, func() (uint64, bool) { return mem, true }).
		WithClock(func() time.Time { return now }).
		WithLog(func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) })
	return &rig{svc: svc, db: d, repo: repo, now: &now, logs: &logs, mem: &mem}
}

func (r *rig) count(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.db.DB.QueryRow(`SELECT COUNT(*) FROM notifications`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func testKind(name string, mod func(*notify.Kind)) notify.Kind {
	k := notify.Kind{Name: name, Source: notify.SourceSystem, Severity: notify.SevInfo, MaxSeverity: notify.SevCritical,
		Permission: notify.ViewPermission, Dismissible: true, CountsInBadge: true}
	if mod != nil {
		mod(&k)
	}
	return k
}

var viewer = notify.Viewer{Allowed: []string{notify.ViewPermission}}

func TestRaise_RefusesBadItems(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	notifytest.Register(t, testKind("test.v", func(k *notify.Kind) { k.Variants = []string{"a", "b"} }))

	if _, err := r.svc.Raise(ctx, notify.Item{Kind: "nope.kind", Key: "k"}); !errors.Is(err, notify.ErrUnknownKind) {
		t.Fatalf("unknown kind err = %v, want ErrUnknownKind", err)
	}
	big := map[string]string{"a": strings.Repeat("x", 513)}
	if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.v", Key: "k", Params: big}); !errors.Is(err, notify.ErrBadItem) {
		t.Fatalf("513-byte params err = %v, want ErrBadItem", err)
	}
	if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.v", Key: "k", Variant: "zzz"}); !errors.Is(err, notify.ErrBadItem) {
		t.Fatalf("bad variant err = %v, want ErrBadItem", err)
	}
	if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.v", Key: "bad key!"}); !errors.Is(err, notify.ErrBadItem) {
		t.Fatalf("bad key err = %v, want ErrBadItem", err)
	}
	if _, err := r.svc.Raise(ctx, notify.Item{Kind: notify.KindCloudNotice, Key: "k"}); !errors.Is(err, notify.ErrBadItem) {
		t.Fatalf("cloud.notice via Raise err = %v, want ErrBadItem", err)
	}
	if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.v", Key: "k", Severity: notify.Severity("urgent")}); !errors.Is(err, notify.ErrBadItem) {
		t.Fatalf("unknown severity err = %v, want ErrBadItem", err)
	}
	if got := r.count(t); got != 0 {
		t.Fatalf("rows after refused raises = %d, want 0", got)
	}
}

func TestRaise_UpsertKeepsReadStateAndSupersedes(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	g0 := notify.Generation()
	it := notify.Item{Kind: notify.KindUpdateAvailable, Key: "0.36.2", Variant: "can_update", Params: map[string]string{"version": "v0.36.2"}}
	id1, err := r.svc.Raise(ctx, it)
	if err != nil {
		t.Fatal(err)
	}
	g1 := notify.Generation()
	if g1 == g0 {
		t.Fatal("first raise must bump Generation")
	}
	id2, err := r.svc.Raise(ctx, it)
	if err != nil || id2 != id1 {
		t.Fatalf("second raise id = %q err %v, want %q", id2, err, id1)
	}
	if r.count(t) != 1 {
		t.Fatalf("rows = %d, want 1", r.count(t))
	}
	if notify.Generation() != g1 {
		t.Fatal("an identical raise must not bump Generation")
	}
	adm := notify.Viewer{Allowed: []string{notify.ViewPermission, "settings"}}
	if err := r.svc.MarkRead(ctx, id1); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Raise(ctx, it); err != nil {
		t.Fatal(err)
	}
	row, ok, _ := r.svc.Get(ctx, adm, id1)
	if !ok || row.ReadAt == nil {
		t.Fatalf("read_at must survive an identical raise: %+v ok=%v", row, ok)
	}
	it.Key = "0.36.3"
	it.Params = map[string]string{"version": "v0.36.3"}
	id3, err := r.svc.Raise(ctx, it)
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := r.svc.List(ctx, adm, notify.Inbox)
	if len(rows) != 1 || rows[0].ID != id3 || rows[0].Key != "0.36.3" || rows[0].ReadAt != nil {
		t.Fatalf("rows after newer version = %+v, want one unread row keyed 0.36.3", rows)
	}
	if rows[0].Variant != "can_update" || rows[0].Params["version"] != "v0.36.3" || rows[0].Target != "settings.update" {
		t.Fatalf("row fields = %+v", rows[0])
	}
}

func TestBounds_RowCapEvictsOldestReadFirst(t *testing.T) {
	r := newRig(t)
	r.svc.WithLimits(notify.Limits{MaxRows: 100, MaxBytes: notify.MaxBytes, MaxPerSource: 0})
	ctx := context.Background()
	notifytest.Register(t, testKind("test.info", nil))
	var first string
	for i := 0; i < 100; i++ {
		*r.now = r.now.Add(time.Second)
		id, err := r.svc.Raise(ctx, notify.Item{Kind: "test.info", Key: fmt.Sprintf("k%03d", i)})
		if err != nil {
			t.Fatal(err)
		}
		if i == 5 {
			first = id
			if err := r.svc.MarkRead(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	*r.now = r.now.Add(time.Second)
	if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.info", Key: "k100"}); err != nil {
		t.Fatal(err)
	}
	if got := r.count(t); got != 100 {
		t.Fatalf("rows = %d, want 100", got)
	}
	if _, ok, _ := r.repo.Row(ctx, first); ok {
		t.Fatal("the read row must be evicted first")
	}
}

func TestBounds_ByteCapAndRankOrder(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	notifytest.Register(t, testKind("test.crit", func(k *notify.Kind) { k.Severity = notify.SevCritical }))
	notifytest.Register(t, testKind("test.info", nil))
	// Seed one row of each rank with a 40-byte budget so each raise evicts.
	r.svc.WithLimits(notify.Limits{MaxRows: 4, MaxBytes: notify.MaxBytes})
	add := func(kind, key string) string {
		*r.now = r.now.Add(time.Minute)
		id, err := r.svc.Raise(ctx, notify.Item{Kind: kind, Key: key})
		if err != nil {
			t.Fatalf("raise %s: %v", key, err)
		}
		return id
	}
	crit := add("test.crit", "crit")
	readID := add("test.info", "read")
	_ = r.svc.MarkRead(ctx, readID)
	info := add("test.info", "info")
	expired := add("test.info", "expired")
	if _, err := r.db.DB.Exec(`UPDATE notifications SET expires_at = '2000-01-01T00:00:00.000000Z' WHERE id = ?`, expired); err != nil {
		t.Fatal(err)
	}
	order := []string{readID, expired, info}
	for i, gone := range order {
		add("test.info", fmt.Sprintf("n%d", i))
		if _, ok, _ := r.repo.Row(ctx, gone); ok {
			t.Fatalf("step %d: row %s should have been evicted (read, expired, unread-info order)", i, gone)
		}
		if _, ok, _ := r.repo.Row(ctx, crit); !ok {
			t.Fatalf("step %d: the unread critical row must outlive them", i)
		}
	}

	// Byte cap: 300 KiB of params-free keys is impossible, so use the repo cap.
	r2 := newRig(t)
	r2.svc.WithLimits(notify.Limits{MaxRows: 100, MaxBytes: 150})
	big := map[string]string{"p": strings.Repeat("y", 90)}
	for i := 0; i < 6; i++ {
		*r2.now = r2.now.Add(time.Second)
		if _, err := r2.svc.Raise(ctx, notify.Item{Kind: "test.info", Key: fmt.Sprintf("b%d", i), Params: big}); err != nil {
			t.Fatal(err)
		}
	}
	var size int
	if err := r2.db.DB.QueryRow(`SELECT COALESCE(SUM(length(CAST(msg_params AS BLOB))+length(CAST(dedupe_key AS BLOB))),0) FROM notifications`).Scan(&size); err != nil {
		t.Fatal(err)
	}
	if size > 150 || r2.count(t) != 1 {
		t.Fatalf("after byte cap: bytes=%d rows=%d, want <=150 and 1 row", size, r2.count(t))
	}
}

func TestBounds_FullOfCriticalDropsNewInfo(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	notifytest.Register(t, testKind("test.crit", func(k *notify.Kind) { k.Severity = notify.SevCritical }))
	notifytest.Register(t, testKind("test.info", nil))
	r.svc.WithLimits(notify.Limits{MaxRows: 100, MaxBytes: notify.MaxBytes})
	for i := 0; i < 100; i++ {
		*r.now = r.now.Add(time.Second)
		if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.crit", Key: fmt.Sprintf("c%03d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := r.svc.Raise(ctx, notify.Item{Kind: "test.info", Key: "one-more"})
	if !errors.Is(err, notify.ErrFull) {
		t.Fatalf("err = %v, want ErrFull", err)
	}
	if r.count(t) != 100 {
		t.Fatalf("rows = %d, want 100", r.count(t))
	}
	if len(*r.logs) != 1 || !strings.Contains((*r.logs)[0], "dropped test.info/one-more") {
		t.Fatalf("logs = %v, want one drop line", *r.logs)
	}
}

func TestBounds_PerSourceCap(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	notifytest.Register(t, testKind("test.src", func(k *notify.Kind) { k.Source = notify.SourcePlugin }))
	var firstID string
	for i := 0; i < 11; i++ {
		*r.now = r.now.Add(time.Second)
		id, err := r.svc.Raise(ctx, notify.Item{Kind: "test.src", Key: fmt.Sprintf("s%02d", i)})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			firstID = id
		}
	}
	if got := r.count(t); got != 10 {
		t.Fatalf("rows = %d, want 10 (per-source cap)", got)
	}
	if _, ok, _ := r.repo.Row(ctx, firstID); ok {
		t.Fatal("the oldest row of the source must be evicted")
	}
}

func TestPerSourceCap_AllCriticalIsProducerCap(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	notifytest.Register(t, testKind("test.pcrit", func(k *notify.Kind) { k.Source = notify.SourcePlugin; k.Severity = notify.SevCritical }))
	for i := 0; i < 10; i++ {
		*r.now = r.now.Add(time.Second)
		if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.pcrit", Key: fmt.Sprintf("s%02d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.pcrit", Key: "extra"}); !errors.Is(err, notify.ErrProducerCap) {
		t.Fatalf("err = %v, want ErrProducerCap", err)
	}
}

func TestRaise_BelowMemoryFloorDropsAndLogsOnce(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	notifytest.Register(t, testKind("test.info", nil))
	*r.mem = 10 << 20
	for i := 0; i < 3; i++ {
		if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.info", Key: fmt.Sprintf("m%d", i)}); !errors.Is(err, notify.ErrBelowFloor) {
			t.Fatalf("call %d err = %v, want ErrBelowFloor", i, err)
		}
	}
	if r.count(t) != 0 {
		t.Fatalf("rows = %d, want 0", r.count(t))
	}
	if len(*r.logs) != 1 {
		t.Fatalf("log lines over 3 calls = %d, want 1", len(*r.logs))
	}
	*r.mem = 1 << 30
	*r.now = r.now.Add(time.Minute)
	if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.info", Key: "ok"}); err != nil {
		t.Fatalf("after recovery: %v", err)
	}
}

func TestRaise_ClosedStoreReturnsErrorNoPanic(t *testing.T) {
	r := newRig(t)
	notifytest.Register(t, testKind("test.info", nil))
	_ = r.db.Close()
	var wg sync.WaitGroup
	var err error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err = r.svc.Raise(context.Background(), notify.Item{Kind: "test.info", Key: "k"})
	}()
	wg.Wait()
	if err == nil {
		t.Fatal("Raise on a closed database must return an error")
	}
}

func TestDismissUndismissResolve(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	notifytest.Register(t, testKind("test.pin", func(k *notify.Kind) { k.Pinnable = true }))
	notifytest.Register(t, testKind("test.crit", func(k *notify.Kind) { k.Severity = notify.SevCritical }))
	notifytest.Register(t, testKind("test.info", nil))
	pin, _ := r.svc.Raise(ctx, notify.Item{Kind: "test.pin", Key: "p", Pinned: true})
	crit, _ := r.svc.Raise(ctx, notify.Item{Kind: "test.crit", Key: "c"})
	info, _ := r.svc.Raise(ctx, notify.Item{Kind: "test.info", Key: "i"})
	for _, id := range []string{pin, crit} {
		if err := r.svc.Dismiss(ctx, id); !errors.Is(err, notify.ErrNotDismissible) {
			t.Fatalf("dismiss %s err = %v, want ErrNotDismissible", id, err)
		}
		row, _, _ := r.repo.Row(ctx, id)
		if row.DismissedAt != nil {
			t.Fatalf("row %s must be unchanged", id)
		}
	}
	if err := r.svc.Dismiss(ctx, info); err != nil {
		t.Fatal(err)
	}
	if rows, _ := r.svc.List(ctx, viewer, notify.Archive); len(rows) != 1 || rows[0].ID != info {
		t.Fatalf("archive = %+v, want the dismissed row", rows)
	}
	if err := r.svc.Undismiss(ctx, info); err != nil {
		t.Fatal(err)
	}
	if row, _, _ := r.repo.Row(ctx, info); row.DismissedAt != nil {
		t.Fatal("undismiss within the window must clear dismissed_at")
	}
	_ = r.svc.Dismiss(ctx, info)
	*r.now = r.now.Add(31 * time.Second)
	_ = r.svc.Undismiss(ctx, info)
	if row, _, _ := r.repo.Row(ctx, info); row.DismissedAt == nil {
		t.Fatal("undismiss after 31 s must be refused")
	}
	if err := r.svc.Resolve(ctx, "test.crit", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.repo.Row(ctx, crit); ok {
		t.Fatal("Resolve must delete the kind's rows")
	}
}

func TestMirrorAndCloudMethodsLeaveLocalRowsAlone(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.svc.Raise(ctx, notify.Item{Kind: notify.KindUpdateAvailable, Key: "0.36.2", Variant: "can_update"}); err != nil {
		t.Fatal(err)
	}
	cn := data.CloudNotice{ID: "c1", Rev: 1, SenderKind: "platform", SenderName: "Universal Till", Severity: "critical", Lang: "en",
		Title: "T", Body: "B", StartsAt: *r.now, ExpiresAt: r.now.Add(time.Hour), CreatedAt: *r.now}
	if err := r.repo.Mirror(ctx, []data.CloudNotice{cn}, *r.now); err != nil {
		t.Fatal(err)
	}
	if err := r.repo.Mirror(ctx, nil, *r.now); err != nil {
		t.Fatal(err)
	}
	if r.count(t) != 1 {
		t.Fatalf("after an empty Mirror rows = %d, want 1 (the local update row)", r.count(t))
	}
	_ = r.repo.Mirror(ctx, []data.CloudNotice{cn}, *r.now)
	pairs, _ := r.repo.Pairs(ctx)
	acks, _ := r.repo.PendingAcks(ctx, 50)
	if len(pairs) != 1 || pairs[0].ID != "c1" || len(acks) != 1 || acks[0].ID != "c1" {
		t.Fatalf("pairs=%v acks=%v, want only c1", pairs, acks)
	}
	if err := r.repo.ResetCloud(ctx); err != nil {
		t.Fatal(err)
	}
	if r.count(t) != 1 {
		t.Fatalf("after ResetCloud rows = %d, want 1", r.count(t))
	}
}

func TestCount_PermissionKindAndDot(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	notifytest.Register(t, testKind("test.perm", func(k *notify.Kind) { k.Permission = "settings" }))
	notifytest.Register(t, testKind("test.quiet", func(k *notify.Kind) { k.CountsInBadge = false }))
	notifytest.Register(t, testKind("test.dot", func(k *notify.Kind) { k.CountsInBadge = false; k.Dot = true }))
	if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.perm", Key: "a"}); err != nil {
		t.Fatal(err)
	}
	b, err := r.svc.Count(ctx, viewer)
	if err != nil || b.Unread != 0 {
		t.Fatalf("view-only viewer count = %+v err %v, want 0", b, err)
	}
	b, _ = r.svc.Count(ctx, notify.Viewer{Allowed: []string{notify.ViewPermission, "settings"}})
	if b.Unread != 1 {
		t.Fatalf("viewer with settings count = %d, want 1", b.Unread)
	}
	if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.quiet", Key: "q"}); err != nil {
		t.Fatal(err)
	}
	b, _ = r.svc.Count(ctx, notify.Viewer{Allowed: []string{notify.ViewPermission, "settings"}})
	if b.Unread != 1 {
		t.Fatalf("a CountsInBadge=false kind must add 0: got %d", b.Unread)
	}
	if _, err := r.svc.Raise(ctx, notify.Item{Kind: "test.dot", Key: "d"}); err != nil {
		t.Fatal(err)
	}
	b, _ = r.svc.Count(ctx, viewer)
	if b.Unread != 0 || !b.Dot {
		t.Fatalf("dot kind badge = %+v, want Unread 0 Dot true", b)
	}
	if b, _ := r.svc.Count(ctx, notify.Viewer{}); b.Unread != 0 || b.Dot {
		t.Fatalf("viewer with no permissions must see an empty badge, got %+v", b)
	}
}

func TestMarkAllRead_SkipsPinnedNeverDismisses(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	notifytest.Register(t, testKind("test.pin", func(k *notify.Kind) { k.Pinnable = true }))
	notifytest.Register(t, testKind("test.info", nil))
	pin, _ := r.svc.Raise(ctx, notify.Item{Kind: "test.pin", Key: "p", Pinned: true})
	info, _ := r.svc.Raise(ctx, notify.Item{Kind: "test.info", Key: "i"})
	if err := r.svc.MarkAllRead(ctx, viewer); err != nil {
		t.Fatal(err)
	}
	p, _, _ := r.repo.Row(ctx, pin)
	i, _, _ := r.repo.Row(ctx, info)
	if p.ReadAt != nil || i.ReadAt == nil || p.DismissedAt != nil || i.DismissedAt != nil {
		t.Fatalf("pinned=%+v info=%+v: pinned stays unread, nothing dismissed", p, i)
	}
}

func TestList_Order(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	notifytest.Register(t, testKind("test.pin", func(k *notify.Kind) { k.Pinnable = true }))
	notifytest.Register(t, testKind("test.crit", func(k *notify.Kind) { k.Severity = notify.SevCritical }))
	notifytest.Register(t, testKind("test.info", nil))
	add := func(kind, key string, pin bool) {
		*r.now = r.now.Add(time.Minute)
		if _, err := r.svc.Raise(ctx, notify.Item{Kind: kind, Key: key, Pinned: pin}); err != nil {
			t.Fatal(err)
		}
	}
	add("test.info", "i1", false)
	add("test.pin", "pin", true)
	add("test.info", "i2", false)
	add("test.crit", "crit", false)
	add("test.info", "i3", false)
	rows, _ := r.svc.List(ctx, viewer, notify.Inbox)
	var keys []string
	for _, row := range rows {
		keys = append(keys, row.Key)
	}
	if got := strings.Join(keys, ","); got != "pin,crit,i3,i2,i1" {
		t.Fatalf("order = %s, want pin,crit,i3,i2,i1", got)
	}
}

func TestHousekeep_LocalRetentionOnly(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	notifytest.Register(t, testKind("test.info", nil))
	old, _ := r.svc.Raise(ctx, notify.Item{Kind: "test.info", Key: "old"})
	fresh, _ := r.svc.Raise(ctx, notify.Item{Kind: "test.info", Key: "fresh"})
	set := func(id string, days int) {
		ts := r.now.Add(-time.Duration(days) * 24 * time.Hour).Format("2006-01-02T15:04:05.000000Z")
		if _, err := r.db.DB.Exec(`UPDATE notifications SET read_at = ? WHERE id = ?`, ts, id); err != nil {
			t.Fatal(err)
		}
	}
	set(old, 91)
	set(fresh, 89)
	cn := data.CloudNotice{ID: "c1", Rev: 1, SenderKind: "platform", SenderName: "U", Severity: "info", Lang: "en", Title: "T", Body: "B",
		StartsAt: r.now.Add(-200 * 24 * time.Hour), ExpiresAt: r.now.Add(time.Hour), CreatedAt: *r.now}
	_ = r.repo.Mirror(ctx, []data.CloudNotice{cn}, *r.now)
	if _, err := r.db.DB.Exec(`UPDATE notifications SET read_at = '2000-01-01T00:00:00.000000Z' WHERE id = 'c1'`); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Housekeep(ctx, *r.now); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.repo.Row(ctx, old); ok {
		t.Fatal("a local row read 91 days ago must be deleted")
	}
	if _, ok, _ := r.repo.Row(ctx, fresh); !ok {
		t.Fatal("a local row read 89 days ago must be kept")
	}
	if _, ok, _ := r.repo.Row(ctx, "c1"); !ok {
		t.Fatal("cloud rows are not touched by local housekeeping")
	}
}
