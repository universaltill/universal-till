package cloudsync

import (
	"context"
	"errors"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// A set_catalog_image can reach the till before the catalogue row it is about:
// tick applies the directives first and pulls the catalogue after them, and a
// gallery imported from a sales channel is queued by the cloud in the same
// moment as its item. "Not on this till" is then a state that passes, not a
// refusal: the directive stays pending (statusRetry, nothing stored or posted)
// and the next tick, after the pull, finds the item. Without this the cloud
// recorded the failure, never queued the gallery again, and the till never got
// the pictures of a freshly imported item.

// ErrNotOnTillYet is what a hook wraps (NotOnTillYet) when the item, category
// or variant a directive names has not been pulled yet.
var ErrNotOnTillYet = errors.New("not on this till yet")

type notOnTillYetError struct{ msg string }

func (e *notOnTillYetError) Error() string        { return e.msg }
func (e *notOnTillYetError) Is(target error) bool { return target == ErrNotOnTillYet }

// NotOnTillYet is an error with text msg that satisfies errors.Is(ErrNotOnTillYet).
func NotOnTillYet(msg string) error { return &notOnTillYetError{msg: msg} }

// notYetGrace is how long a directive may wait for its row. Past it the apply
// fails for good: a row that never comes (deleted at the cloud meanwhile) must
// not stay pending, because pending set_catalog_image directives count against
// the cloud's ceiling for queuing more.
const notYetGrace = 24 * time.Hour

// statusNotYet is apply's answer for a set_catalog_image whose row is not on
// this till yet. It never leaves this package: handleGenericDirective turns it
// into statusRetry inside the grace window and "failed" past it.
const statusNotYet = "not_yet"

// NotYetWaitPrefix keys the persisted first-seen time of a waiting directive
// (settings key + directive id, RFC 3339 UTC). It is on the database, not in
// memory, so a till that restarts more often than every 24 h (nightly kiosk
// reboot, update, power cut) still reaches the end of the grace (review 1220
// S2). This till's own bookkeeping: data.PerTillSettingPrefixes keeps it off
// the LAN.
const NotYetWaitPrefix = data.DirectiveWaitSettingPrefix

// notYetForget drops a mark the cloud stopped delivering (it withdrew the
// directive while it waited): older than this, nobody will ask for it again.
const notYetForget = 7 * 24 * time.Hour

var notYetNow = time.Now

// resolveNotYet settles a set_catalog_image apply status: a waiting directive
// stays pending (statusRetry) until notYetGrace after the first time any
// process on this till saw its row missing, then fails for good. Any other
// outcome clears the mark.
func resolveNotYet(ctx context.Context, settings *data.SettingsRepo, d directive, status string) string {
	if d.Type != "set_catalog_image" {
		return status
	}
	key := NotYetWaitPrefix + d.ID
	if status != statusNotYet {
		if err := settings.Delete(ctx, key); err != nil {
			logging.L().Warnf("cloudsync: directive %s: clear its wait mark: %v", d.ID, err)
		}
		return status
	}
	now := notYetNow().UTC()
	stamp := now.Format(time.RFC3339Nano)
	v, err := settings.GetOrCreate(ctx, key, stamp)
	if err != nil {
		// Nothing persisted: wait this tick, the next one tries again.
		logging.L().Warnf("cloudsync: directive %s: store its wait mark: %v", d.ID, err)
		return statusRetry
	}
	first, perr := time.Parse(time.RFC3339Nano, v)
	if perr != nil {
		first = now
		_ = settings.Set(ctx, key, stamp)
	}
	forgetStaleNotYet(ctx, settings, now)
	if now.Sub(first) < notYetGrace {
		return statusRetry
	}
	if err := settings.Delete(ctx, key); err != nil {
		logging.L().Warnf("cloudsync: directive %s: clear its wait mark: %v", d.ID, err)
	}
	return "failed"
}

// forgetStaleNotYet deletes marks of directives the cloud no longer delivers.
func forgetStaleNotYet(ctx context.Context, settings *data.SettingsRepo, now time.Time) {
	marks, err := settings.GetByPrefix(ctx, NotYetWaitPrefix)
	if err != nil {
		return
	}
	for k, v := range marks {
		if t, perr := time.Parse(time.RFC3339Nano, v); perr == nil && now.Sub(t) < notYetForget {
			continue
		}
		_ = settings.Delete(ctx, k)
	}
}
