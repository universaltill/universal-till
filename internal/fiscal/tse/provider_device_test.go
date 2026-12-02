//go:build tsecryptovision && tsesim

package tse_test

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
	cv "github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision"
	"github.com/universaltill/universal-till/internal/fiscal/tse/sim"
)

// Test 2: the provider carries exact process type/data to the card, counters
// are monotonic, and NoteSigned is called (a till clock behind the last
// signature is then refused).
func TestDeviceProvider_CarriesDataAndNotesSigned(t *testing.T) {
	bg := context.Background()
	clk := sim.NewClock()
	card, err := sim.New(sim.Options{Clock: clk, LiveMode: func() bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	var seq uint32
	drv := cv.New(cv.Config{Opener: card.Opener(), Now: clk.Now, Sleep: clk.Sleep, Token: func() [4]byte {
		seq++
		var tk [4]byte
		binary.BigEndian.PutUint32(tk[:], seq)
		return tk
	}})
	if err := drv.Open(bg, "/sim/provider"); err != nil {
		t.Fatal(err)
	}
	defer drv.Close()
	puk, pin := tse.SecretFromString("1234567890"), tse.SecretFromString("12345678")
	for _, u := range []tse.UserID{tse.UserAdmin, tse.UserTimeAdmin} {
		if err := drv.InitializePuk(bg, u, puk); err != nil {
			t.Fatal(err)
		}
		if err := drv.UnblockPin(bg, u, puk, pin); err != nil {
			t.Fatal(err)
		}
	}
	if err := tse.WithAuth(bg, drv, tse.UserAdmin, pin, func() error {
		if err := drv.Initialize(bg); err != nil {
			return err
		}
		return drv.RegisterClient(bg, "ut-prov")
	}); err != nil {
		t.Fatal(err)
	}
	ts := tse.NewTimeSync(drv, tse.TimeSyncOptions{TimeAdminPIN: pin, Now: clk.Now})
	if err := ts.SyncNow(bg); err != nil {
		t.Fatal(err)
	}
	p := tse.NewDeviceProvider(drv, "ut-prov", ts)

	s, err := p.Start(bg, tse.SaleRef{ProcessType: "Kassenbeleg-V1", ProcessData: []byte("one")})
	if err != nil {
		t.Fatal(err)
	}
	if d, ty, ok := card.ProcessData(s.TransactionNumber); !ok || string(d) != "one" || ty != "Kassenbeleg-V1" {
		t.Fatalf("start data %q %q", d, ty)
	}
	u, err := p.Update(bg, tse.SaleRef{TxNumber: s.TransactionNumber, ProcessType: "Kassenbeleg-V1", ProcessData: []byte("two")})
	if err != nil {
		t.Fatal(err)
	}
	f, err := p.Finish(bg, tse.SaleRef{TxNumber: s.TransactionNumber, ProcessType: "Kassenbeleg-V1", ProcessData: []byte("three")})
	if err != nil {
		t.Fatal(err)
	}
	if !(s.SignatureCounter < u.SignatureCounter && u.SignatureCounter < f.SignatureCounter) {
		t.Fatalf("counters %d %d %d not monotonic", s.SignatureCounter, u.SignatureCounter, f.SignatureCounter)
	}
	if d, _, _ := card.ProcessData(s.TransactionNumber); string(d) != "three" {
		t.Fatalf("finish data %q", d)
	}
	// Cancel is a finish with the caller's cancel data.
	s2, _ := p.Start(bg, tse.SaleRef{ProcessType: "Kassenbeleg-V1", ProcessData: []byte("x")})
	if err := p.Cancel(bg, tse.SaleRef{TxNumber: s2.TransactionNumber, ProcessType: "Kassenbeleg-V1", ProcessData: []byte("cancelled")}); err != nil {
		t.Fatal(err)
	}
	if open, _ := drv.GetOpenTransactions(bg); len(open) != 0 {
		t.Fatalf("open after cancel: %v", open)
	}
	if h, err := p.Status(bg); err != nil || h.LifeCycle != tse.LifeCycleActive {
		t.Fatalf("status %v %v", h, err)
	}
	if p.Capabilities().MaxClients == 0 && p.Capabilities().MinCallGap == 0 {
		t.Fatal("capabilities not delegated")
	}
	// NoteSigned: the card's log time is now the high-water mark; a till clock
	// set back before it is implausible.
	back := tse.NewTimeSync(drv, tse.TimeSyncOptions{TimeAdminPIN: pin, Now: func() time.Time { return clk.Now().Add(-time.Hour) }})
	pb := tse.NewDeviceProvider(drv, "ut-prov", back)
	if _, err := pb.Start(bg, tse.SaleRef{ProcessType: "Kassenbeleg-V1", ProcessData: []byte("y")}); err != nil {
		t.Fatal(err)
	}
	if err := pb.SyncTime(bg); tse.KindOf(err) != tse.KindClockImplausible {
		t.Fatalf("SyncTime after a later signature on a rewound clock = %v, want clock_implausible", err)
	}
	if err := (tse.NewDeviceProvider(drv, "x", nil)).SyncTime(bg); tse.KindOf(err) != tse.KindNotSupported {
		t.Fatalf("SyncTime without scheduler = %v", err)
	}
}
