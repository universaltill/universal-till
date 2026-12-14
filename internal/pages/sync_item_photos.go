package pages

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/imaging"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/catalog"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// LAN sync: an item photo taken on an additional till (owner 2026-12-13).
// The replica stores the photo locally at once (it shows there straight away)
// and queues it (item_photo_outbox); the push tick sends it here, to the main
// till, which stores it through the same path as its own upload
// (catalog.StoreItemPhoto -> SetItemPhoto). The photo then reaches every till,
// the sender included, the usual way: the thumbnail row travels in the admin
// bundle and the file over /api/sync/assets. Offline the photo simply waits.
// Same wire rules as /api/sync/plugin-records: per-till bearer, a replaced
// main refuses, a joined till is not where photos land.

// itemPhotoMaxBody caps one POST (mirrors auth.exemptBodyOverrides). A
// prepared thumbnail is far smaller; this only bounds a hostile sender.
const itemPhotoMaxBody = 4 << 20

// itemPhotosPerTick caps photos sent per push tick.
const itemPhotosPerTick = 5

// registerSyncItemPhotos mounts the main-till receiver.
func registerSyncItemPhotos(mux *http.ServeMux, d *common.Deps) {
	tills := data.NewTillsRepo(d.Db)
	repo := data.NewCatalogRepo(d.Db)
	reply := func(w http.ResponseWriter, status int, errCode string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": errCode})
	}
	mux.HandleFunc("POST /api/sync/item-photo", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := syncTill(w, r, tills); !ok {
			reply(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if refuseIfReplaced(w, r, d) {
			return
		}
		replica, err := data.NewSettingsRepo(d.Db).IsReplica(r.Context())
		if err != nil {
			common.LocalizedError(w, r, http.StatusInternalServerError, "sync.error.apply_failed")
			return
		}
		if replica {
			reply(w, http.StatusForbidden, "not_main")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, itemPhotoMaxBody)
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			reply(w, http.StatusBadRequest, "bad_upload")
			return
		}
		itemID := strings.TrimSpace(r.Form.Get("item_id"))
		if itemID == "" || strings.ContainsAny(itemID, "/\\.") {
			reply(w, http.StatusBadRequest, "bad_item")
			return
		}
		if ok, err := repo.ItemExists(r.Context(), itemID); err != nil || !ok {
			reply(w, http.StatusNotFound, "item_not_found")
			return
		}
		file, _, err := r.FormFile("image")
		if err != nil {
			reply(w, http.StatusBadRequest, "bad_upload")
			return
		}
		defer file.Close()
		raw, err := io.ReadAll(io.LimitReader(file, itemPhotoMaxBody))
		if err != nil {
			reply(w, http.StatusBadRequest, "bad_upload")
			return
		}
		img, err := imaging.PrepareThumb(raw)
		if err != nil {
			reply(w, http.StatusBadRequest, "bad_image")
			return
		}
		if err := catalog.StoreItemPhoto(r.Context(), repo, itemID, img); err != nil {
			logging.L().Errorf("item photo from a till: store %s: %v", itemID, err)
			reply(w, http.StatusInternalServerError, "store_failed")
			return
		}
		catalog.RefreshBasketPhoto(r.Context(), d, repo, itemID)
		d.NudgeLink(fleetlink.ScopeAdmin)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"item_id": itemID}, "error": nil})
	})
}

// syncPushItemPhotos is the replica's step of syncPushTick: send queued
// photos to the main till. It reports true when this till turned out to be
// promoted mid-step, so the tick stops. 401/403/404/409/5xx/network keep the
// row for the next tick; 400/413 (the main refused the file itself) and 404
// for an item the main no longer has drop it, because retrying cannot help.
func syncPushItemPhotos(ctx context.Context, d *common.Deps, client *http.Client, primary, bearer string) bool {
	repo := data.NewItemPhotoOutboxRepo(d.Db)
	due, err := repo.List(ctx, itemPhotosPerTick)
	if err != nil {
		logging.L().Errorf("item photos: read outbox: %v", err)
		return false
	}
	for _, q := range due {
		if !stillReplica(ctx, d) {
			promotedMidPush()
			return true
		}
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("item_id", q.ItemID)
		fw, err := mw.CreateFormFile("image", "thumb.png")
		if err != nil {
			return false
		}
		_, _ = fw.Write(q.PNG)
		_ = mw.Close()
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		req, err := http.NewRequestWithContext(cctx, http.MethodPost, strings.TrimSuffix(primary, "/")+"/api/sync/item-photo", &body)
		if err != nil {
			cancel()
			return false
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			logging.L().Infof("item photos push: main till unreachable (%v) - will retry", err)
			repo.Failed(ctx, q.ItemID)
			return false
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		cancel()
		switch resp.StatusCode {
		case http.StatusOK, http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusNotFound:
			// 404 here is "item_not_found" (the route exists on this main);
			// an older main without the route also answers 404, which would
			// drop a photo it could not take. Tell them apart by version:
			// a main that has the route answers the JSON error body; keep it
			// simple and treat 404 as retry-for-now only when the route is
			// missing, i.e. when the answer is not our envelope.
			if resp.StatusCode == http.StatusNotFound && resp.Header.Get("Content-Type") != "application/json" {
				repo.Failed(ctx, q.ItemID)
				return false
			}
			if err := repo.Delete(ctx, q.ItemID, q.CreatedAt); err != nil {
				logging.L().Warnf("item photos: delete sent row: %v", err)
			}
			if resp.StatusCode == http.StatusOK {
				logging.L().Infof("sync push: item photo for %s delivered to the main till", q.ItemID)
			} else {
				logging.L().Warnf("sync push: main till refused the photo of %s (%s) - dropped", q.ItemID, resp.Status)
			}
		default:
			logging.L().Warnf("item photos push: %s - will retry", resp.Status)
			repo.Failed(ctx, q.ItemID)
			return false
		}
	}
	if len(due) > 0 {
		if err := recordPushIfReplica(ctx, d, time.Now(), nil); err != nil && err == data.ErrNotReplica {
			return true
		}
		// Bring the main's row and file back without waiting for the 5 min floor.
		d.RequestSyncPull()
	}
	return false
}
