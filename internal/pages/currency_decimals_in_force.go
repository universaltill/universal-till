package pages

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
)

// Earlier till builds accepted any text as store.currency (hand-set,
// UT_CURRENCY, a raw settings row) and wrote a code they did not know with
// two decimals. The currency data file now knows those codes, some with no
// decimals (RWF, UGX, XOF ...). A till that already sold under such a code
// stored its amounts in hundredths; read with the file's decimals every one
// would show a hundred times too large. So the decimals a till uses for its
// currency are decided once and stored (common.KeyCurrencyDecimalsInForce):
//
//   - a currency saved through Settings, setup, the import confirmation or
//     adopted from the shop account: the data file's decimals
//     (markCurrencyChosen);
//   - at start, with a stored decision for the till's currency: that one;
//   - at start, with a decision stored for another code (the currency was
//     changed since, here or on the main till): the file's decimals;
//   - at start, with no decision at all (the first start of this build): the
//     earlier decimals when the till has a completed or voided sale (the
//     same test reconcileShopCurrency uses) and the earlier decimals differ
//     from the file's; the file's otherwise.
//
// A stored decision is never changed here, only by a new currency save.

func currencyDecimalsRecord(code string, decimals int) string {
	return code + ":" + strconv.Itoa(decimals)
}

func parseCurrencyDecimalsRecord(raw string) (code string, decimals int, ok bool) {
	c, n, found := strings.Cut(strings.TrimSpace(raw), ":")
	if !found || c == "" {
		return "", 0, false
	}
	d, err := strconv.Atoi(n)
	if err != nil || d < 0 || d > 2 {
		return "", 0, false
	}
	return c, d, true
}

// currencyDecimalsToPublish reads the stored decision for code: the code and
// decimals to hand to httpx.InitCurrencyDecimalsInForce. With no stored
// decision at all it answers the earlier decimals where they differ from the
// file's (the safe reading until settleCurrencyDecimals has decided); in
// every other case "" (no override) or the stored decimals.
func currencyDecimalsToPublish(ctx context.Context, store *settings.Store, code string) (string, int) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if store == nil || !httpx.IsKnownCurrency(code) {
		return "", 0
	}
	raw, found, err := store.Get(ctx, common.KeyCurrencyDecimalsInForce)
	if err == nil && found {
		if c, n, ok := parseCurrencyDecimalsRecord(raw); ok {
			if c == code {
				return code, n
			}
			return "", 0 // decided for another code: this one was chosen since
		}
	}
	if legacy, differs := httpx.LegacyCurrencyDecimals(code); differs {
		return code, legacy
	}
	return "", 0
}

// settleCurrencyDecimals publishes the decimals in force for the till's
// currency, deciding and storing them when there is no stored decision for
// that code:
//
//   - a decision stored for another code means the currency was changed
//     since (on this till or on its main till): the data file's decimals;
//   - no decision at all is the first start of this build: the earlier
//     decimals when they differ from the file's and the till has sales, the
//     file's otherwise.
//
// Best effort: on a read or write fault it publishes the earlier decimals
// for this run (what the till showed before) and stores nothing, so the next
// start decides again.
func settleCurrencyDecimals(ctx context.Context, store *settings.Store, db *sql.DB, code string) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if store == nil || !httpx.IsKnownCurrency(code) {
		// A code the pickers do not offer keeps the two-decimal fallback.
		httpx.InitCurrencyDecimalsInForce("", 0)
		return
	}
	onFile := httpx.CurrencyDecimalsOnFile(code)
	legacy, differs := httpx.LegacyCurrencyDecimals(code)
	if !differs {
		legacy = onFile
	}
	raw, found, err := store.Get(ctx, common.KeyCurrencyDecimalsInForce)
	decimals := onFile
	if err == nil {
		c, n, ok := parseCurrencyDecimalsRecord(raw)
		switch {
		case found && ok && c == code:
			httpx.InitCurrencyDecimalsInForce(code, n)
			return
		case found && ok:
			// Changed since the last decision: chosen, the file's decimals.
		case differs:
			if db == nil {
				err = errors.New("no database")
				break
			}
			has, serr := data.NewPOSRepo(db).HasCompletedSales(ctx)
			if serr != nil {
				err = serr
				break
			}
			if has {
				decimals = legacy
				logging.L().Infof("currency decimals: this till already has sales in %s with %d decimals; it keeps them. Choose the currency again in Settings to use %d decimals (amounts are not converted)",
					code, legacy, onFile)
			}
		}
	}
	if err != nil {
		logging.L().Warnf("currency decimals: cannot decide for %s, keeping %d decimals for this run: %v", code, legacy, err)
		httpx.InitCurrencyDecimalsInForce(code, legacy)
		return
	}
	// settings-write:allow a per-till display decision about this till's own stored amounts
	if werr := store.Set(ctx, common.KeyCurrencyDecimalsInForce, currencyDecimalsRecord(code, decimals)); werr != nil {
		logging.L().Warnf("currency decimals: storing the decision for %s failed, deciding again at the next start: %v", code, werr)
		httpx.InitCurrencyDecimalsInForce(code, legacy)
		return
	}
	httpx.InitCurrencyDecimalsInForce(code, decimals)
}

// markCurrencyChosen records that code was chosen through a currency save:
// from now on the till uses the data file's decimals for it.
func markCurrencyChosen(ctx context.Context, store *settings.Store, code string) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if store == nil || !httpx.IsKnownCurrency(code) {
		return
	}
	decimals := httpx.CurrencyDecimalsOnFile(code)
	// settings-write:allow a per-till display decision about this till's own stored amounts
	if err := store.Set(ctx, common.KeyCurrencyDecimalsInForce, currencyDecimalsRecord(code, decimals)); err != nil {
		logging.L().Warnf("currency decimals: storing the decision for %s failed: %v", code, err)
		return
	}
	httpx.InitCurrencyDecimalsInForce(code, decimals)
}
