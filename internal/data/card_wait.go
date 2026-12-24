package data

import (
	"strconv"
	"strings"
	"time"
)

// How long the card machine may wait for the customer (ut-docs#8740).
//
// The shop chooses whole minutes of customer time: 2, 3 or 4, default 4.
// The setting reaches only a payment entry that declares its own authorize
// wait (plugins.AuthorizeWaitFromConfig); every other card payment keeps the
// ordinary deadline. It names no provider.
const (
	// CardWaitMinutesKey is the shop-wide settings key.
	CardWaitMinutesKey = "payments.card_wait_minutes"

	CardWaitMinutesMin     = 2
	CardWaitMinutesMax     = 4
	CardWaitMinutesDefault = 4

	// CardWaitCloseMargin is added to the customer's minutes to make the
	// authorize call's deadline. The plugin spends it at the end: it asks the
	// provider to cancel and keeps reading until the provider confirms, so a
	// payment that ran out of time ends as "nothing was charged" and not as
	// "may have been charged". Never shrink it; the longest wait
	// (4 min + margin = 285 s) stays inside plugins.AuthorizeWaitMax.
	CardWaitCloseMargin = 45 * time.Second
)

// CardWaitMinutes reads the stored setting. A missing or invalid value (not a
// whole number, or outside 2..4) is the default: a payment never fails
// because of this setting.
func CardWaitMinutes(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < CardWaitMinutesMin || n > CardWaitMinutesMax {
		return CardWaitMinutesDefault
	}
	return n
}

// CardWait is the authorize deadline the stored setting grants: the
// customer's minutes plus CardWaitCloseMargin (165 s, 225 s or 285 s).
func CardWait(raw string) time.Duration {
	return time.Duration(CardWaitMinutes(raw))*time.Minute + CardWaitCloseMargin
}
