package galleryfetch

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestItemGalleryView_ReplicaReadsManifest(t *testing.T) {
	e := newEnv(t) // the item has NO item_images rows: a replica
	ctx := context.Background()
	dir := ItemDir(e.item)
	writeFile(t, filepath.Join(dir, "thumb.png"), "p")
	writeFile(t, filepath.Join(dir, "g-2-aaaaaaaaaaaaaaaa.jpg"), "x")
	writeFile(t, filepath.Join(dir, ManifestName), `{"v":1,"images":[{"file":"thumb.png","alt":"front"},{"file":"g-2-aaaaaaaaaaaaaaaa.jpg","alt":"back"},{"file":"g-3-bbbbbbbbbbbbbbbb.jpg","alt":"side"}]}`)
	g, err := View(ctx, e.repo, e.item, "")
	if err != nil || len(g.Images) != 3 {
		t.Fatalf("view %+v %v, want 3 pictures", g, err)
	}
	wantAlt := []string{"front", "back", "side"}
	wantState := []string{data.GalleryReady, data.GalleryReady, StateMissing}
	for i, im := range g.Images {
		if im.Alt != wantAlt[i] || im.State != wantState[i] || im.Position != i+1 {
			t.Fatalf("image %d = %+v, want alt %s state %s", i, im, wantAlt[i], wantState[i])
		}
	}
	// invalid JSON: the primary alone, no error
	writeFile(t, filepath.Join(dir, ManifestName), `{not json`)
	g, err = View(ctx, e.repo, e.item, "")
	if err != nil || len(g.Images) != 1 || g.Images[0].Path != URL(e.item, "thumb.png") {
		t.Fatalf("invalid manifest: %+v %v, want the primary only", g, err)
	}
	// a manifest naming a path outside the tree is not trusted
	writeFile(t, filepath.Join(dir, ManifestName), `{"v":1,"images":[{"file":"../../x.jpg"}]}`)
	if _, ok := ReadManifest(e.item); ok {
		t.Fatal("a manifest with an unsafe file name must be refused")
	}
}

func TestItemGalleryView_MainReadsRowsAndEvictedWhenFileGone(t *testing.T) {
	e := newEnv(t)
	urls := e.queue(t, 3)
	ctx := context.Background()
	writeFile(t, filepath.Join(ItemDir(e.item), "thumb.png"), "p")
	dp, _ := DiskPath(urls[0])
	writeFile(t, dp, "x")
	_ = e.repo.SetGalleryState(ctx, urls[0], data.GalleryReady, 1, 0, 1)
	_ = e.repo.SetGalleryState(ctx, urls[1], data.GalleryReady, 1, 0, 1) // ready, but the file is gone
	g, _ := View(ctx, e.repo, e.item, "")
	want := []string{data.GalleryReady, data.GalleryReady, data.GalleryEvicted}
	for i, im := range g.Images {
		if im.State != want[i] {
			t.Fatalf("image %d state %s, want %s", i+1, im.State, want[i])
		}
	}
}

func TestRefreshManifest_RoundTripAndLonePrimaryHasNone(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.queue(t, 3)
	if err := RefreshManifest(ctx, e.repo, e.item); err != nil {
		t.Fatal(err)
	}
	m, ok := ReadManifest(e.item)
	if !ok || len(m.Images) != 3 || m.Images[0].File != "thumb.png" || m.Images[1].Alt != "" {
		t.Fatalf("manifest %+v %v, want 3 images starting with thumb.png", m, ok)
	}
	_ = e.repo.ReplaceItemGallery(ctx, e.item, []data.GalleryImage{{Path: URL(e.item, "thumb.png")}})
	if err := RefreshManifest(ctx, e.repo, e.item); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadManifest(e.item); ok {
		t.Fatal("a lone primary needs no gallery.json")
	}
}
