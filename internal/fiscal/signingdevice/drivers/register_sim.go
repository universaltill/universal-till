//go:build tsecryptovision && tsesim

package drivers

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
	"github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision" // core-neutral:allow ADR-0229 dev/test build only (tsesim)
	"github.com/universaltill/universal-till/internal/fiscal/tse/sim"
)

var simSeq atomic.Uint32

var lastCard atomic.Pointer[sim.Card]

// LastSimCard is the card the most recent "simulator" factory call built. It
// is the control handle tests use (RemoveCard, FillStorage, ...); nothing in
// the product reads it.
func LastSimCard() *sim.Card { return lastCard.Load() }

func init() {
	signingdevice.Register("simulator", func(signingdevice.Settings) (tse.Device, signingdevice.VolumeLocator, error) {
		// The till's own live-mode reading (tse.SetLiveProbe, registered by
		// the boot wiring) is what refuses a live shop. With no probe
		// registered the simulator is refused: fail closed.
		live := func() bool { return !tse.LiveProbeSet() }
		clk := sim.NewClock()
		card, err := sim.New(sim.Options{LiveMode: live, Clock: clk})
		if err != nil {
			return nil, nil, err
		}
		lastCard.Store(card)
		drv := cryptovision.New(cryptovision.Config{Opener: card.Opener(), Now: clk.Now, Sleep: clk.Sleep})
		return drv, simLocator{path: fmt.Sprintf("/sim/%d", simSeq.Add(1))}, nil
	})
}

type simLocator struct{ path string }

func (l simLocator) Locate(context.Context, string) (signingdevice.Volume, error) {
	return signingdevice.Volume{ID: "simulator", Path: l.path}, nil
}
