// Package notifytest is test support for internal/notify: it registers
// throwaway "test." kinds. Import it only from _test.go files.
package notifytest

import (
	"testing"

	"github.com/universaltill/universal-till/internal/notify"
)

// Register adds a test kind for the life of the test.
func Register(t testing.TB, k notify.Kind) {
	t.Helper()
	remove := notify.RegisterForTest(k)
	t.Cleanup(remove)
}
