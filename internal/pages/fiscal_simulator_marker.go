//go:build tsecryptovision && tsesim

package pages

import (
	"encoding/hex"
	"strings"

	"github.com/universaltill/universal-till/internal/fiscal/tse/sim"
)

// The card reports its serial as 16 bytes on the status page and 32 on a
// signature; both start with the first 16 bytes of the marker.
var simSerialPrefix = hex.EncodeToString([]byte(sim.Marker)[:16])

// isSimulatorSerial reports that a signature came from the dev-build card
// simulator, so every page and receipt that shows it can say so in words (its
// signatures are never fiscal signatures, ADR-0229 Decision 6).
func isSimulatorSerial(serial string) bool {
	return strings.HasPrefix(strings.ToLower(serial), simSerialPrefix)
}
