package pages

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// save_promotion / delete_promotion from my. (ADR-0273, ADR-0255 class 3b):
// the main till applies a change request through the same repo calls and the
// same value rules as its own Promotions page (percent in basis points up to
// 100%, dates as calendar days with the end date inclusive, the customer
// binding must exist). The next promotions upload carries the new rev back.
// Audited under the "system" actor like every cloud directive.

func cloudSavePromotion(ctx context.Context, d *common.Deps, p cloudsync.PromotionDirective) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	startsAt, ok := parsePromoDate(p.StartsAt)
	if !ok {
		return "", errors.New("starts_at must be a date like 2026-12-31")
	}
	endsAt, ok := parsePromoDate(p.EndsAt)
	if !ok {
		return "", errors.New("ends_at must be a date like 2026-12-31")
	}
	if startsAt != "" && endsAt != "" && endsAt < startsAt {
		return "", errors.New("ends_at is before starts_at")
	}
	in := data.PromotionInput{
		Type: p.Type, Value: p.Value, Description: strings.TrimSpace(p.Description),
		StartsAt: startsAt, EndsAt: endsAtInclusive(endsAt), KeepCustomer: p.Customer == nil,
	}
	if p.Customer != nil {
		in.CustomerID = strings.TrimSpace(*p.Customer)
	}
	repo := data.NewPOSRepo(d.Db)
	code := strings.TrimSpace(p.Code)
	action := "cloud_promotion_edit"
	changes, err := repo.UpdatePromotion(ctx, code, in)
	switch {
	case err == nil:
		_ = changes
	case errors.Is(err, data.ErrPromotionNotFound):
		action = "cloud_promotion_create"
		in.KeepCustomer = false
		if err := repo.CreatePromotion(ctx, code, in); err != nil {
			return "", promotionDirectiveErr(err)
		}
	default:
		return "", promotionDirectiveErr(err)
	}
	if err := repo.SetPromotionActive(ctx, code, p.IsActive); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "promotion", code, action, map[string]any{"active": p.IsActive})
	return fmt.Sprintf("promotion %s saved", code), nil
}

func cloudDeletePromotion(ctx context.Context, d *common.Deps, code string) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	code = strings.TrimSpace(code)
	if err := data.NewPOSRepo(d.Db).SetPromotionActive(ctx, code, false); err != nil {
		return "", errors.New("promotion not found")
	}
	auditCloudDirective(ctx, d, "promotion", code, "cloud_promotion_deactivate", nil)
	return fmt.Sprintf("promotion %s deactivated", code), nil
}

func promotionDirectiveErr(err error) error {
	switch {
	case errors.Is(err, data.ErrPromotionCustomerUnknown):
		return errors.New("the customer this promotion is for does not exist on the till")
	case errors.Is(err, data.ErrPromotionCodeExists):
		return errors.New("a promotion with this code already exists")
	}
	return err
}
