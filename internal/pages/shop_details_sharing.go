package pages

import (
	"context"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// sharingResult is what shopDetailsSetSharing did.
type sharingResult struct {
	Prev     string              // the stored state before ("", "on", "off")
	Sharing  string              // the stored state after
	Changed  bool                // anything was written
	Withdraw bool                // shared details were on and are now off
	Details  shopdetails.Details // read-only, for the audit field names
}

// shopDetailsSetSharing writes ONLY the sharing decision (ut-docs#7716, legal
// s.4.3): the tick on the notice-read screen acts on its own, at once, with
// no other field validated (an invalid stored city does not block an
// objection) and no Save button. An untick is always stored, also with no
// details entered and no earlier decision (state "" -> "off"), so the box
// does not come back ticked. A re-tick is the shop's own act. Nothing else
// ever writes "on" or re-ticks a box the shop unticked.
func shopDetailsSetSharing(ctx context.Context, d *common.Deps, elev elevationCheck, share bool, now time.Time) (sharingResult, error) {
	get := func(k string) string { v, _, _ := d.Settings.Get(ctx, k); return strings.TrimSpace(v) }
	res := sharingResult{Prev: get(shopdetails.KeySharing), Details: shopdetails.Load(get)}
	res.Sharing = shopdetails.SharingOff
	if share {
		res.Sharing = shopdetails.SharingOn
	}
	if res.Prev == res.Sharing {
		return res, nil // already so: nothing to write
	}
	kv := map[string]string{
		shopdetails.KeySharing:       res.Sharing,
		shopdetails.KeyNoticeVersion: shopdetails.NoticeVersion,
		shopdetails.KeyChangedAt:     now.UTC().Format(time.RFC3339),
	}
	clearCloudAnswer(kv)
	res.Withdraw = res.Prev == shopdetails.SharingOn && !share
	if res.Withdraw {
		kv[shopdetails.KeyWithdrawPending] = "true"
	} else if share {
		kv[shopdetails.KeyWithdrawPending] = ""
	}
	if err := saveShopSettings(ctx, d, elev, kv); err != nil {
		return res, err
	}
	res.Changed = true
	return res, nil
}
