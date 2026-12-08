package catalog

// Row-level out-of-band responses for catalog mutations (ut-docs#1363).
//
// Before this, every catalog mutation re-rendered and OOB-swapped the
// ENTIRE unbounded items table (4 whole-catalog queries + a full-table
// render per mutation — attaching one barcode paid all of it). Now each
// mutation's response carries only fragments for the ONE row it affects:
//
//   - an in-place row replacement  (hx-swap-oob="true" on #catalog-row-<id>)
//   - or a row insert              (hx-swap-oob="beforeend:#catalog-tbody")
//   - or a row removal             (hx-swap-oob="delete" on #catalog-row-<id>)
//   - plus the #catalog-empty-row placeholder when it must (dis)appear.
//
// The client requests all of these with a swap:none primary target, so the
// OOB fragments are the entire UI update. Templates live in
// web/ui/partials/catalog_row.html.
//
// Known accepted limitation: the empty-state placeholder's appear/disappear
// decision is made from THIS request's own before/after server state, not
// from what a given browser tab currently shows. Two tills viewing /catalog
// concurrently can drift out of sync on it (e.g. tab A loaded while the
// catalog was empty; tab B creates the first item; tab A then creates a
// second — A's own request sees another active item already exists, so it
// never clears its stale placeholder). Cosmetic, self-heals on reload; the
// old whole-table re-render self-healed this as a side effect, this
// protocol doesn't.
//
// ut-docs#1951: the list moved from a <table> to a card grid (one
// independent .btn-tile per item, no shared <thead>/column across rows),
// which retires the one case that used to need a whole-table re-render
// instead of a row fragment (ut-docs#1842's thumbnail-column toggle — see
// that card's own history for why it existed). Every card already renders
// its own thumbnail-or-color-or-blank slot unconditionally, the same way
// the sale-screen's product tiles (buttons.html) always have, so there is
// no shared header cell left for any mutation to need to add or remove.
// writeWholeTableOOB and the ShowThumbColumn/HasThumbnails/OOBSwap/
// colspan plumbing that only ever existed to drive it are gone with it.

import (
	"bytes"
	"html/template"
	"io"
	"net/http"
	"path/filepath"

	"github.com/universaltill/universal-till/internal/catalogtypes"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/ui"
)

// catalogRowVM is one catalog card's view model (catalog_row.html's dot).
// OOB false renders a plain card (the initial /catalog grid, and the
// insert fragment whose wrapper carries the swap directive); OOB true adds
// hx-swap-oob="true" for an in-place replacement of the existing
// #catalog-row-<id> element.
type catalogRowVM struct {
	Item     catalogtypes.ItemInput
	Barcodes []string
	Variants []data.VariantView
	OOB      bool
	// ImageURL is this item's real thumbnail path (item_images,
	// role=thumbnail), resolved by the caller — never guessed from the
	// item id (ut-docs#1842). Empty when the item has no thumbnail, in
	// which case the card falls back to its color tile, if any.
	ImageURL string
	// UpdatedAt is the item's updated_at when this card was rendered
	// (ut-docs#2817): the item editor copies it into base_updated_at, the
	// catalogue write-through's optimistic conflict base.
	UpdatedAt string
}

// TagsJSON is the item's tags (ut-docs#7870) as the JSON array the card's
// data-tags attribute carries: the item form's tag editor and the list's
// tag filter read it. "[]" for an item without tags.
func (v catalogRowVM) TagsJSON() string { return tagsJSON(v.Item.Tags) }

// buildCatalogRows assembles the initial grid's card view models from the
// whole-catalog listing maps — the one remaining place a full-list render
// is correct (the /catalog page's first paint).
//
// currentPrices (repo.ItemCurrentPrices, ut-docs#2314) overrides each item's
// Item.BasePrice with its CURRENT EFFECTIVE price — an active price_history
// row when one exists, else the same base_price — before it's handed to
// catalog_row.html. That template uses Item.BasePrice for both the visible
// tile-price AND the edit form's Price field (the client reads it off the
// row's data-price attribute, catalog.html's row-click handler); an item id
// missing from currentPrices (shouldn't happen for a row built from this
// same items slice, but ItemCurrentPrices' own contract allows it) leaves
// the item's raw base_price as configured, same fallback ItemCurrentPrices'
// own callers already use.
func buildCatalogRows(items []catalogtypes.ItemInput, barcodes map[string][]string, variants map[string][]data.VariantView, thumbnails, icons map[string]string, currentPrices map[string]int64, updatedAts map[string]string) []catalogRowVM {
	rows := make([]catalogRowVM, 0, len(items))
	for _, itm := range items {
		if price, ok := currentPrices[itm.ID]; ok {
			itm.BasePrice = price
		}
		rows = append(rows, catalogRowVM{
			Item: itm, Barcodes: barcodes[itm.ID], Variants: variants[itm.ID],
			ImageURL: ui.ItemThumb(thumbnails[itm.ID], icons[itm.ID]), UpdatedAt: updatedAts[itm.ID],
		})
	}
	return rows
}

// renderRowFragment renders one named template from catalog_row.html into
// w, buffered so a render failure can never truncate-corrupt a response
// that already carries earlier fragments.
func renderRowFragment(w io.Writer, r *http.Request, funcs template.FuncMap, name string, dot any) {
	var buf bytes.Buffer
	bw := newBufResponseWriter(&buf)
	httpx.RenderWith(files(
		filepath.Join("web", "ui", "partials", "catalog_row.html"),
	), funcs)(name, dot)(bw, r)
	_, _ = w.Write(buf.Bytes())
}

// writeCatalogRowOOB writes the OOB fragment(s) needed after a mutation on
// itemID: an updated/inserted card, and — only when the empty-state
// placeholder needs to appear or disappear — that card too. Callers that
// also render another primary response body (the variants panel) write
// this as an additional fragment alongside their own content; callers with
// no other primary content write ONLY this as the entire response body.
//
// insert selects the append mode for a newly created item; everything else
// is an in-place update. An item that is missing or inactive is answered
// with a card DELETE fragment instead (deactivation is how cards leave the
// grid), plus the empty-state placeholder append when no active item
// remains.
//
// NOTE on when a fragment is emitted at all: this is about matching each
// fragment to DOM reality, not dodging an htmx error — an OOB swap whose
// target selector matches nothing (oobSwap in the vendored htmx 1.9.12)
// takes its "no target" branch off `document.querySelectorAll(...)` being
// falsy, which it never is (an empty NodeList is truthy; only an invalid
// *selector* would throw), so that branch is dead code and an
// over-emitted delete is a silent no-op in this htmx version — verified
// live (double-deactivate: the console stays empty). The guards below
// exist anyway because "only emit what's true" is simpler to reason about
// than "emit unconditionally and rely on htmx to swallow the mismatch":
// the empty-state placeholder's append/delete are emitted only when the
// server can tell the placeholder is/isn't actually showing (no other
// active item exists / did exist), which is also just correct regardless
// of htmx's error behavior.
func writeCatalogRowOOB(w io.Writer, r *http.Request, repo *data.CatalogRepo, funcs template.FuncMap, itemID string, insert bool) error {
	ctx := r.Context()
	itm, ok, err := repo.GetItem(ctx, itemID)
	if err != nil {
		return err
	}
	if !ok || !itm.IsActive {
		if insert {
			// A brand-new item created inactive was never in the grid:
			// nothing to delete, nothing to update.
			return nil
		}
		renderRowFragment(w, r, funcs, "catalog_row_delete", itemID)
		hasActive, err := repo.HasActiveItems(ctx)
		if err != nil {
			return err
		}
		if !hasActive {
			renderRowFragment(w, r, funcs, "catalog_empty_row_append_oob", nil)
		}
		return nil
	}
	barcodes, err := repo.ItemBarcodesFor(ctx, itemID)
	if err != nil {
		return err
	}
	variants, err := repo.ItemVariantsFor(ctx, itemID)
	if err != nil {
		return err
	}
	thumbURL, err := repo.ItemThumbnailFor(ctx, itemID)
	if err != nil {
		return err
	}
	// ut-docs#3584: same icon fallback as buildCatalogRows.
	icon, err := repo.ItemIcon(ctx, itemID)
	if err != nil {
		return err
	}
	thumbURL = ui.ItemThumb(thumbURL, icon)
	// ut-docs#2314: same override buildCatalogRows applies at first paint —
	// the row this mutation just re-renders (including the just-saved
	// item's own row, so a save that changed the price reflects the
	// price_history-resolved value immediately, not the raw base_price it
	// still shows for one more render if this were skipped) must show the
	// CURRENT EFFECTIVE price, not raw base_price, in both its tile-price
	// and its data-price (the edit form's Price field source). Best-effort:
	// a lookup failure here falls back to the raw base_price GetItem
	// already returned, same as every other best-effort read in this file.
	if currentPrices, err := repo.ItemCurrentPrices(ctx, []string{itemID}); err == nil {
		if price, ok := currentPrices[itemID]; ok {
			itm.BasePrice = price
		}
	}
	// Best-effort like the price above: a missing stamp only means the
	// editor's next save falls back to this till's own copy.
	updatedAt, _, _ := repo.CatalogUpdatedAt(ctx, data.CatalogKindItem, itemID)
	// ut-docs#7870: the card carries the item's tags. A failed read leaves
	// the card without them (the form then shows none) and never drops the
	// card itself.
	if tags, err := repo.ItemTagsFor(ctx, itemID); err == nil {
		itm.Tags = tags
	}
	name := "catalog_row_update_oob"
	if insert {
		name = "catalog_row_insert_oob"
	}
	renderRowFragment(w, r, funcs, name, catalogRowVM{
		Item: itm, Barcodes: barcodes, Variants: variants, OOB: !insert,
		ImageURL: thumbURL, UpdatedAt: updatedAt,
	})
	if insert {
		otherActive, err := repo.HasOtherActiveItems(ctx, itemID)
		if err != nil {
			return err
		}
		if !otherActive {
			// First active item: the placeholder card is showing — clear it.
			renderRowFragment(w, r, funcs, "catalog_empty_row_delete", nil)
		}
	}
	return nil
}
