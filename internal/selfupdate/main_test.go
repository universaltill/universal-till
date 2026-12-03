package selfupdate

import (
	"os"
	"testing"
	"time"
)

// TestMain shrinks the retry policy (ut-docs#7793) so the many tests that
// reach a retried request (a 502, a 503 signature answer, …) stay fast.
// A test that needs other numbers sets fetchPolicy itself and restores it.
func TestMain(m *testing.M) {
	fetchPolicy = retryPolicy{
		firstWait:     time.Millisecond,
		maxWait:       5 * time.Millisecond,
		window:        2 * time.Second,
		maxIdleTries:  3,
		maxTotalTries: 10,
		stall:         300 * time.Millisecond,
	}
	os.Exit(m.Run())
}
