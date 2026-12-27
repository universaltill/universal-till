package pages

import (
	"context"
	"errors"
	"strconv"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/ui"
)

// Quick buttons and missing SKUs from my. (ut-docs#8963). Both use the store
// calls behind the Designer's and the catalogue page's own buttons.

const (
	sellScreenItemGone = "sell_screen.error.item_not_found"
	sellScreenInvalid  = "sell_screen.error.invalid"

	modifierGroupInUse = "modifier_group.error.in_use"
)

// cloudSetSellScreen applies set_sell_screen {item_id, state}: "visible" puts
// the item among the quick buttons, "hidden" takes it off and keeps its place,
// "removed" takes it off for good. The item stays in the catalogue and sells
// by scan and search in every state.
func cloudSetSellScreen(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	id, ok1 := p.Str("item_id")
	state, ok2 := p.Str("state")
	if !ok1 || !ok2 || id == nil || state == nil {
		return "", &cloudsync.ReasonError{Key: sellScreenInvalid, Message: "the quick button change has the wrong form"}
	}
	store := cloudButtonStore(d)
	var err error
	switch *state {
	case "hidden":
		err = store.Hide(ctx, *id)
	case "removed":
		err = store.RemoveFromQuickButtons(ctx, *id)
	case "visible":
		err = showOnSaleScreen(ctx, d, store, *id)
	default:
		return "", &cloudsync.ReasonError{Key: sellScreenInvalid, Message: "the quick button change has the wrong form"}
	}
	if errors.Is(err, data.ErrItemNotFound) {
		return "", &cloudsync.ReasonError{Key: sellScreenItemGone, Message: "this till has no such active item"}
	}
	if err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "item", *id, "cloud_sell_screen_set", map[string]any{"state": *state, "via": "cloud"})
	return "", nil
}

// showOnSaleScreen puts an item back: a hidden one in its own place, a removed
// one as a new button at the end, as adding it from the Designer's search does.
func showOnSaleScreen(ctx context.Context, d *common.Deps, store *ui.ButtonStore, id string) error {
	repo := data.NewCatalogRepo(d.Db)
	_, removed, err := repo.SellScreenStates(ctx)
	if err != nil {
		return err
	}
	if !removed[id] {
		return store.Unhide(ctx, id)
	}
	it, found, err := repo.GetItem(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return data.ErrItemNotFound
	}
	codes, err := repo.ItemBarcodesFor(ctx, id)
	if err != nil {
		return err
	}
	code := it.SKU
	if len(codes) > 0 {
		code = codes[0]
	}
	return store.Add(ui.Button{Label: it.Name, Code: code, ItemID: id})
}

// cloudGenerateMissingSKUs applies generate_missing_skus: every item without
// an SKU gets one, no existing SKU changes. Answers how many it gave.
func cloudGenerateMissingSKUs(ctx context.Context, d *common.Deps, _ cloudsync.ShopSetupPayload) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	assigned, err := data.NewCatalogRepo(d.Db).BackfillMissingItemSKUs(ctx)
	if err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "items", "-", "cloud_missing_skus_generated", map[string]any{"count": len(assigned), "via": "cloud"})
	return strconv.Itoa(len(assigned)), nil
}
