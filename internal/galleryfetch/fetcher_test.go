package galleryfetch

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/catalogtypes"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/diskspace"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/testsupport"
)

type env struct {
	repo  *data.CatalogRepo
	db    *sql.DB
	item  string
	f     *Fetcher
	now   time.Time
	calls int
	png   []byte
}

func solid(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			im.SetNRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func newEnv(t *testing.T) *env {
	t.Helper()
	prev := paths.DataDir()
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init(prev) })
	d, err := db.Open(testsupport.MigratedDBFile(t, "gf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	repo := data.NewCatalogRepo(d.DB)
	id, err := repo.CreateItem(context.Background(), catalogtypes.ItemInput{Name: "Mug", BasePrice: 500, IsActive: true})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{repo: repo, db: d.DB, item: id, now: time.Unix(1_800_000_000, 0), png: solid(t, 2400, 2400, color.NRGBA{R: 200, A: 255})}
	e.f = New(repo, func(context.Context, string) ([]byte, error) { e.calls++; return e.png, nil }, func(err error) bool { return errors.Is(err, errOffline) })
	e.f.Gap = 0
	e.f.Now = func() time.Time { return e.now }
	e.f.MemAvailable = func() (uint64, bool) { return 1 << 30, true }
	e.f.Probe = func(string) (diskspace.Usage, error) { return diskspace.Usage{Free: 15 << 30, Total: 20 << 30}, nil }
	return e
}

var errOffline = errors.New("offline")

func (e *env) extra(t *testing.T, n int) string {
	t.Helper()
	sha := strings.Repeat("a", 15) + string(rune('a'+n))
	return URL(e.item, FileName("g-", n, strings.Repeat(sha, 4), "jpg"))
}

// queue makes the item's gallery of 1+len(extras) pictures and their pending states.
func (e *env) queue(t *testing.T, n int) []string {
	t.Helper()
	imgs := []data.GalleryImage{{Path: URL(e.item, "thumb.png"), Alt: "p"}}
	var specs []data.GalleryFileSpec
	var urls []string
	for i := 2; i <= n; i++ {
		u := e.extra(t, i)
		imgs = append(imgs, data.GalleryImage{Path: u})
		specs = append(specs, data.GalleryFileSpec{Path: u, SHA256: strings.Repeat("b", 64)})
		urls = append(urls, u)
	}
	if err := e.repo.ReplaceItemGallery(context.Background(), e.item, imgs); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.SyncGalleryStates(context.Background(), AssetURLPrefix+e.item+"/g-", specs); err != nil {
		t.Fatal(err)
	}
	return urls
}

func (e *env) state(t *testing.T, url string) data.GalleryFileState {
	t.Helper()
	m, err := e.repo.GalleryStates(context.Background(), []string{url})
	if err != nil {
		t.Fatal(err)
	}
	return m[url]
}

func TestGalleryFetcher_DownscalesTo1024Jpeg(t *testing.T) {
	e := newEnv(t)
	urls := e.queue(t, 2)
	if n := e.f.Tick(context.Background()); n != 1 {
		t.Fatalf("stored %d pictures, want 1", n)
	}
	dp, _ := DiskPath(urls[0])
	raw, err := os.ReadFile(dp)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width != 1024 || cfg.Height != 1024 {
		t.Fatalf("file is %+v (%v), want a 1024x1024 JPEG", cfg, err)
	}
	if s := e.state(t, urls[0]); s.State != data.GalleryReady || s.Bytes != int64(len(raw)) {
		t.Fatalf("state %+v, want ready with %d bytes", s, len(raw))
	}
}

func TestGalleryFetcher_OffBelowMemoryFloor(t *testing.T) {
	e := newEnv(t)
	urls := e.queue(t, 3)
	e.f.MemAvailable = func() (uint64, bool) { return 100 << 20, true }
	if n := e.f.Tick(context.Background()); n != 0 || e.calls != 0 {
		t.Fatalf("below the 160 MiB floor: stored %d, fetched %d, want 0 and 0", n, e.calls)
	}
	if st := e.f.Status(); st.On || st.Reason != ReasonLowMemory || st.Pending != 2 {
		t.Fatalf("status %+v, want off for low_memory with 2 pending", st)
	}
	if e.state(t, urls[0]).State != data.GalleryPending {
		t.Fatal("states must stay pending")
	}
	e.f.MemAvailable = func() (uint64, bool) { return 300 << 20, true }
	if n := e.f.Tick(context.Background()); n != 2 {
		t.Fatalf("at 300 MiB stored %d, want 2 (drained)", n)
	}
	if st := e.f.Status(); !st.On || st.Pending != 0 || st.Files != 2 {
		t.Fatalf("status %+v, want on, 0 pending, 2 files", st)
	}
	// unreadable memory (not Linux) is no floor
	e2 := newEnv(t)
	e2.queue(t, 2)
	e2.f.MemAvailable = func() (uint64, bool) { return 0, false }
	if n := e2.f.Tick(context.Background()); n != 1 {
		t.Fatalf("unreadable memory stored %d, want 1", n)
	}
}

func TestGalleryFetcher_OffWhenDiskLow(t *testing.T) {
	e := newEnv(t)
	e.queue(t, 2)
	e.f.Probe = func(string) (diskspace.Usage, error) { return diskspace.Usage{Free: 100 << 20, Total: 20 << 30}, nil }
	if n := e.f.Tick(context.Background()); n != 0 {
		t.Fatalf("low disk stored %d, want 0", n)
	}
	if st := e.f.Status(); st.On || st.Reason != ReasonLowDisk {
		t.Fatalf("status %+v, want off for low_disk", st)
	}
	// unreadable probe: not off, a flat 256 MiB budget
	e2 := newEnv(t)
	e2.queue(t, 2)
	e2.f.Probe = func(string) (diskspace.Usage, error) { return diskspace.Usage{}, diskspace.ErrUnsupported }
	if n := e2.f.Tick(context.Background()); n != 1 {
		t.Fatalf("unsupported probe stored %d, want 1", n)
	}
	if st := e2.f.Status(); !st.On || st.Budget != 256<<20 {
		t.Fatalf("status %+v, want on with a 256 MiB budget", st)
	}
}

func TestGalleryBudget_EvictsLRUKeepsPrimary(t *testing.T) {
	e := newEnv(t)
	urls := e.queue(t, 4)
	ctx := context.Background()
	primary := filepath.Join(ItemDir(e.item), "thumb.png")
	if err := os.MkdirAll(filepath.Dir(primary), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(primary, []byte("primary"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i, u := range urls {
		dp, _ := DiskPath(u)
		if err := os.WriteFile(dp, bytes.Repeat([]byte{1}, 1<<20), 0o644); err != nil {
			t.Fatal(err)
		}
		// last_used 1,2,3 (oldest first)
		if err := e.repo.SetGalleryState(ctx, u, data.GalleryReady, 1<<20, 0, int64(i+1)); err != nil {
			t.Fatal(err)
		}
	}
	e.f.Budget = func(diskspace.Usage) int64 { return 2 << 20 }
	e.f.Tick(ctx)
	// 3 MiB over a 2 MiB budget: evict to <= 1.8 MiB, so the two oldest go
	for i, want := range []string{data.GalleryEvicted, data.GalleryEvicted, data.GalleryReady} {
		if got := e.state(t, urls[i]).State; got != want {
			t.Fatalf("picture %d state %s, want %s", i+2, got, want)
		}
	}
	if dp, _ := DiskPath(urls[0]); fileExists(dp) {
		t.Fatal("an evicted file must be removed from disk")
	}
	if !fileExists(primary) {
		t.Fatal("the primary thumb.png must never be evicted")
	}
	g, _ := e.repo.ItemGallery(ctx, e.item)
	if len(g) != 4 || g[0].Alt != "p" {
		t.Fatalf("rows and alt must survive eviction: %+v", g)
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestGalleryBudget_RemeasuredEveryMinute(t *testing.T) {
	e := newEnv(t)
	free := uint64(10 << 30)
	e.f.Probe = func(string) (diskspace.Usage, error) { return diskspace.Usage{Free: free, Total: 8 << 30}, nil } // floor 800 MiB
	if b, r := e.f.gate(); b != 512<<20 || r != "" {
		t.Fatalf("10 GiB free: budget %d reason %q, want 512 MiB", b, r)
	}
	free = 1 << 30
	e.now = e.now.Add(30 * time.Second)
	if b, _ := e.f.gate(); b != 512<<20 {
		t.Fatalf("within a minute the budget stays %d", b)
	}
	e.now = e.now.Add(31 * time.Second)
	if b, _ := e.f.gate(); b != (1<<30)/10 {
		t.Fatalf("61 s later with 1 GiB free: budget %d, want %d (10%%)", b, (1<<30)/10)
	}
}

func TestGalleryFetcher_BackoffThenFailed(t *testing.T) {
	e := newEnv(t)
	urls := e.queue(t, 2)
	ctx := context.Background()
	e.f.Fetch = func(context.Context, string) ([]byte, error) { e.calls++; return nil, errors.New("status 502") }
	for want := 1; want <= 3; want++ {
		e.f.Tick(ctx)
		if e.calls != want {
			t.Fatalf("after tick %d: %d fetches, want %d", want, e.calls, want)
		}
		// the same minute: still cooling down, no retry
		e.f.Tick(ctx)
		if e.calls != want {
			t.Fatalf("a tick inside the backoff must not retry: %d", e.calls)
		}
		e.now = e.now.Add(5 * time.Minute)
	}
	if s := e.state(t, urls[0]); s.State != data.GalleryFailed || s.Attempts != 3 {
		t.Fatalf("state %+v, want failed after 3 attempts", s)
	}
	e.f.Tick(ctx)
	if e.calls != 3 {
		t.Fatalf("a failed picture is not retried: %d fetches", e.calls)
	}
	// a new directive for the same file resets it
	if err := e.repo.SyncGalleryStates(ctx, AssetURLPrefix+e.item+"/g-", []data.GalleryFileSpec{{Path: urls[0], SHA256: strings.Repeat("b", 64)}}); err != nil {
		t.Fatal(err)
	}
	if s := e.state(t, urls[0]); s.State != data.GalleryPending || s.Attempts != 0 {
		t.Fatalf("a new directive must reset to pending/0: %+v", s)
	}
}

func TestGalleryFetcher_OfflineWaitsAndCountsNoAttempt(t *testing.T) {
	e := newEnv(t)
	urls := e.queue(t, 3)
	e.f.Fetch = func(context.Context, string) ([]byte, error) { e.calls++; return nil, errOffline }
	e.f.Tick(context.Background())
	if e.calls != 1 {
		t.Fatalf("offline: %d fetches, want 1 (stop at the first)", e.calls)
	}
	if s := e.state(t, urls[0]); s.State != data.GalleryPending || s.Attempts != 0 {
		t.Fatalf("offline must not burn an attempt: %+v", s)
	}
	if st := e.f.Status(); !st.Offline || st.Pending != 2 {
		t.Fatalf("status %+v, want offline with 2 pending", st)
	}
}

func TestGalleryFetcher_ViewDoesNotBumpSellVersion(t *testing.T) {
	e := newEnv(t)
	urls := e.queue(t, 2)
	ctx := context.Background()
	gen := func() int {
		var g int
		if err := e.db.QueryRow(`SELECT generation FROM sell_screen_version WHERE id=1`).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	before := gen()
	e.f.Tick(ctx)
	e.now = e.now.Add(2 * time.Hour)
	e.f.Touch(ctx, urls[0])
	_, _ = View(ctx, e.repo, e.item, "")
	if after := gen(); after != before {
		t.Fatalf("download + touch + view moved sell_screen_version %d -> %d", before, after)
	}
}

func TestGalleryFetcher_RequestRequeuesEvictedOncePer30s(t *testing.T) {
	e := newEnv(t)
	urls := e.queue(t, 2)
	ctx := context.Background()
	e.f.Tick(ctx)
	_ = e.repo.SetGalleryState(ctx, urls[0], data.GalleryEvicted, 0, 0, 1)
	if !e.f.Request(ctx, urls[0]) {
		t.Fatal("first request must queue the evicted picture")
	}
	if e.state(t, urls[0]).State != data.GalleryPending {
		t.Fatal("state must be pending")
	}
	_ = e.repo.SetGalleryState(ctx, urls[0], data.GalleryEvicted, 0, 0, 1)
	if e.f.Request(ctx, urls[0]) {
		t.Fatal("a second request inside 30 s must be ignored")
	}
	e.now = e.now.Add(31 * time.Second)
	if !e.f.Request(ctx, urls[0]) {
		t.Fatal("after 31 s a request is allowed again")
	}
}

// Reviewer finding (ut-docs#7101): an item deleted while its extras were
// pending left gallery_file_state rows behind (item_images cascades, the state
// table has no foreign key). The fetcher then downloaded pictures of an item
// that no longer exists into a re-created items/<id>/ folder, and the rows
// stayed for ever. An unlisted pending row is dropped instead of fetched, and
// the start-up pass drops every orphan row with its file.
func TestGalleryFetcher_OrphanStatesAreDroppedNotFetched(t *testing.T) {
	e := newEnv(t)
	urls := e.queue(t, 3)
	ctx := context.Background()
	// picture 2 downloaded, picture 3 still pending; then the item's rows go
	e.calls = 0
	if _, err := e.db.Exec(`UPDATE gallery_file_state SET state = 'ready', bytes = 1 WHERE path = ?`, urls[0]); err != nil {
		t.Fatal(err)
	}
	p0, _ := DiskPath(urls[0])
	_ = os.MkdirAll(filepath.Dir(p0), 0o755)
	_ = os.WriteFile(p0, []byte("x"), 0o644)
	if _, err := e.db.Exec(`DELETE FROM item_images WHERE item_id = ?`, e.item); err != nil {
		t.Fatal(err)
	}
	if n := e.f.Tick(ctx); n != 0 || e.calls != 0 {
		t.Fatalf("stored %d, fetched %d for a deleted item's picture, want 0 and 0", n, e.calls)
	}
	if st := e.state(t, urls[1]); st.Path != "" {
		t.Fatalf("the orphan pending row must be dropped, got %+v", st)
	}
	e.f.Reconcile(ctx)
	if st := e.state(t, urls[0]); st.Path != "" {
		t.Fatalf("the orphan ready row must be dropped at start-up, got %+v", st)
	}
	if fileExists(p0) {
		t.Fatal("the orphan's file must be removed with its row")
	}
}
