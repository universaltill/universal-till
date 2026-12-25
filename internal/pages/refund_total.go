package pages

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Whether a refund without a clear answer was made is found by one number a
// manager reads at the provider: the total refunded for the sale
// (ut-docs#8587). The till compares it with what it has recorded. Counting
// single refunds failed: which card, which till and which id a refund belongs to
// is not always known, the total is right whatever they are.

// refundResult is what the total says about one refund.
type refundResult string

const (
	refundMissing    refundResult = "missing"     // made, and not recorded: record it
	refundNotMissing refundResult = "not_missing" // not made, or recorded already
	refundUnclear    refundResult = "unclear"
)

// refundOpenMax bounds the refunds of one sale that are weighed (2^n sums).
const refundOpenMax = 12

// refundPicture is what this till knows about the refunds of one sale through
// the payment methods of one plugin, seen from one refund of unknown outcome.
type refundPicture struct {
	Amount   int64 // of this refund
	Partial  bool  // a part of it was made for certain
	Recorded int64 // returns, plus refunds closed as made without a return
	Sure     int64 // refunds the provider confirmed that have no return yet
	Parts    int64 // full amounts of the other refunds made only in part
	Open     []int64
	Closed   []int64 // answered "nothing is missing": looked at when nothing else fits

	Returns    []data.RecordedReturn
	NotChecked bool // another till may have a return this one does not know
}

// Judge says what the provider's total means for this refund: it looks for every
// set of the sale's open refunds that adds up to what is not recorded. Refunds of
// the same amount can stand for each other: the books are right in total.
func (p refundPicture) Judge(total int64) refundResult {
	rest := total - p.Recorded - p.Sure
	if rest <= 0 && !p.Partial {
		return refundNotMissing
	}
	res, fits := p.fit(rest, p.Open)
	if !fits && len(p.Closed) > 0 {
		res, _ = p.fit(rest, slices.Concat(p.Open, p.Closed))
	}
	return res
}

func (p refundPicture) fit(rest int64, others []int64) (res refundResult, fits bool) {
	if len(others) > refundOpenMax {
		return refundUnclear, true
	}
	left := func(n int64) bool { // n is made up of the refunds made in part
		return n == 0 && p.Parts == 0 || n > 0 && n <= p.Parts
	}
	lo, hi := len(others)+2, -1 // how many refunds of this amount were made
	see := func(n int) { lo, hi = min(lo, n), max(hi, n) }
	for set := range 1 << len(others) {
		sum, same := int64(0), 0
		for i, a := range others {
			if set&(1<<i) != 0 {
				sum += a
				if a == p.Amount && !p.Partial {
					same++
				}
			}
		}
		if left(rest - sum - p.Amount) {
			see(same + 1)
		}
		if p.Partial {
			if n := rest - sum; n > 0 && n < p.Amount+p.Parts {
				see(0)
			}
		} else if left(rest - sum) {
			see(same)
		}
	}
	switch {
	case hi < 0:
		return refundUnclear, false
	case lo > 0:
		return refundMissing, true
	case hi == 0 && !p.Partial:
		return refundNotMissing, true
	}
	return refundUnclear, true
}

// Uncounted is a return of the sale this till knows only from the copy of
// another till's sales: until it is among its own, it cannot tell what is left.
func (p refundPicture) Uncounted() string {
	if i := slices.IndexFunc(p.Returns, func(r data.RecordedReturn) bool { return !r.Counted }); i >= 0 {
		return p.Returns[i].SaleID
	}
	return ""
}

// mustLook: a return of another till that this one does not know may explain the
// difference, so the manager looks there first. Without a difference there is none.
func (p refundPicture) mustLook(total int64) bool {
	return p.NotChecked && total > p.Recorded
}

// Label lists the returns paid back this way: receipt (till, time). No amounts:
// the manager must read the total at the provider, not here.
func (p refundPicture) Label(locale string) string {
	var names []string
	for _, l := range p.Returns {
		if l.Amount == 0 {
			continue
		}
		till := l.TillName
		switch {
		case l.Here:
			till = httpx.T(locale, "pay.attention.other_return.this_till")
		case till == "":
			till = httpx.T(locale, "pay.attention.other_return.another_till")
		}
		names = append(names, l.ReceiptNo+" ("+till+", "+httpx.FormatDateTime(l.At.Local(), locale)+")")
	}
	return strings.Join(names, ", ")
}

// refundPictureOf reads the picture for refund e.
func refundPictureOf(ctx context.Context, d *common.Deps, e data.LegEntry) (refundPicture, error) {
	p := refundPicture{Amount: e.AmountMinor}
	repo := data.NewPaymentLegJournalRepo(d.Db)
	saleID, _ := data.RefundLegOriginalSale(e.RequestID)
	methods, err := data.NewPOSRepo(d.Db).MethodsOfSamePlugin(ctx, e.MethodID)
	if err != nil {
		return p, err
	}
	facts, err := repo.RefundFacts(ctx, e.RequestID)
	if err != nil {
		return p, err
	}
	p.Partial = facts.Partial
	if p.Returns, err = repo.RecordedReturns(ctx, saleID, methods); err != nil {
		return p, err
	}
	if d.SyncPrimaryURL(ctx) == "" {
		p.NotChecked = !otherTillsSeen(ctx, d, time.Now())
	} else {
		copied, err := data.NewSalesMirrorRepo(d.Db).RecordedReturns(ctx, saleID, methods)
		if err != nil {
			return p, err
		}
		for _, l := range copied {
			if !slices.ContainsFunc(p.Returns, func(o data.RecordedReturn) bool { return o.SaleID == l.SaleID }) {
				p.Returns = append(p.Returns, l)
			}
		}
		salesMirrorPullerRef.Lock()
		puller := salesMirrorPullerRef.p
		salesMirrorPullerRef.Unlock()
		p.NotChecked = puller == nil || !salesCopyCurrent(puller.Status(ctx), time.Now())
	}
	for _, r := range p.Returns {
		p.Recorded += r.Amount
	}
	legs, err := repo.UnrecordedRefundLegs(ctx, saleID)
	if err != nil {
		return p, err
	}
	for _, l := range legs {
		if l.RequestID == e.RequestID || !slices.Contains(methods, l.MethodID) {
			continue
		}
		switch {
		case l.Facts.Partial:
			p.Parts += l.AmountMinor
		case refundDecisionOf(l) == refundDecisionUnrecorded:
			p.Recorded += l.AmountMinor // closed as made, without a return
		case l.Facts.Confirmed:
			p.Sure += l.AmountMinor
		case refundDecisionOf(l) == refundDecisionNotRefunded:
			p.Closed = append(p.Closed, l.AmountMinor)
		default:
			p.Open = append(p.Open, l.AmountMinor)
		}
	}
	return p, nil
}

// typedTotal is the provider's total a manager entered, with what the PIN dialog
// showed for it.
type typedTotal struct {
	Minor int64
	Seen  string
}

// seen names what a manager is shown for a total: the answer is accepted only
// while it is still that.
func (p refundPicture) seen(total int64) string {
	return fmt.Sprintf("%d:%d:%s", total, p.Recorded, p.Judge(total))
}

func readRefundTotal(r *http.Request, e data.LegEntry, locale string) (int64, error) {
	return httpx.ParseMoneyMajorIn(r.PostFormValue("provider_total"), saleCurrencyDecimals(e.Currency), locale)
}

// refundTotalSummary weighs the typed total and returns the PIN dialog's text and
// what it stands for. A total that gives no answer is refused here, before any
// PIN; then ok is false and the answer is written.
func refundTotalSummary(w http.ResponseWriter, r *http.Request, d *common.Deps, e data.LegEntry) (summary, seen string, ok bool) {
	locale := httpx.ResolveLocale(w, r)
	refuse := func(status int, text string) {
		renderLegCard(w, r, d, status, legCardView{ShowList: true, FlashWarn: true, Flash: text, Unbookable: e.RequestID})
	}
	facts, err := data.NewPaymentLegJournalRepo(d.Db).RefundFacts(r.Context(), e.RequestID)
	var p refundPicture
	if err == nil {
		p, err = refundPictureOf(r.Context(), d, e)
	}
	if err != nil {
		logging.L().Errorf("payment legs resolve: %v", err)
		writeLegCard(w, r, d, http.StatusInternalServerError, httpx.T(locale, "common.error.server"), true, true)
		return "", "", false
	}
	fail := func(status int, key string) { writeLegCard(w, r, d, status, httpx.T(locale, key), true, true) }
	switch {
	case refundDecisionOf(e) == refundDecisionRefunded:
		fail(http.StatusConflict, "pay.attention.refund_decision.booked_stays")
		return "", "", false
	case !data.RefundDecisionOpen(e):
		fail(http.StatusConflict, "pay.attention.not_resolvable")
		return "", "", false
	case facts.Confirmed:
		fail(http.StatusConflict, "pay.attention.refund_decision.provider_confirmed")
		return "", "", false
	}
	total, err := readRefundTotal(r, e, locale)
	if err != nil {
		fail(http.StatusBadRequest, "pay.attention.total.invalid")
		return "", "", false
	}
	money := func(minor int64) string {
		return httpx.FormatMoneyInDisplay(minor, strings.ToUpper(e.Currency), locale)
	}
	method := httpx.MethodLabel(locale, paymentMethodLabels(r.Context(), d, locale), e.MethodID)
	key := ""
	switch res := p.Judge(total); {
	case res == refundUnclear:
		key = "pay.attention.total.unclear"
		if p.Partial {
			key = "pay.attention.total.unclear_part"
		}
		refuse(http.StatusConflict, fmt.Sprintf(httpx.T(locale, key), money(total), money(p.Recorded), money(total-p.Recorded)))
		return "", "", false
	case p.mustLook(total) && r.PostFormValue("other_tills_looked") == "":
		fail(http.StatusConflict, "pay.attention.total.look_first")
		return "", "", false
	case res == refundMissing:
		key = "pay.attention.total.summary_made"
	case p.Uncounted() != "":
		key = "pay.attention.total.summary_held"
	case total > p.Recorded:
		key = "pay.attention.total.summary_other"
	default:
		key = "pay.attention.total.summary_none"
	}
	return fmt.Sprintf(httpx.T(locale, key), money(total), money(p.Recorded), money(e.AmountMinor), method), p.seen(total), true
}

// currencyLabel is how the money field names the sale's currency.
func currencyLabel(code string) string {
	return cmp.Or(strings.ToUpper(strings.TrimSpace(code)), strings.TrimSpace(httpx.ActiveCurrency().Code))
}

func returnReceipts(l []data.RecordedReturn) []string {
	out := make([]string, 0, len(l))
	for _, r := range l {
		out = append(out, r.ReceiptNo+" "+strconv.FormatInt(r.Amount, 10))
	}
	return out
}
