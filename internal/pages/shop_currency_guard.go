package pages

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The one guard for every change of the shop's currency on a main till: from
// my., from the Settings page (its card and the raw table), from a joined till,
// from an import and when the cloud's currency is adopted (ut-docs#8963). Every
// amount is stored without its currency, so after the first sale the change
// would relabel money. The first-run wizard is not covered: nothing can have
// been sold before it.

// currencyRefusal is why the currency stays. till names the joined till that
// stands in the way, if one does.
type currencyRefusal struct {
	key  string
	till string
}

func (e *currencyRefusal) text(locale string) string {
	return strings.ReplaceAll(httpx.T(locale, e.key), "{till}", e.till)
}

func (e *currencyRefusal) Error() string { return e.text("en") }

func (e *currencyRefusal) reason() error {
	return &cloudsync.ReasonError{Key: e.key, Message: e.Error()}
}

// syncCode is the refusal's code for a joined till that asked for the change.
func (e *currencyRefusal) syncCode() string {
	return "currency_" + strings.TrimPrefix(e.key, "shopbasics.error.")
}

const (
	currencyKeyHasSales   = "shopbasics.error.has_sales"
	currencyKeySaleOpen   = "shopbasics.error.sale_open"
	currencyKeyJoinedTill = "shopbasics.error.joined_till"
	currencyKeyMoved      = "shopbasics.error.currency_moved"
)

// tillIdleHeader: a joined till says with each pull whether it is idle ("1").
const tillIdleHeader = "X-UT-Till-Idle"

// tillIdleMaxAge covers two pulls of a till without the link; one with the link
// is asked at once and answers within tillIdleWait.
const tillIdleMaxAge = 70 * time.Second

var tillIdleWait = 2 * time.Second

// guestOrderCurrencyMu: an order from outside the shop is priced on a basket of
// its own that no engine lock covers, then parked. It holds this for reading; a
// currency change holds it for writing.
var guestOrderCurrencyMu sync.RWMutex

// shopCurrencyRefused is the check alone, for callers that must refuse before
// they do anything else. changeShopCurrency checks again.
func shopCurrencyRefused(ctx context.Context, d *common.Deps, to string) error {
	if to == "" || to == d.CurrentState().Currency {
		return nil
	}
	hasSales, err := data.NewPOSRepo(d.Db).HasCompletedSales(ctx)
	if err != nil {
		return err
	}
	if hasSales {
		return &currencyRefusal{key: currencyKeyHasSales}
	}
	busy, err := shopCurrencySaleInProgress(ctx, d)
	if err != nil {
		return err
	}
	if busy {
		return &currencyRefusal{key: currencyKeySaleOpen}
	}
	name, found, err := joinedTillNotIdle(ctx, d)
	if err != nil {
		return err
	}
	if found {
		return &currencyRefusal{key: currencyKeyJoinedTill, till: name}
	}
	return nil
}

type tillsAskedKey struct{}

// withTillsAsked marks a request whose shopCurrencyRefused already asked the
// joined tills: the second check reads their answers and does not wait again. A
// till that sent the change gives up after userSyncTimeout.
func withTillsAsked(ctx context.Context) context.Context {
	return context.WithValue(ctx, tillsAskedKey{}, true)
}

// joinedTillNotIdle names a joined till that is not known to be idle: offline,
// not heard from lately, too old to say, or with a sale the main till lacks. A
// till without a name is named by its id.
func joinedTillNotIdle(ctx context.Context, d *common.Deps) (name string, found bool, err error) {
	list, err := data.NewTillsRepo(d.Db).ListTills(ctx)
	if err != nil || len(list) == 0 {
		return "", false, err
	}
	wait := tillIdleWait
	asked := time.Now()
	if ctx.Value(tillsAskedKey{}) != nil {
		wait = 0
	} else {
		d.NudgeLink(fleetlink.ScopeAdmin)
	}
	for {
		late := false
		name, found = "", false
		for _, t := range list {
			idle, fresh := d.TillIdle(t.ID, time.Since(asked))
			if !fresh {
				late = true
				idle, fresh = d.TillIdle(t.ID, tillIdleMaxAge)
			}
			if !idle || !fresh {
				found = true
				if name = t.Name; name == "" {
					name = t.ID
				}
			}
		}
		if !late || time.Since(asked) >= wait {
			return name, found, nil
		}
		select {
		case <-ctx.Done():
			return "", false, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// changeShopCurrency runs write, which must store the new currency through
// SetManyBeforeFirstSale, and makes it the running currency. From the last check
// until both are done no basket on this till can start, and the sale check is
// part of write's own transaction.
func changeShopCurrency(ctx context.Context, d *common.Deps, from, to string, write func() error) error {
	if err := shopCurrencyRefused(ctx, d, to); err != nil {
		return err
	}
	guestOrderCurrencyMu.Lock()
	defer guestOrderCurrencyMu.Unlock()
	change := func() error {
		if d.SelfOrderSessions != nil && d.SelfOrderSessions.HasItems() {
			return &currencyRefusal{key: currencyKeySaleOpen}
		}
		var err error
		// ut-docs#157: stored under the state write lock, and running only once
		// it is stored.
		st := d.UpdateState(func(s *common.RuntimeState) {
			if s.Currency != from {
				err = &currencyRefusal{key: currencyKeyMoved}
				return
			}
			if err = write(); err == nil {
				s.Currency = to
			}
		})
		if err == nil {
			common.InitCurrencyFromState(st)
		}
		return err
	}
	err := whileEnginesIdle(d, change)
	switch {
	case errors.Is(err, data.ErrShopHasSales):
		return &currencyRefusal{key: currencyKeyHasSales}
	case errors.Is(err, data.ErrShopHasHeldSales):
		return &currencyRefusal{key: currencyKeySaleOpen}
	}
	return err
}

// whileEnginesIdle runs fn with the cashier's and the kiosk's basket both idle.
func whileEnginesIdle(d *common.Deps, fn func() error) error {
	run := fn
	if k := d.KioskEngine; k != nil {
		inner := run
		run = func() error { return idleOrRefused(k.WhileIdle(inner)) }
	}
	if d.Engine != nil {
		return idleOrRefused(d.Engine.WhileIdle(run))
	}
	return run()
}

func idleOrRefused(idle bool, err error) error {
	if !idle {
		return &currencyRefusal{key: currencyKeySaleOpen}
	}
	return err
}

// thisTillIdle is what a joined till says of itself. Anything it cannot tell is
// "not idle".
func thisTillIdle(ctx context.Context, d *common.Deps) bool {
	unsent, err := data.NewPOSRepo(d.Db).HasUnpushedLocalHistory(ctx)
	if err != nil || unsent {
		return false
	}
	busy, err := shopCurrencySaleInProgress(ctx, d)
	return err == nil && !busy
}

// respondCurrencyRefusal answers a refused currency change on a Settings
// handler, in the till's language. False when err is something else.
func respondCurrencyRefusal(w http.ResponseWriter, r *http.Request, err error) bool {
	var ref *currencyRefusal
	if !errors.As(err, &ref) {
		return false
	}
	logging.L().Infof("settings: the currency stays: %v", err)
	httpx.RefuseText(w, ref.text(httpx.ResolveLocale(w, r)), http.StatusConflict)
	return true
}
