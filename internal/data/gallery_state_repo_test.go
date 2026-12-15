package data_test

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

const gsScope = "/public/assets/items/i1/g-"

func gsSpecs(names ...string) []data.GalleryFileSpec {
	var out []data.GalleryFileSpec
	for _, n := range names {
		out = append(out, data.GalleryFileSpec{Path: gsScope + n + ".jpg", SHA256: "sha-" + n})
	}
	return out
}

func TestSyncGalleryStates_NewPendingDroppedGoneFailedResets(t *testing.T) {
	ctx := context.Background()
	repo, _ := galleryRepo(t)
	if err := repo.SyncGalleryStates(ctx, gsScope, gsSpecs("2-a", "3-b")); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetGalleryState(ctx, gsScope+"2-a.jpg", data.GalleryReady, 100, 0, 7); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetGalleryState(ctx, gsScope+"3-b.jpg", data.GalleryFailed, 0, 3, 7); err != nil {
		t.Fatal(err)
	}
	// new directive: 2-a stays, 3-b is gone, 4-c is new; and a failed one in the set resets
	if err := repo.SyncGalleryStates(ctx, gsScope, gsSpecs("2-a", "3-b", "4-c")); err != nil {
		t.Fatal(err)
	}
	st, _ := repo.GalleryStates(ctx, []string{gsScope + "2-a.jpg", gsScope + "3-b.jpg", gsScope + "4-c.jpg"})
	if st[gsScope+"2-a.jpg"].State != data.GalleryReady || st[gsScope+"2-a.jpg"].Bytes != 100 {
		t.Fatalf("2-a must stay ready with 100 bytes: %+v", st[gsScope+"2-a.jpg"])
	}
	if s := st[gsScope+"3-b.jpg"]; s.State != data.GalleryPending || s.Attempts != 0 {
		t.Fatalf("a failed file in a new directive resets to pending/0: %+v", s)
	}
	if st[gsScope+"4-c.jpg"].State != data.GalleryPending {
		t.Fatalf("4-c must start pending: %+v", st[gsScope+"4-c.jpg"])
	}
	if err := repo.SyncGalleryStates(ctx, gsScope, gsSpecs("2-a")); err != nil {
		t.Fatal(err)
	}
	if tot, _ := repo.GalleryTotals(ctx); tot.Files != 1 || tot.Pending != 0 || tot.Bytes != 100 {
		t.Fatalf("after dropping: totals %+v, want 1 file 100 bytes 0 pending", tot)
	}
	if err := repo.SyncGalleryStates(ctx, gsScope, []data.GalleryFileSpec{{Path: "/elsewhere.jpg", SHA256: "x"}}); err == nil {
		t.Fatal("a path outside the scope must be refused")
	}
}

func TestGalleryStates_EvictCandidatesLRUAndTouchThrottled(t *testing.T) {
	ctx := context.Background()
	repo, _ := galleryRepo(t)
	_ = repo.SyncGalleryStates(ctx, gsScope, gsSpecs("2-a", "3-b", "4-c"))
	for i, n := range []string{"2-a", "3-b", "4-c"} {
		_ = repo.SetGalleryState(ctx, gsScope+n+".jpg", data.GalleryReady, 10, 0, int64(100000+i))
	}
	c, _ := repo.EvictCandidates(ctx, 10)
	if len(c) != 3 || c[0].Path != gsScope+"2-a.jpg" || c[2].Path != gsScope+"4-c.jpg" {
		t.Fatalf("LRU order wrong: %+v", c)
	}
	// touch within the hour: no write; later: written
	_ = repo.TouchGalleryFile(ctx, gsScope+"2-a.jpg", 100000+60)
	st, _ := repo.GalleryStates(ctx, []string{gsScope + "2-a.jpg"})
	if st[gsScope+"2-a.jpg"].LastUsedAt != 100000 {
		t.Fatalf("a touch within the hour must not write: %d", st[gsScope+"2-a.jpg"].LastUsedAt)
	}
	_ = repo.TouchGalleryFile(ctx, gsScope+"2-a.jpg", 100000+4000)
	c, _ = repo.EvictCandidates(ctx, 10)
	if c[2].Path != gsScope+"2-a.jpg" {
		t.Fatalf("a touched file is the newest: %+v", c)
	}
}

func TestItemGalleryView_PrimaryThenGalleryInOrder(t *testing.T) {
	ctx := context.Background()
	repo, id := galleryRepo(t)
	base := "/public/assets/items/" + id + "/"
	imgs := []data.GalleryImage{{Path: base + "thumb.png", Alt: "front"}, {Path: base + "g-2-aaaaaaaaaaaaaaaa.jpg", Alt: "b"}, {Path: base + "g-3-bbbbbbbbbbbbbbbb.jpg", Alt: "c"}, {Path: base + "g-4-cccccccccccccccc.jpg"}}
	if err := repo.ReplaceItemGallery(ctx, id, imgs); err != nil {
		t.Fatal(err)
	}
	if err := repo.SyncGalleryStates(ctx, base+"g-", []data.GalleryFileSpec{{Path: imgs[1].Path, SHA256: "s2"}, {Path: imgs[2].Path, SHA256: "s3"}, {Path: imgs[3].Path, SHA256: "s4"}}); err != nil {
		t.Fatal(err)
	}
	_ = repo.SetGalleryState(ctx, imgs[1].Path, data.GalleryReady, 5, 0, 1)
	v, err := repo.ItemGalleryView(ctx, id)
	if err != nil || len(v) != 4 {
		t.Fatalf("view %+v %v", v, err)
	}
	want := []string{data.GalleryReady, data.GalleryReady, data.GalleryPending, data.GalleryPending}
	for i := range v {
		if v[i].Position != i+1 || v[i].Path != imgs[i].Path || v[i].State != want[i] {
			t.Fatalf("view[%d] = %+v, want position %d path %s state %s", i, v[i], i+1, imgs[i].Path, want[i])
		}
	}
}

func TestItemIDsWithGallery_OnlyItemsWithAnExtraPicture(t *testing.T) {
	ctx := context.Background()
	repo, id := galleryRepo(t)
	base := "/public/assets/items/" + id + "/"
	// only the primary picture: not a gallery
	if err := repo.ReplaceItemGallery(ctx, id, []data.GalleryImage{{Path: base + "thumb.png"}}); err != nil {
		t.Fatal(err)
	}
	got, err := repo.ItemIDsWithGallery(ctx, []string{id, "nope"})
	if err != nil || len(got) != 0 {
		t.Fatalf("one picture: got %v %v, want none", got, err)
	}
	if err := repo.ReplaceItemGallery(ctx, id, []data.GalleryImage{{Path: base + "thumb.png"}, {Path: base + "g-2-aaaaaaaaaaaaaaaa.jpg"}}); err != nil {
		t.Fatal(err)
	}
	got, err = repo.ItemIDsWithGallery(ctx, []string{id, "nope"})
	if err != nil || !got[id] || got["nope"] || len(got) != 1 {
		t.Fatalf("two pictures: got %v %v, want only %s", got, err, id)
	}
}
