//go:build tsecryptovision && tsesim

package signingdevice_test

import (
	"context"
	"encoding/binary"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
	cv "github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision"
	"github.com/universaltill/universal-till/internal/fiscal/tse/sim"
)

var (
	bg     = context.Background()
	rigSeq atomic.Uint32
)

const (
	testClient  = "ut-test-till"
	testAdmin   = "12345678"
	testTimePIN = "87654321"
)

type fixedLocator struct{ path string }

func (l fixedLocator) Locate(context.Context, string) (signingdevice.Volume, error) {
	return signingdevice.Volume{ID: "vol1", Path: l.path}, nil
}

// eouDevice lets a test override GetEndOfUsageDate (the real driver stubs it).
type eouDevice struct {
	tse.Device
	mu  sync.Mutex
	end time.Time
}

func (d *eouDevice) GetEndOfUsageDate(ctx context.Context) (time.Time, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.end.IsZero() {
		return d.Device.GetEndOfUsageDate(ctx)
	}
	return d.end, nil
}
func (d *eouDevice) Info() (string, []byte) { return d.Device.(*cv.Driver).Info() }
func (d *eouDevice) set(t time.Time)        { d.mu.Lock(); d.end = t; d.mu.Unlock() }

type rig struct {
	t       *testing.T
	card    *sim.Card
	clk     *sim.Clock
	drv     *cv.Driver
	dev     *eouDevice
	svc     *signingdevice.Service
	deps    signingdevice.Deps
	path    string
	mu      sync.Mutex
	sets    int
	clears  int
	states  []signingdevice.State
	cfg     atomic.Bool
	enabled atomic.Bool
	timePIN tse.Secret
	pinOK   atomic.Bool
}

// newRig builds a simulator-backed service. provisioned=true runs the card
// set-up by hand (as the wizard would) and marks the till configured.
func newRig(t *testing.T, provisioned bool) *rig {
	t.Helper()
	clk := sim.NewClock()
	card, err := sim.New(sim.Options{Clock: clk, LiveMode: func() bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	var seq atomic.Uint32
	drv := cv.New(cv.Config{Opener: card.Opener(), Now: clk.Now, Sleep: clk.Sleep, Token: func() [4]byte {
		var tk [4]byte
		binary.BigEndian.PutUint32(tk[:], seq.Add(1))
		return tk
	}})
	r := &rig{t: t, card: card, clk: clk, drv: drv, dev: &eouDevice{Device: drv}, svc: signingdevice.New(),
		path: fmt.Sprintf("/sim/%s/%d", t.Name(), rigSeq.Add(1)), timePIN: tse.SecretFromString(testTimePIN)}
	r.enabled.Store(true)
	if provisioned {
		r.provision()
		r.cfg.Store(true)
		r.pinOK.Store(true)
	}
	r.deps = signingdevice.Deps{
		Dev: r.dev, Locator: fixedLocator{r.path}, ClientID: testClient,
		TimeAdminPIN: func() (tse.Secret, bool) { return r.timePIN, r.pinOK.Load() },
		Configured:   func() bool { return r.cfg.Load() },
		Enabled:      func(context.Context) bool { return r.enabled.Load() },
		SetFailing:   func(time.Time) { r.mu.Lock(); r.sets++; r.mu.Unlock() },
		ClearFailing: func() { r.mu.Lock(); r.clears++; r.mu.Unlock() },
		OnState:      func(_, to signingdevice.State) { r.mu.Lock(); r.states = append(r.states, to); r.mu.Unlock() },
		Now:          clk.Now,
		PollInterval: time.Hour, // tests poll by hand
	}
	return r
}

// provision sets the card up directly through the driver.
func (r *rig) provision() {
	r.t.Helper()
	d := r.drv
	if err := d.Open(bg, r.path); err != nil {
		r.t.Fatal(err)
	}
	for _, u := range []tse.UserID{tse.UserAdmin, tse.UserTimeAdmin} {
		puk, pin := tse.SecretFromString("1234567890"), tse.SecretFromString(testAdmin)
		if u == tse.UserTimeAdmin {
			pin = tse.SecretFromString(testTimePIN)
		}
		must(r.t, d.InitializePuk(bg, u, puk))
		must(r.t, d.UnblockPin(bg, u, puk, pin))
	}
	must(r.t, tse.WithAuth(bg, d, tse.UserAdmin, tse.SecretFromString(testAdmin), func() error {
		if err := d.Initialize(bg); err != nil {
			return err
		}
		return d.RegisterClient(bg, testClient)
	}))
	must(r.t, tse.WithAuth(bg, d, tse.UserTimeAdmin, r.timePIN, func() error { return d.UpdateTime(bg, r.clk.Now()) }))
	must(r.t, d.Close())
	r.clk.Advance(2 * time.Second) // the close-to-open gap
}

func (r *rig) start() {
	r.t.Helper()
	if err := r.svc.Start(bg, r.deps); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(r.svc.Stop)
}

func (r *rig) counts() (sets, clears int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sets, r.clears
}

func (r *rig) refresh() {
	r.t.Helper()
	r.clk.Advance(2 * time.Second)
	r.svc.Refresh(bg)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
