package notify

import (
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/clock"
)

// The Service's default clock is internal/clock's (review 2026-12-01, Dev fix
// pass 3): the cloud pull stamps and expires cloud rows with clock.Now, which
// the docs-shots run pins (UT_DOCS_SHOTS_NOW). A Service on time.Now saw
// every pinned cloud row as expired, so the centre listed nothing while the
// strip (on clock.Now) still showed one.
func TestNewService_DefaultClockIsTheTillClock(t *testing.T) {
	s := NewService(nil, nil)
	if got, want := reflect.ValueOf(s.now).Pointer(), reflect.ValueOf(clock.Now).Pointer(); got != want {
		t.Fatal("NewService must default its clock to clock.Now (pinned by docs-shots), not time.Now")
	}
}
