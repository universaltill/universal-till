package pages

import (
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paybroker"
)

// Core knows no provider: the broker asks the installed payment plugins
// (wireCredentialGate). Tests that never boot the app need a source; "stripe"
// is only a fixture name here.
func testProviderSource(p string) bool { return p == "stripe" }

func init() {
	paybroker.SetProviderSource(testProviderSource)
	// Init must not replace the fixture source with one bound to its own DB.
	bootWireProviderSource = func(*common.Deps) {}
}
