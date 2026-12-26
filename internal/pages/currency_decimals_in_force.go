package pages

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
)

// Earlier till builds accepted any text as store.currency (hand-set,
// UT_CURRENCY, a raw settings row) and wrote a code they did not know with
// two decimals. The currency data file now knows those codes, some with no
// decimals (RWF, UGX, XOF ...). A shop that already sold under such a code
// stored its amounts in hundredths; read with the file's decimals every one
// would show a hundred times too large. So the decimals a shop uses for its
// currency are decided once and stored (common.KeyCurrencyDecimalsInForce).
//
// The record is SHOP-WIDE, like store.currency itself: every till of a shop
// must write amounts the same way. The main till decides and additional
// tills receive the record with the other shop settings. Sales made on an
// additional till are replayed into the main till's own sales table
// (applyJournalWith), so the main till's "has sales" test counts them even
// when the main till never sells itself.
//
//   - a different currency saved through Settings, setup, the import
//     confirmation or adopted from the shop account: the data file's
//     decimals (markCurrencyChosen);
//   - with a stored decision for the till's currency: that one;
//   - with a decision stored for another code (the currency was changed
//     since): the file's decimals;
//   - with no decision at all (the first start of this build): the earlier
//     decimals when the till has a completed or voided sale (the same test
//     reconcileShopCurrency uses) and the earlier decimals differ from the
//     file's; the file's otherwise.
//
// A fault never changes what is in force. Once a decision is published in
// this process, a settings read or write fault, or a pull that leaves no
// row, keeps it. At start, with nothing published yet, the read is retried
// and then the start is refused: the till never falls back to the earlier
// decimals and never guesses, because either wrong reading changes every
// amount a hundredfold.

// currencyDecimalsSettledFor is the currency code a decision has been
// published for since this start ("" before the first one).
var currencyDecimalsSettledFor atomic.Value // string

// currencyDecimalsFirstBuild is a moment before any build that stores the
// decimals decision existed (v0.45.1 was the first release with it): a sale
// made earlier was written by a build that used the earlier decimals.
var currencyDecimalsFirstBuild = time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)

func currencyDecimalsSettled(code string) bool {
	s, _ := currencyDecimalsSettledFor.Load().(string)
	return s != "" && s == code
}

func currencyDecimalsSettledAny() bool {
	s, _ := currencyDecimalsSettledFor.Load().(string)
	return s != ""
}

func publishCurrencyDecision(code string, decimals int) {
	httpx.InitCurrencyDecimalsInForce(code, decimals)
	currencyDecimalsSettledFor.Store(code)
}

// forgetCurrencyDecision puts the process back to "nothing decided yet". Only
// for a start, before anything is served: while the till runs, the decision
// in force stays whatever fails.
func forgetCurrencyDecision() {
	httpx.InitCurrencyDecimalsInForce("", 0)
	currencyDecimalsSettledFor.Store("")
}

func currencyDecimalsRecord(code string, decimals int) string {
	return code + ":" + strconv.Itoa(decimals)
}

func parseCurrencyDecimalsRecord(raw string) (code string, decimals int, ok bool) {
	c, n, found := strings.Cut(strings.TrimSpace(raw), ":")
	if !found || c == "" {
		return "", 0, false
	}
	d, err := strconv.Atoi(n)
	// 0 to 3: the decimals the data file offers (three: KWD, BHD ...). A
	// stored "KWD:3" must read back, or the next start would take the till
	// for one that keeps the earlier two decimals.
	if err != nil || d < 0 || d > 3 {
		return "", 0, false
	}
	return c, d, true
}

// earlierCurrencyDecimals is what builds before the data file wrote code
// with: the file's own decimals where there is no difference.
func earlierCurrencyDecimals(code string) int {
	if legacy, differs := httpx.LegacyCurrencyDecimals(code); differs {
		return legacy
	}
	return httpx.CurrencyDecimalsOnFile(code)
}

// currencyKeepsEarlierDecimals reports whether the stored record says this
// shop keeps the earlier decimals for code, which differ from the file's:
// saving the same currency again must then be refused (the stored amounts
// would read a hundred times different).
func currencyKeepsEarlierDecimals(ctx context.Context, store *settings.Store, code string) bool {
	legacy, differs := httpx.LegacyCurrencyDecimals(code)
	if !differs || store == nil {
		return false
	}
	raw, found, err := store.Get(ctx, common.KeyCurrencyDecimalsInForce)
	if err != nil {
		// Unreadable: what is in force in memory answers.
		return currencyDecimalsSettled(code) && httpx.CurrencyByCode(code).Decimals == legacy
	}
	c, n, ok := parseCurrencyDecimalsRecord(raw)
	return found && ok && c == code && n == legacy
}

// currencyDecimalsToPublish is the settings publisher's part
// (publishCachedSettings, at start and on every settings re-derive): the
// code and decimals to hand to httpx.InitCurrencyDecimalsInForce.
//
// A decision already published for this code is replaced only by a stored
// record that names this code. A read fault or a missing row keeps it.
// settleCurrencyDecimals runs right after and decides where nothing is
// decided yet; at start it refuses the start on a fault, so the provisional
// value this returns before any decision (the earlier decimals) is never
// served.
func currencyDecimalsToPublish(ctx context.Context, store *settings.Store, code string) (string, int) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if store == nil || !httpx.IsKnownCurrency(code) {
		return "", 0
	}
	inForce := func() (string, int) { return code, httpx.CurrencyByCode(code).Decimals }
	raw, found, err := store.Get(ctx, common.KeyCurrencyDecimalsInForce)
	if err != nil {
		if currencyDecimalsSettled(code) {
			return inForce()
		}
		if currencyDecimalsSettledAny() {
			return code, httpx.CurrencyDecimalsOnFile(code) // changed since a decision
		}
		return code, earlierCurrencyDecimals(code)
	}
	if c, n, ok := parseCurrencyDecimalsRecord(raw); found && ok {
		if c == code {
			return code, n
		}
		return code, httpx.CurrencyDecimalsOnFile(code) // decided for another code: chosen since
	}
	if currencyDecimalsSettled(code) {
		return inForce() // a pull left no row: keep the decision
	}
	return code, earlierCurrencyDecimals(code)
}

// How often and how long the start waits for the settings store before it
// refuses to start (vars for tests): about ten seconds in all, twice the
// main database's own lock wait (busy_timeout(5000), internal/db/db.go), so
// a backup or another process holding the database for a moment is not a
// refused start.
var (
	currencyDecimalsStartTries = 40
	currencyDecimalsStartWait  = 250 * time.Millisecond
)

// ErrCurrencyDecimalsUnknown is the start refusal: the till cannot read,
// make or store the decimals decision for its currency. Its text starts with
// "currency decimals:", which recovery.Classify reads to show the
// boot-failure screen with its own message.
var ErrCurrencyDecimalsUnknown = errors.New("currency decimals")

// CheckCurrencyDecimalsAtStart decides (or reads) the decimals in force for
// the till's currency before anything is served. The app's boot loop calls
// it right after the database opens; an error goes to the boot-failure
// screen, which the operator sees on the till and can retry from.
func CheckCurrencyDecimalsAtStart(ctx context.Context, db *sql.DB, cfg *config.Config) error {
	// The phone app restarts the till inside one process, and a restore swaps
	// the database in between: a decision from before this start belongs to
	// that database, not to this one (ut-docs#8878).
	forgetCurrencyDecision()
	store := settings.NewStore(db)
	code := ""
	var err error
	for i := 0; i < currencyDecimalsStartTries; i++ {
		var found bool
		if code, found, err = store.Get(ctx, common.KeyCurrency); err == nil {
			if !found || strings.TrimSpace(code) == "" {
				code = ""
				if cfg != nil {
					code = cfg.Locales.Currency // UT_CURRENCY, or the default
				}
			}
			break
		}
		if i+1 < currencyDecimalsStartTries && !waitOrDone(ctx, currencyDecimalsStartWait) {
			break // the context is over: no further try can succeed
		}
	}
	if err != nil {
		return fmt.Errorf("%w: the till cannot read which currency it sells in (%v); it does not start, because a wrong reading would change every amount", ErrCurrencyDecimalsUnknown, err)
	}
	if err := settleCurrencyDecimals(ctx, store, db, code); err != nil {
		return err
	}
	reportContradictingDecimals(ctx, db, code)
	return nil
}

// problemKeyCurrencyDecimals keys the open problem for a stored decision
// that contradicts sales already in the database.
const problemKeyCurrencyDecimals = "currency.decimals_contradict_sales"

// reportContradictingDecimals reports a stored decision that cannot be right
// for the older sales. Before ut-docs#8878 was fixed, a backup restored in
// the phone app could get the decision of the database it replaced. The sales
// made since then follow that decision, so neither reading is right for every
// amount: nothing is changed here, people have to decide. Never a start or
// sale gate.
func reportContradictingDecimals(ctx context.Context, db *sql.DB, code string) {
	logging.ResolveProblems(problemKeyCurrencyDecimals) // one left by the database before this start
	code = strings.ToUpper(strings.TrimSpace(code))
	legacy, differs := httpx.LegacyCurrencyDecimals(code)
	if !differs || !httpx.IsKnownCurrency(code) {
		return
	}
	inForce := httpx.CurrencyByCode(code).Decimals
	if inForce == legacy {
		return
	}
	has, err := data.NewPOSRepo(db).HasSalesInCurrencyBefore(ctx, code, currencyDecimalsFirstBuild)
	if err != nil {
		logging.L().Warnf("currency decimals: checking the older sales in %s failed, trying again at the next start: %v", code, err)
		return
	}
	if has {
		logging.L().WarnProblemf(problemKeyCurrencyDecimals,
			"older sales in %s were stored with %d decimals, but this till now reads amounts with %d, so older amounts and prices can show wrong. Nothing was changed. Contact support before you correct prices or restore a backup",
			code, legacy, inForce)
	}
}

// settleCurrencyDecimals publishes the decimals in force for the till's
// currency, deciding and storing them when there is no stored decision for
// that code. It returns an error only when nothing is decided in this
// process yet and the decision cannot be read, made or stored: the caller at
// start refuses to start. With a decision already in force a fault changes
// nothing and is not an error.
func settleCurrencyDecimals(ctx context.Context, store *settings.Store, db *sql.DB, code string) error {
	code = strings.ToUpper(strings.TrimSpace(code))
	if !httpx.IsKnownCurrency(code) {
		// A code the pickers do not offer keeps the two-decimal fallback.
		httpx.InitCurrencyDecimalsInForce("", 0)
		return nil
	}
	if store == nil {
		return fmt.Errorf("%w: no settings store for %s", ErrCurrencyDecimalsUnknown, code)
	}
	onFile := httpx.CurrencyDecimalsOnFile(code)
	legacy, differs := httpx.LegacyCurrencyDecimals(code)

	fault := func(what string, err error) error {
		switch {
		case currencyDecimalsSettled(code):
			// A decision is in force: keep it, try again at the next re-derive.
			logging.L().Warnf("currency decimals: %s for %s failed, keeping the decimals in force: %v", what, code, err)
			return nil
		case currencyDecimalsSettledAny():
			// The currency was changed since a decision: a new choice, the
			// file's decimals. Stored at the next re-derive.
			logging.L().Warnf("currency decimals: %s for %s failed, using the standard %d decimals of the newly chosen currency: %v", what, code, onFile, err)
			publishCurrencyDecision(code, onFile)
			return nil
		}
		return fmt.Errorf("%w: the till cannot tell how many decimals its currency %s is written with (%s: %v); it does not start, because a wrong reading would change every amount a hundredfold. Check the disk and the till's database, then start again", ErrCurrencyDecimalsUnknown, code, what, err)
	}

	var (
		raw   string
		found bool
		err   error
	)
	tries := 1
	if !currencyDecimalsSettledAny() {
		tries = currencyDecimalsStartTries
	}
	for i := 0; i < tries; i++ {
		if raw, found, err = store.Get(ctx, common.KeyCurrencyDecimalsInForce); err == nil {
			break
		}
		if i+1 < tries && !waitOrDone(ctx, currencyDecimalsStartWait) {
			break // the context is over: no further try can succeed
		}
	}
	if err != nil {
		return fault("reading the stored decision", err)
	}

	decimals := onFile
	c, n, ok := parseCurrencyDecimalsRecord(raw)
	switch {
	case found && ok && c == code:
		publishCurrencyDecision(code, n)
		return nil
	case found && ok:
		// Changed since the last decision: chosen, the file's decimals.
	case currencyDecimalsSettled(code):
		// A pull left no row: the decision in force stays and is written again.
		decimals = httpx.CurrencyByCode(code).Decimals
	case differs:
		if db == nil {
			return fault("counting sales", fmt.Errorf("no database"))
		}
		has, serr := data.NewPOSRepo(db).HasCompletedSales(ctx)
		if serr != nil {
			return fault("counting sales", serr)
		}
		if has {
			decimals = legacy
			logging.L().Infof("currency decimals: this shop already has sales in %s written with %d decimals; it keeps them", code, legacy)
		}
	}
	// settings-write:allow the shop-wide decimals record: decided where no record exists yet; an additional till receives the main till's with the other shop settings
	if werr := store.Set(ctx, common.KeyCurrencyDecimalsInForce, currencyDecimalsRecord(code, decimals)); werr != nil {
		if currencyDecimalsSettled(code) {
			return fault("storing the decision", werr)
		}
		return fmt.Errorf("%w: the till cannot store how many decimals its currency %s is written with (%v); it does not start. Check the disk and the till's database, then start again", ErrCurrencyDecimalsUnknown, code, werr)
	}
	publishCurrencyDecision(code, decimals)
	return nil
}

// markCurrencyChosen records that code was chosen through a currency save:
// from now on the shop uses the data file's decimals for it. Callers refuse
// a re-save of the same currency on a shop that keeps earlier decimals
// (currencyKeepsEarlierDecimals) before they get here.
func markCurrencyChosen(ctx context.Context, store *settings.Store, code string) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if store == nil || !httpx.IsKnownCurrency(code) {
		return
	}
	decimals := httpx.CurrencyDecimalsOnFile(code)
	// settings-write:allow the shop-wide decimals record, written with the currency it belongs to
	if err := store.Set(ctx, common.KeyCurrencyDecimalsInForce, currencyDecimalsRecord(code, decimals)); err != nil {
		logging.L().Warnf("currency decimals: storing the decision for %s failed: %v", code, err)
	}
	// A newly chosen currency is in force with the file's decimals whether or
	// not the record could be stored; the next re-derive stores it.
	publishCurrencyDecision(code, decimals)
}

// waitOrDone waits d, or less when ctx ends first; it reports whether the
// whole wait passed (false: the context is over).
func waitOrDone(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
