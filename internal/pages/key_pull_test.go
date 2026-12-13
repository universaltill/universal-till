package pages

import (
	"testing"

	"github.com/universaltill/universal-till/internal/keypull"
)

func TestKeyPullChip_QuietWithoutAClientAndForQuietStatuses(t *testing.T) {
	activeKeyPull.Store(nil)
	if got := keyPullChip("p", "k", "en"); got != "" {
		t.Fatalf("chip without a client = %q", got)
	}
	kickKeyPullOnDecline("no_secret_key") // must not panic with no client
	c := keypull.New(keypull.Config{})
	activeKeyPull.Store(c)
	defer activeKeyPull.Store(nil)
	if got := keyPullChip("p", "k", "en"); got != "" {
		t.Fatalf("chip with nothing happened = %q", got)
	}
}

func TestKickKeyPullOnDecline_OnlyForAMissingKey(t *testing.T) {
	activeKeyPull.Store(nil)
	kickKeyPullOnDecline("reader_busy") // no client, other code: nothing to do
}
