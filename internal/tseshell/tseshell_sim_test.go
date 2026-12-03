//go:build tsesim && tsecryptovision

package tseshell_test

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
	cv "github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision"
	"github.com/universaltill/universal-till/internal/fiscal/tse/sim"
	"github.com/universaltill/universal-till/internal/tseshell"
)

type prov struct{ p string }

func (p *prov) ResolveTseVolume() string { return p.p }

// The shell's removal event reaches the real driver's fail-closed path.
func TestRemovalEventFailsTheRealDriverClosed(t *testing.T) {
	tseshell.Reset()
	t.Cleanup(tseshell.Reset)
	clk := sim.NewClock()
	card, err := sim.New(sim.Options{Clock: clk, LiveMode: func() bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	drv := cv.New(cv.Config{Opener: card.Opener(), Now: clk.Now, Sleep: clk.Sleep})
	path := "/storage/AB/Android/data/x/files"
	if err := drv.Open(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = drv.Close() })

	tseshell.SetEnabled(true)
	tseshell.SetProvider(&prov{p: path})
	tseshell.Bind(drv)
	tseshell.VolumeChanged()
	tseshell.CardRemoved()

	if _, err := drv.GetStorage(context.Background()); tse.KindOf(err) != tse.KindDisconnected {
		t.Fatalf("next call after card_removed: %v", err)
	}
}
