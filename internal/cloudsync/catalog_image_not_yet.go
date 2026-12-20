package cloudsync

import (
	"errors"
	"sync"
	"time"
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

var (
	// notYetSeen maps a directive id to when this process first saw its row missing.
	notYetSeen sync.Map
	notYetNow  = time.Now
)

// notYetWaits reports whether the directive with this id still waits for its
// row; the first call starts its clock.
func notYetWaits(id string) bool {
	now := notYetNow()
	first, _ := notYetSeen.LoadOrStore(id, now)
	if now.Sub(first.(time.Time)) < notYetGrace {
		return true
	}
	notYetSeen.Delete(id)
	return false
}
