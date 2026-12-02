//go:build !(tsecryptovision && tsesim)

package pages

import (
	"net/http"

	"github.com/universaltill/universal-till/internal/pages/common"
)

// No simulator in this build: no control endpoint exists.
func registerSimulatorControl(*http.ServeMux, *common.Deps) {}
