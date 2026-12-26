package pages

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/galleryfetch"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
)

// ut-docs#7101 (ADR-0218): the read-only gallery viewer, the status chip and
// the Diagnostics row.

const galItem = "gitm1"

func newGalleryMux(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	mux, _, d := newFullAuthDeps(t)
	prev := paths.DataDir()
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init(prev) })
	if _, err := d.Db.Exec(`INSERT INTO items (id, sku, name, base_price, is_active) VALUES (?, 'GSKU', 'Blue Mug', 500, 1)`, galItem); err != nil {
		t.Fatal(err)
	}
	registerItemGallery(mux, d)
	registerCatalogSyncChip(mux, d)
	return mux, d
}

func seedGallery(t *testing.T, d *common.Deps, alts ...string) []string {
	t.Helper()
	repo := data.NewCatalogRepo(d.Db)
	imgs := []data.GalleryImage{{Path: galleryfetch.URL(galItem, "thumb.png"), Alt: alts[0]}}
	var specs []data.GalleryFileSpec
	var urls []string
	for i := 2; i <= len(alts); i++ {
		u := galleryfetch.URL(galItem, galleryfetch.FileName("g-", i, strings.Repeat("c", 64), "jpg"))
		imgs = append(imgs, data.GalleryImage{Path: u, Alt: alts[i-1]})
		specs = append(specs, data.GalleryFileSpec{Path: u, SHA256: strings.Repeat("c", 64)})
		urls = append(urls, u)
	}
	if err := repo.ReplaceItemGallery(t.Context(), galItem, imgs); err != nil {
		t.Fatal(err)
	}
	if err := repo.SyncGalleryStates(t.Context(), galleryfetch.AssetURLPrefix+galItem+"/g-", specs); err != nil {
		t.Fatal(err)
	}
	dir := galleryfetch.ItemDir(galItem)
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "thumb.png"), []byte("p"), 0o644)
	return urls
}

func TestItemGalleryHandler_CashierGets200ReadOnly(t *testing.T) {
	mux, d := newGalleryMux(t)
	urls := seedGallery(t, d, "front", "back", "side")
	for _, u := range urls { // two extras on disk and ready
		dp, _ := galleryfetch.DiskPath(u)
		_ = os.WriteFile(dp, []byte("x"), 0o644)
		_ = data.NewCatalogRepo(d.Db).SetGalleryState(t.Context(), u, data.GalleryReady, 1, 0, 1)
	}
	// A picture's address ends in its file time in base 36 (?v=...), which can
	// spell anything: here it spells "sort", as it once did by chance in CI.
	stamp, err := strconv.ParseInt("dnueepb5sort", 36, 64)
	if err != nil {
		t.Fatal(err)
	}
	thumb := filepath.Join(galleryfetch.ItemDir(galItem), "thumb.png")
	if err := os.Chtimes(thumb, time.Unix(0, stamp), time.Unix(0, stamp)); err != nil {
		t.Fatal(err)
	}
	rec := getAs(mux, "/ui/item-gallery?item="+galItem+"&frame=1", &cashUser)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("cashier: code %d, want 200: %s", rec.Code, body)
	}
	for _, want := range []string{`data-testid="item-gallery"`, `data-total="3"`, "1 / 3", `alt="front"`, `alt="back"`, `alt="side"`} {
		if !strings.Contains(body, want) {
			t.Errorf("viewer lacks %q: %s", want, body)
		}
	}
	if !strings.Contains(body, "sort") {
		t.Fatal("the stamp that spells sort is gone: this test no longer covers it")
	}
	if got := galleryEditControls(body); len(got) != 0 {
		t.Errorf("a cashier's viewer carries %q: it must be view-only", got)
	}
	// A real sort control is still caught, next to that stamp.
	for _, planted := range []string{`<button hx-post="/ui/item-gallery/sort">`, `<ul data-sortable>`, `<script src="/public/gallery-sort.js?v=1-1">`} {
		if got := galleryEditControls(body + planted); len(got) != 1 || got[0] != "sort" {
			t.Errorf("planted %s: found %q, want sort", planted, got)
		}
	}
}

// galleryStamp is the ?v= file stamp at the end of a picture or script address.
var galleryStamp = regexp.MustCompile(`\?v=[0-9a-z]+-[0-9a-z]+"`)

// galleryEditControls lists what in body would let its reader change the
// gallery. The stamps are left out: they are random letters.
func galleryEditControls(body string) (found []string) {
	body = galleryStamp.ReplaceAllString(body, `"`)
	for _, edit := range []string{"<form", "hx-delete", "/api/catalog", "type=\"file\"", "sort", "showModal"} {
		if strings.Contains(body, edit) {
			found = append(found, edit)
		}
	}
	return found
}

func TestItemGalleryHandler_AltFallsBackToItemName(t *testing.T) {
	mux, d := newGalleryMux(t)
	seedGallery(t, d, "", "  ")
	rec := getAs(mux, "/ui/item-gallery?item="+galItem, &cashUser)
	body := rec.Body.String()
	if n := strings.Count(body, `alt="Blue Mug"`); n != 1 {
		t.Fatalf("the primary's empty alt must fall back to the item name (1 ready image, got %d): %s", n, body)
	}
	if strings.Contains(body, `alt=""`) {
		t.Fatalf("a real photo must never have an empty alt: %s", body)
	}
	if !strings.Contains(body, "Blue Mug") {
		t.Fatalf("the pending tile shows the name as its alt text: %s", body)
	}
}

func TestItemGalleryHandler_PendingEvictedFailedTiles(t *testing.T) {
	mux, d := newGalleryMux(t)
	urls := seedGallery(t, d, "a", "b", "c", "d")
	repo := data.NewCatalogRepo(d.Db)
	d.GalleryFetcher = galleryfetch.New(repo, nil, nil)
	_ = repo.SetGalleryState(t.Context(), urls[1], data.GalleryEvicted, 0, 0, 1)
	_ = repo.SetGalleryState(t.Context(), urls[2], data.GalleryFailed, 0, 3, 1)
	body := getAs(mux, "/ui/item-gallery?item="+galItem, &cashUser).Body.String()
	for _, want := range []string{"Downloading...", "Not on this till yet", "This picture could not be downloaded.", `data-testid="ig-tile-pending"`, `data-testid="ig-tile-evicted"`, `data-testid="ig-tile-failed"`} {
		if !strings.Contains(body, want) {
			t.Errorf("viewer lacks %q: %s", want, body)
		}
	}
	// the pending slide polls itself; the evicted one asks once, online only
	if !strings.Contains(body, `hx-trigger="every 4s"`) || !strings.Contains(body, `hx-trigger="load[navigator.onLine]"`) {
		t.Errorf("pending must poll and evicted must ask once when online: %s", body)
	}
}

func TestItemGalleryHandler_NoMutatingRoute(t *testing.T) {
	mux, d := newGalleryMux(t)
	seedGallery(t, d, "a", "b")
	repo := data.NewCatalogRepo(d.Db)
	before, _ := repo.ItemGallery(t.Context(), galItem)
	for _, m := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodPost} {
		req := httptest.NewRequest(m, "/ui/item-gallery?item="+galItem, nil)
		req = auth.WithUser(req, cashUser)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /ui/item-gallery = %d, want 405", m, rec.Code)
		}
	}
	// the one POST is cache maintenance: cross-origin refused, same-origin changes no row
	post := func(site string) int {
		req := httptest.NewRequest(http.MethodPost, "/ui/item-gallery/fetch?item="+galItem+"&n=2", nil)
		req.Header.Set("Sec-Fetch-Site", site)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, auth.WithUser(req, cashUser))
		return rec.Code
	}
	if c := post("cross-site"); c != http.StatusForbidden {
		t.Errorf("cross-site fetch = %d, want 403", c)
	}
	if c := post("same-origin"); c != http.StatusOK {
		t.Errorf("same-origin fetch = %d, want 200", c)
	}
	after, _ := repo.ItemGallery(t.Context(), galItem)
	if len(after) != len(before) || after[1].Path != before[1].Path || after[1].Alt != before[1].Alt {
		t.Fatalf("the fetch route changed the gallery: %+v -> %+v", before, after)
	}
}

func TestItemGalleryHandler_BadTargetIsRefused(t *testing.T) {
	mux, _ := newGalleryMux(t)
	for _, q := range []string{"", "?item=..%2Fx", "?item=a%2Fb", "?item=" + galItem + "&variant=..%2Fx"} {
		if rec := getAs(mux, "/ui/item-gallery"+q, &cashUser); rec.Code != http.StatusBadRequest {
			t.Errorf("GET %q = %d, want 400", q, rec.Code)
		}
	}
	if rec := getAs(mux, "/ui/item-gallery/slide?item="+galItem+"&n=9", &cashUser); rec.Code != http.StatusNotFound {
		t.Errorf("slide out of range = %d, want 404", rec.Code)
	}
}

func TestItemGalleryHandler_UnknownItemShowsEmptyState(t *testing.T) {
	mux, _ := newGalleryMux(t)
	body := getAs(mux, "/ui/item-gallery?item=nosuch&frame=1", &cashUser).Body.String()
	if !strings.Contains(body, "No pictures for this item.") || !strings.Contains(body, `data-testid="ig-close"`) {
		t.Fatalf("a stale item must show the empty state with Close: %s", body)
	}
}

func TestGalleryPartial_RTLLogicalCSS(t *testing.T) {
	chdirRoot(t)
	css, err := os.ReadFile(filepath.Join("web", "public", "app.css"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(css)
	i := strings.Index(s, "Picture gallery viewer (ut-docs#7101")
	if i < 0 {
		t.Fatal("viewer css block missing")
	}
	block := s[i:]
	for _, phys := range []string{"margin-left", "margin-right", "padding-left", "padding-right", " left:", " right:", "text-align: left", "text-align: right"} {
		if strings.Contains(block, phys) {
			t.Errorf("viewer css uses physical %q", phys)
		}
	}
	for _, logical := range []string{"inset-inline-start", "inset-inline-end", "scroll-snap-align: start", "inline-size"} {
		if !strings.Contains(block, logical) {
			t.Errorf("viewer css lacks logical %q", logical)
		}
	}
	if !strings.Contains(block, `[dir="rtl"] .ig-glyph`) {
		t.Error("the Previous/Next glyphs must mirror under RTL")
	}
}

func TestGalleryChip_StatesAndGating(t *testing.T) {
	mux, d := newGalleryMux(t)
	repo := data.NewCatalogRepo(d.Db)
	f := galleryfetch.New(repo, nil, nil)
	d.GalleryFetcher = f
	// nothing pending: empty 200
	if rec := getAs(mux, "/ui/catalog-sync-chip", &mgrUser); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "" {
		t.Fatalf("idle: %d %q, want empty 200", rec.Code, rec.Body.String())
	}
	seedGallery(t, d, "a", "b", "c", "d") // 3 pending
	f.Gap = 0
	f.MemAvailable = func() (uint64, bool) { return 1 << 30, true }
	// a failing fetch leaves them pending (3 pending, 0 done); Tick refreshes the status
	f.Fetch = func(_ context.Context, _ string) ([]byte, error) { return nil, errors.New("status 502") }
	f.Tick(t.Context())
	mgr := getAs(mux, "/ui/catalog-sync-chip", &mgrUser).Body.String()
	if !strings.Contains(mgr, "Syncing photos: 0 of 3") || !strings.Contains(mgr, `data-testid="sb-gallery"`) || !strings.Contains(mgr, `href="/settings#settings-diagnostics"`) {
		t.Fatalf("manager chip: %s", mgr)
	}
	for _, bad := range []string{"role=\"alert\"", "aria-live", "<dialog", "showModal"} {
		if strings.Contains(mgr, bad) {
			t.Errorf("the chip must not carry %q", bad)
		}
	}
	if rec := getAs(mux, "/ui/catalog-sync-chip", &cashUser); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "" {
		t.Fatalf("cashier: %d %q, want empty 200", rec.Code, rec.Body.String())
	}
	f.MemAvailable = func() (uint64, bool) { return 10 << 20, true }
	f.Tick(t.Context())
	if body := getAs(mux, "/ui/catalog-sync-chip", &mgrUser).Body.String(); !strings.Contains(body, "Photos paused: low memory") {
		t.Fatalf("low memory: %s", body)
	}
}

func TestGalleryChipState_Priority(t *testing.T) {
	cases := []struct {
		name string
		st   galleryfetch.Status
		want string
	}{
		{"idle", galleryfetch.Status{On: true}, ""},
		{"syncing", galleryfetch.Status{On: true, Pending: 2}, "syncing"},
		{"offline beats syncing", galleryfetch.Status{On: true, Pending: 2, Offline: true}, "waiting_offline"},
		{"failed beats waiting", galleryfetch.Status{On: true, Pending: 2, Offline: true, Failed: 1}, "failed"},
		{"paused beats failed", galleryfetch.Status{Reason: galleryfetch.ReasonLowDisk, Pending: 2, Failed: 1}, "paused_disk"},
		{"paused with nothing pending says nothing", galleryfetch.Status{Reason: galleryfetch.ReasonLowMemory}, ""},
	}
	for _, c := range cases {
		if got := galleryChipState(c.st); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDiagnosticsGallerySection_ShowsOffReason(t *testing.T) {
	d := &common.Deps{}
	if galleryDiagFor(d) != nil {
		t.Fatal("no fetcher, no row")
	}
	repo := data.NewCatalogRepo(openPagesTestDB(t))
	d.GalleryFetcher = galleryfetch.New(repo, nil, nil)
	d.GalleryFetcher.MemAvailable = func() (uint64, bool) { return 1 << 20, true }
	d.GalleryFetcher.Tick(t.Context())
	g := galleryDiagFor(d)
	if g == nil || g.On || g.Reason != galleryfetch.ReasonLowMemory {
		t.Fatalf("diag %+v, want off for low_memory", g)
	}
}

// Reviewer finding (ut-docs#7101): the evicted slide asks for its picture with
// hx-trigger "load". When the ask is not queued (rate limit, no state row, a
// "ready" row whose file is gone) the POST answered with the same evicted slide,
// whose "load" fired again on the swap: a request loop as fast as the till could
// answer. A ready row whose file is gone is queued again; an ask that queues
// nothing answers with a slide that does not ask again.
func TestItemGalleryFetch_NoRequestLoop(t *testing.T) {
	mux, d := newGalleryMux(t)
	urls := seedGallery(t, d, "a", "b", "c")
	repo := data.NewCatalogRepo(d.Db)
	d.GalleryFetcher = galleryfetch.New(repo, nil, nil)
	// picture 2: recorded ready but its file is gone -> shown evicted, re-queued
	_ = repo.SetGalleryState(t.Context(), urls[0], data.GalleryReady, 1, 0, 1)
	// picture 3: no state row at all and no file -> shown evicted, nothing to queue
	if _, err := d.Db.Exec(`DELETE FROM gallery_file_state WHERE path = ?`, urls[1]); err != nil {
		t.Fatal(err)
	}
	post := func(n string) string {
		req := httptest.NewRequest(http.MethodPost, "/ui/item-gallery/fetch?item="+galItem+"&n="+n, nil)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, auth.WithUser(req, cashUser))
		if rec.Code != http.StatusOK {
			t.Fatalf("fetch n=%s = %d", n, rec.Code)
		}
		return rec.Body.String()
	}
	if body := post("2"); !strings.Contains(body, `hx-trigger="every 4s"`) || strings.Contains(body, `hx-post=`) {
		t.Fatalf("a ready row with its file gone must be re-queued (pending, polling): %s", body)
	}
	if st, _ := repo.GalleryStates(t.Context(), []string{urls[0]}); st[urls[0]].State != data.GalleryPending {
		t.Fatalf("state = %q, want pending", st[urls[0]].State)
	}
	if body := post("3"); strings.Contains(body, `hx-trigger="load`) {
		t.Fatalf("an ask that queued nothing must not ask again on swap (request loop): %s", body)
	}
}
