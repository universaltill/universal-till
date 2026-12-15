package pages

import (
	"context"
	"sync"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/galleryfetch"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// StartGalleryFetch wires the gallery fetcher (ut-docs#7101, ADR-0218) and
// starts its background loop: it downloads the extra pictures of item
// galleries one at a time, keeps them in a disk budget and switches itself off
// below a memory or disk floor. d.GalleryFetcher is set before this returns
// (the cloud-sync hook nudges it); the loop is joined by app.Run's drain and is
// skipped on the public demo till like every network service. A replica has no
// pending pictures (its files arrive over the asset sync), so its loop idles.
func StartGalleryFetch(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	cfg := d.Cfg
	d.GalleryFetcher = galleryfetch.New(data.NewCatalogRepo(d.Db),
		func(c context.Context, sha string) ([]byte, error) { return cloudsync.FetchGalleryImage(c, cfg, sha) },
		cloudsync.IsImageUnreachable)
	f := d.GalleryFetcher
	netaccess.StartService("gallery image fetch", func() {
		wg.Add(1)
		go func() {
			defer logging.RecoverAndLog("pages.galleryFetch")
			defer wg.Done()
			f.Run(ctx)
		}()
	})
}
