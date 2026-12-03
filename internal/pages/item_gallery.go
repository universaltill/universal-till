package pages

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/galleryfetch"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/itemimages"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7101 (ADR-0218): the picture gallery viewer. Read-only and open to
// every signed-in operator, a cashier included (viewing is not editing: no
// edit control is rendered and no mutating route exists; the pictures are
// edited on my.universaltill.com). It reads from disk and the database only,
// so it works offline; a picture that is not on this till yet shows as a text
// tile and is fetched in the background, never on the sale path.

// igSlide is one picture of the viewer. State is data.Gallery* or
// galleryfetch.StateMissing.
type igSlide struct {
	Item, Variant string
	N, Total      int
	URL, Alt      string
	State         string
	Ready         bool // the file can be shown
	Wait          bool // keep asking until it is downloaded
	Paused        bool // pending, but the cache is off (low disk or memory): nothing is downloading
	CanFetch      bool // evicted: ask for it once, as it is looked at
	CanRetry      bool // failed: offer Try again
}

type igView struct {
	Item, Variant, Name string
	Total               int
	Slides              []igSlide
	Frame               bool
	VariantFallback     bool
}

func parseGalleryTarget(r *http.Request) (item, variant string, ok bool) {
	q := r.URL.Query()
	item, variant = q.Get("item"), q.Get("variant")
	if !itemimages.ValidID(item) {
		return "", "", false
	}
	if variant != "" && !itemimages.ValidID(variant) {
		return "", "", false
	}
	return item, variant, true
}

// galleryName is the alt-text fallback: the item's name, or item and variant.
func galleryName(r *http.Request, repo *data.CatalogRepo, item, variant string) string {
	if variant != "" {
		if l, ok, err := repo.GetVariantLabel(r.Context(), variant); err == nil && ok {
			return l.Name
		}
	}
	if l, ok, err := repo.GetItemLabel(r.Context(), item); err == nil && ok {
		return l.Name
	}
	return ""
}

func slideFor(g galleryfetch.Gallery, name, item, variant string, i int, fetcherOK, paused bool) igSlide {
	v := g.Images[i]
	alt := strings.TrimSpace(v.Alt)
	if alt == "" {
		alt = name
	}
	s := igSlide{Item: item, Variant: variant, N: i + 1, Total: len(g.Images), URL: v.Path, Alt: alt, State: v.State}
	s.Ready = v.State == data.GalleryReady
	s.Wait = v.State == data.GalleryPending
	s.Paused = s.Wait && paused
	s.CanFetch = v.State == data.GalleryEvicted && fetcherOK
	s.CanRetry = v.State == data.GalleryFailed && fetcherOK
	return s
}

// galleryPaused: the cache is off (low disk or memory), so a pending picture
// is not downloading and its tile must say so.
func galleryPaused(d *common.Deps) bool {
	return d.GalleryFetcher != nil && d.GalleryFetcher.Status().Reason != ""
}

func buildGalleryView(r *http.Request, d *common.Deps, repo *data.CatalogRepo, item, variant string) (igView, error) {
	g, err := galleryfetch.View(r.Context(), repo, item, variant)
	if err != nil {
		return igView{}, err
	}
	name := galleryName(r, repo, item, variant)
	v := igView{Item: item, Variant: variant, Name: name, Total: len(g.Images), VariantFallback: g.VariantFallback}
	for i := range g.Images {
		v.Slides = append(v.Slides, slideFor(g, name, item, variant, i, d.GalleryFetcher != nil, galleryPaused(d)))
		if d.GalleryFetcher != nil && g.Images[i].State == data.GalleryReady {
			if _, _, ok := galleryfetch.SplitURL(g.Images[i].Path); ok {
				d.GalleryFetcher.Touch(r.Context(), g.Images[i].Path)
			}
		}
	}
	return v, nil
}

func registerItemGallery(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewCatalogRepo(d.Db)

	// GET /ui/item-gallery?item=<id>[&variant=<id>][&frame=1]: the viewer.
	mux.HandleFunc("GET /ui/item-gallery", func(w http.ResponseWriter, r *http.Request) {
		item, variant, ok := parseGalleryTarget(r)
		if !ok {
			httpx.RenderError(w, r, http.StatusBadRequest, "common.error.server", nil)
			return
		}
		v, err := buildGalleryView(r, d, repo, item, variant)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", nil)
			return
		}
		v.Frame = r.URL.Query().Get("frame") == "1"
		httpx.RenderPartial("ui/partials/item_gallery.html", v)(w, r)
	})

	// askAgain false: the answer to a fetch ask that queued nothing. Its slide
	// must not carry the evicted tile's hx-trigger "load" ask, or the swap
	// fires it again at once: a request loop (reviewer finding, ut-docs#7101).
	slide := func(w http.ResponseWriter, r *http.Request, item, variant string, n int, askAgain bool) {
		g, err := galleryfetch.View(r.Context(), repo, item, variant)
		if err != nil || n < 1 || n > len(g.Images) {
			http.NotFound(w, r)
			return
		}
		s := slideFor(g, galleryName(r, repo, item, variant), item, variant, n-1, d.GalleryFetcher != nil, galleryPaused(d))
		if !askAgain {
			s.CanFetch = false
		}
		httpx.RenderPartial("ui/partials/item_gallery_slide.html", s)(w, r)
	}

	// GET /ui/item-gallery/slide?item&variant&n: one slide, polled while a
	// picture downloads (the slide swaps itself, the scroll position stays).
	mux.HandleFunc("GET /ui/item-gallery/slide", func(w http.ResponseWriter, r *http.Request) {
		item, variant, ok := parseGalleryTarget(r)
		n, err := strconv.Atoi(r.URL.Query().Get("n"))
		if !ok || err != nil {
			http.NotFound(w, r)
			return
		}
		slide(w, r, item, variant, n, true)
	})

	// POST /ui/item-gallery/fetch?item&variant&n: ask for an evicted or failed
	// picture again. Cache maintenance only: it changes no catalogue data and
	// only re-downloads a picture a directive already listed, at most once per
	// picture per 30 s, so any signed-in operator may trigger it.
	mux.HandleFunc("POST /ui/item-gallery/fetch", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		item, variant, ok := parseGalleryTarget(r)
		n, err := strconv.Atoi(r.URL.Query().Get("n"))
		if !ok || err != nil {
			http.NotFound(w, r)
			return
		}
		queued := false
		if g, gerr := galleryfetch.View(r.Context(), repo, item, variant); gerr == nil && n >= 1 && n <= len(g.Images) && d.GalleryFetcher != nil {
			if st := g.Images[n-1].State; st == data.GalleryEvicted || st == data.GalleryFailed {
				queued = d.GalleryFetcher.Request(r.Context(), g.Images[n-1].Path)
			}
		}
		slide(w, r, item, variant, n, queued)
	})
}
