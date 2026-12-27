package pages

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// holds the kiosk engine's lock: the change has then passed the sale check and
// the cashier's basket check, and waits inside the "is a sale open" check.
func rvDuringTheChecks(t *testing.T, d *common.Deps, meanwhile func()) error {
	t.Helper()
	d.KioskEngine = pos.NewServiceWithResolver(pos.Config{}, stubResolver{})
	mu := (*sync.Mutex)(unsafe.Pointer(reflect.ValueOf(d.KioskEngine).Elem().FieldByName("mu").UnsafeAddr()))
	mu.Lock()
	done := make(chan error, 1)
	go func() { done <- setCurrencyFromMy(d, "JPY") }()
	time.Sleep(time.Second)
	finished := make(chan struct{})
	go func() { meanwhile(); close(finished) }()
	select { // a fix may make the sale wait for the change: that is fine too
	case <-finished:
	case <-time.After(time.Second):
	}
	mu.Unlock()
	err := <-done
	<-finished
	return err
}

func TestShopCurrencyGuard_ReviewScanDuringTheChange(t *testing.T) {
	_, d := newShopCurrencyDeps(t, "GBP", "")
	at := ""
	err := rvDuringTheChecks(t, d, func() {
		d.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "S1", Name: "Coffee", ItemID: "i1", PriceCents: 250}, 1, nil)
		at = d.CurrentState().Currency
	})
	if now := d.CurrentState().Currency; d.Engine.HasItemsOrByHand() && at != now {
		t.Errorf("the open basket was started in %s and is now in %s (err %v)", at, now, err)
	}
}

func TestShopCurrencyGuard_ReviewSaleCompletesDuringTheChange(t *testing.T) {
	_, d := newShopCurrencyDeps(t, "GBP", "")
	at := ""
	err := rvDuringTheChecks(t, d, func() { at = d.CurrentState().Currency; seedShopCurrencySale(t, d) })
	if now := d.CurrentState().Currency; at != now {
		t.Errorf("a sale was completed in %s and the shop is now in %s (err %v)", at, now, err)
	}
}

// An enrolled second till, last seen three days ago: nobody knows its sales.
func TestShopCurrencyGuard_ReviewJoinedTillNotHeardFrom(t *testing.T) {
	_, d := newShopCurrencyDeps(t, "GBP", "")
	id, err := data.NewTillsRepo(d.Db).InsertTill(context.Background(), "Till 2", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Db.Exec(`UPDATE tills SET last_seen_at = datetime('now','-3 days') WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if err := setCurrencyFromMy(d, "JPY"); err == nil {
		t.Errorf("changed to %s without asking or knowing about the joined till", d.CurrentState().Currency)
	}
}
