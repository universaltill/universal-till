package pages

import (
	"cmp"
	"context"
	"errors"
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

// Whether a refund without a clear answer was made is found by the totals a
// manager reads at the provider: what each payment of the sale shows as refunded
// (ut-docs#8587). The till compares them with what it has recorded. Counting
// single refunds failed: which till and which id a refund belongs to is not
// always known, the totals are right whatever they are. One total for a sale paid
// by two cards failed too: the total of one card can match by chance.

// refundResult is what the totals say about one refund.
type refundResult string

const (
	refundMissing    refundResult = "missing"     // made, and not recorded: record it
	refundNotMissing refundResult = "not_missing" // not made, or recorded already
	refundUnclear    refundResult = "unclear"
	refundBelow      refundResult = "below" // less than is recorded: something is wrong
)

// refundOpenMax bounds the refunds of one sale that are weighed (2^n sums).
const refundOpenMax = 12

// asSent, noPlace: where to record this refund, instead of a payment's index.
const (
	asSent  = -1 // as the refund form said
	noPlace = -2 // the totals do not say which payment got it
)

// weighed is an amount that went to payment On, or to one or more payments this
// till does not know (On < 0).
type weighed struct {
	Amount int64
	On     int
}

// refundPayment is one payment of the sale at the provider.
type refundPayment struct {
	ID, Method string
	Card       string // as stored, masked
	Ref        string // the provider's reference
	PaidAt     string
	Amount     int64 // with the tip, as payments.amount
	Recorded   int64 // returns, and refunds closed as made without a return
	Sure       int64 // refunds the provider confirmed that have no return yet
}

// refundPicture is what this till knows about the refunds of one sale through
// the payment methods of one plugin, seen from one refund of unknown outcome.
type refundPicture struct {
	This     weighed
	Method   string
	Provider string  // the plugin's name
	Others   bool    // the sale has payments that are not this provider's
	Partial  bool    // a part of it was made for certain
	Split    []int64 // how the form would split it now; nil: it named one payment
	Payments []refundPayment
	Loose    int64 // recorded, but not known on which payment
	SureOff  int64 // confirmed, but not known on which payment
	Parts    int64 // full amounts of the other refunds made only in part
	Open     []weighed
	Closed   []weighed // answered "nothing is missing": looked at when nothing else fits

	Returns    []data.RecordedReturn
	NotChecked bool // another till may have a return this one does not know
	OtherTills bool // the shop has other tills
}

// Recorded is what this till has recorded for the sale, over all payments.
func (p refundPicture) Recorded() (sum int64) {
	for _, x := range p.Payments {
		sum += x.Recorded
	}
	return sum + p.Loose
}

// Judge says what the provider's totals, one per payment, mean for this refund,
// and where to record it. It looks for every set of the sale's open refunds that
// explains what is not recorded, on every payment. Refunds of the same amount on
// the same payment can stand for each other: the books are right.
func (p refundPicture) Judge(totals []int64) (res refundResult, place int) {
	if len(totals) != len(p.Payments) {
		return refundUnclear, noPlace
	}
	short, rest := make([]int64, len(totals)), -p.Loose-p.SureOff
	for i, x := range p.Payments {
		short[i] = totals[i] - x.Recorded - x.Sure
		if short[i] < 0 {
			return refundBelow, noPlace
		}
		rest += short[i]
	}
	if rest < 0 {
		return refundBelow, noPlace
	}
	res, place, fits := p.fit(short, p.Open)
	if !fits && len(p.Closed) > 0 {
		res, place, _ = p.fit(short, slices.Concat(p.Open, p.Closed))
	}
	return res, place
}

func (p refundPicture) fit(short []int64, others []weighed) (res refundResult, place int, fits bool) {
	if len(others) > refundOpenMax {
		return refundUnclear, noPlace, true
	}
	left := func(n int64) bool { // n is made up of the refunds made in part
		return n == 0 && p.Parts == 0 || n > 0 && n <= p.Parts
	}
	lo, hi := len(others)+2, -1 // how many refunds like this one were made
	see := func(n int) { lo, hi = min(lo, n), max(hi, n) }
	var places []int
	for set := range 1 << len(others) {
		r, off, same := slices.Clone(short), p.Loose+p.SureOff, 0
		take := func(w weighed) bool {
			if w.On < 0 {
				off += w.Amount
				return true
			}
			r[w.On] -= w.Amount
			return r[w.On] >= 0
		}
		ok := true
		for i, w := range others {
			if set&(1<<i) != 0 {
				ok = ok && take(w)
				if w == p.This && !p.Partial {
					same++
				}
			}
		}
		if !ok {
			continue
		}
		n := sum(r) - off
		switch {
		case p.Partial && n > 0 && n < p.This.Amount+p.Parts:
			see(0)
		case !p.Partial && left(n):
			see(same)
		}
		at := p.placeOf(r, off)
		if take(p.This) && left(sum(r)-off) {
			see(same + 1)
			places = append(places, at)
		}
	}
	switch {
	case hi < 0:
		return refundUnclear, noPlace, false
	case lo > 0 && places[0] != noPlace && len(slices.Compact(places)) == 1:
		return refundMissing, places[0], true
	case hi == 0 && !p.Partial:
		return refundNotMissing, noPlace, true
	}
	return refundUnclear, noPlace, true
}

// placeOf says which payment gets this refund, when r is missing on the payments
// and off of it belongs to others: the one it was sent to; else the only one where
// something is missing; else the payments it was split over, if exactly those
// parts are missing.
func (p refundPicture) placeOf(r []int64, off int64) int {
	if p.This.On >= 0 {
		return asSent
	}
	on, n := noPlace, 0
	for i, a := range r {
		if a > 0 {
			on, n = i, n+1
		}
	}
	switch {
	case n == 1 && p.Payments[on].Method == p.Method:
		return on
	case n > 1 && off == 0 && p.Parts == 0 && slices.Equal(r, p.Split):
		return asSent
	}
	return noPlace
}

func sum(l []int64) (n int64) {
	for _, a := range l {
		n += a
	}
	return n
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
func (p refundPicture) mustLook(totals []int64) bool {
	return p.NotChecked && sum(totals) > p.Recorded()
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

// PaymentLabel names payment i for the manager: amount, method, provider, card
// ending, time and the end of the provider's reference, as far as they are stored.
func (p refundPicture) PaymentLabel(i int, currency, locale string, methods map[string]string) string {
	x := p.Payments[i]
	if x.ID == "" { // no payment of this provider is known
		return ""
	}
	parts := []string{httpx.FormatMoneyInDisplay(x.Amount, strings.ToUpper(currency), locale)}
	method := httpx.MethodLabel(locale, methods, x.Method)
	parts = append(parts, method)
	if p.Provider != "" && p.Provider != method {
		parts = append(parts, p.Provider)
	}
	if end := cardEnding(x.Card); end != "" {
		parts = append(parts, fmt.Sprintf(httpx.T(locale, "pay.attention.total.card_ending"), end))
	}
	if at, err := parsePaidAt(x.PaidAt); err == nil {
		parts = append(parts, httpx.FormatDateTime(at.Local(), locale))
	}
	if tail := legRefTail(x.Ref); tail != "" {
		parts = append(parts, fmt.Sprintf(httpx.T(locale, "pay.attention.total.reference_ending"), tail))
	}
	return strings.Join(parts, ", ")
}

// cardEnding is the last four digits of a masked card number, "" without them.
func cardEnding(masked string) string {
	masked = strings.TrimSpace(masked)
	if len(masked) < 4 {
		return ""
	}
	end := masked[len(masked)-4:]
	if strings.Trim(end, "0123456789") != "" {
		return ""
	}
	return end
}

func parsePaidAt(s string) (time.Time, error) {
	if at, err := time.Parse(time.RFC3339, s); err == nil {
		return at, nil
	}
	return time.Parse(time.DateTime, s)
}

// refundPictureOf reads the picture for refund e.
func refundPictureOf(ctx context.Context, d *common.Deps, e data.LegEntry) (refundPicture, error) {
	p := refundPicture{Method: e.MethodID}
	repo, posRepo := data.NewPaymentLegJournalRepo(d.Db), data.NewPOSRepo(d.Db)
	saleID, _ := data.RefundLegOriginalSale(e.RequestID)
	methods, err := posRepo.MethodsOfSamePlugin(ctx, e.MethodID)
	if err != nil {
		return p, err
	}
	facts, err := repo.RefundFacts(ctx, e.RequestID)
	if err != nil {
		return p, err
	}
	p.Partial = facts.Partial
	detail, _, err := posRepo.GetSaleDetailByID(ctx, saleID)
	if err != nil {
		return p, err
	}
	for _, x := range detail.Payments {
		if slices.Contains(methods, x.Method) {
			p.Payments = append(p.Payments, refundPayment{ID: x.ID, Method: x.Method, Card: x.MaskedPAN, Ref: x.TraceID, PaidAt: x.PaidAt, Amount: x.Amount})
		} else {
			p.Others = true
		}
	}
	if p.Provider, err = posRepo.PluginNameOfMethod(ctx, e.MethodID); err != nil {
		return p, err
	}
	if len(p.Payments) == 0 { // paid another way, or the sale is not here: one total
		p.Payments = []refundPayment{{Method: e.MethodID}}
	}
	if err := p.readReturns(ctx, d, saleID, methods); err != nil {
		return p, err
	}
	// on finds the payment a refund was sent to, by the form it was sent with.
	on := func(l data.LegEntry) (int, error) {
		c, ok, err := data.NewRefundLegChoicesRepo(d.Db).Get(ctx, l.RequestID)
		if err != nil {
			return asSent, err
		}
		if ok {
			if i := slices.IndexFunc(p.Payments, func(x refundPayment) bool { return x.ID != "" && x.ID == c.RefundLeg }); i >= 0 {
				return i, nil
			}
		}
		return p.onlyOne(l.MethodID), nil
	}
	i, err := on(e)
	if err != nil {
		return p, err
	}
	p.This = weighed{e.AmountMinor, i}
	if i < 0 {
		if p.Split, err = p.splitNow(ctx, posRepo, detail, e); err != nil {
			return p, err
		}
	}
	legs, err := repo.UnrecordedRefundLegs(ctx, saleID)
	if err != nil {
		return p, err
	}
	for _, l := range legs {
		if l.RequestID == e.RequestID || !slices.Contains(methods, l.MethodID) {
			continue
		}
		i, err := on(l)
		if err != nil {
			return p, err
		}
		switch w := (weighed{l.AmountMinor, i}); {
		case l.Facts.Partial:
			p.Parts += l.AmountMinor
		case refundDecisionOf(l) == refundDecisionUnrecorded && i >= 0: // closed as made, without a return
			p.Payments[i].Recorded += l.AmountMinor
		case refundDecisionOf(l) == refundDecisionUnrecorded:
			p.Loose += l.AmountMinor
		case l.Facts.Confirmed && i >= 0:
			p.Payments[i].Sure += l.AmountMinor
		case l.Facts.Confirmed:
			p.SureOff += l.AmountMinor
		case refundDecisionOf(l) == refundDecisionNotRefunded:
			p.Closed = append(p.Closed, w)
		default:
			p.Open = append(p.Open, w)
		}
	}
	return p, nil
}

// onlyOne is the index of the only payment by method, -1 when there are more.
func (p refundPicture) onlyOne(method string) int {
	if len(p.Payments) == 1 {
		return 0
	}
	on := -1
	for i, x := range p.Payments {
		if x.Method == method {
			if on >= 0 {
				return -1
			}
			on = i
		}
	}
	return on
}

// readReturns reads the returns of the sale, and on which payment each is.
func (p *refundPicture) readReturns(ctx context.Context, d *common.Deps, saleID string, methods []string) (err error) {
	repo := data.NewPaymentLegJournalRepo(d.Db)
	if p.Returns, err = repo.RecordedReturns(ctx, saleID, methods); err != nil {
		return err
	}
	now := time.Now()
	if d.SyncPrimaryURL(ctx) == "" {
		p.NotChecked = !otherTillsSeen(ctx, d, now)
		tills, err := data.NewTillsRepo(d.Db).ListTills(ctx)
		if err != nil {
			return err
		}
		p.OtherTills = len(tills) > 0
	} else {
		p.OtherTills = true
		copied, err := data.NewSalesMirrorRepo(d.Db).RecordedReturns(ctx, saleID, methods)
		if err != nil {
			return err
		}
		for _, l := range copied {
			if !slices.ContainsFunc(p.Returns, func(o data.RecordedReturn) bool { return o.SaleID == l.SaleID }) {
				p.Returns = append(p.Returns, l)
			}
		}
		salesMirrorPullerRef.Lock()
		puller := salesMirrorPullerRef.p
		salesMirrorPullerRef.Unlock()
		p.NotChecked = puller == nil || !salesCopyCurrent(puller.Status(ctx), now)
	}
	parts, err := repo.ReturnedPerPayment(ctx, saleID)
	if err != nil {
		return err
	}
	for _, r := range p.Returns {
		known := int64(0)
		for _, x := range p.Payments {
			known += parts[r.SaleID][x.ID]
		}
		switch {
		case len(p.Payments) == 1:
			p.Payments[0].Recorded += r.Amount
		case known == r.Amount:
			for i, x := range p.Payments {
				p.Payments[i].Recorded += parts[r.SaleID][x.ID]
			}
		default: // no payment is kept with it: another till's, or its method's only one
			for method, amount := range r.ByMethod {
				if i := p.onlyOne(method); i >= 0 {
					p.Payments[i].Recorded += amount
				} else {
					p.Loose += amount
				}
			}
		}
	}
	return nil
}

// splitNow is how POST /api/refund splits refund e over the payments of its
// method, in the order they were paid.
func (p refundPicture) splitNow(ctx context.Context, repo *data.POSRepo, detail data.SaleDetail, e data.LegEntry) ([]int64, error) {
	legs, err := refundLegsFor(ctx, repo, detail, e.MethodID)
	if err != nil {
		return nil, err
	}
	caps := make([]int64, len(legs))
	for i, l := range legs {
		caps[i] = l.Remaining
	}
	out := make([]int64, len(p.Payments))
	for i, a := range allocateRefundAcrossLegs(e.AmountMinor, caps) {
		if at := slices.IndexFunc(p.Payments, func(x refundPayment) bool { return x.ID == legs[i].PaymentID }); at >= 0 {
			out[at] = a
		}
	}
	return out, nil
}

// typedTotal is what a manager entered, one total per payment of the sale, with
// what the PIN dialog showed for it.
type typedTotal struct {
	Minor []int64
	Seen  string
}

// seen names what a manager is shown for the totals: the answer is accepted only
// while it is still that.
func (p refundPicture) seen(totals []int64) string {
	res, place := p.Judge(totals)
	typed, recorded := make([]string, len(totals)), make([]string, len(p.Payments))
	for i, a := range totals {
		typed[i] = strconv.FormatInt(a, 10)
	}
	for i, x := range p.Payments {
		recorded[i] = strconv.FormatInt(x.Recorded, 10)
	}
	if len(p.Payments) == 1 {
		return fmt.Sprintf("%s:%d:%s", typed[0], p.Recorded(), res)
	}
	return fmt.Sprintf("%s:%s,%d:%s:%d", strings.Join(typed, ","), strings.Join(recorded, ","), p.Loose, res, place)
}

var errRefundTotalsMissing = errors.New("not one total per payment of the sale")

func (p refundPicture) readTotals(r *http.Request, e data.LegEntry, locale string) ([]int64, error) {
	_ = r.PostFormValue("provider_total") // parses the form
	raw := r.PostForm["provider_total"]
	if len(raw) != len(p.Payments) {
		return nil, errRefundTotalsMissing
	}
	out := make([]int64, len(raw))
	for i, s := range raw {
		n, err := httpx.ParseMoneyMajorIn(s, saleCurrencyDecimals(e.Currency), locale)
		if err != nil {
			return nil, err
		}
		out[i] = n
	}
	return out, nil
}

// refundTotalSummary weighs the typed totals and returns the PIN dialog's text
// and what it stands for. It is called every time the dialog may be shown, also
// after a wrong PIN. Totals that give no answer are refused here, and so are ones
// that no longer mean what the dialog said; then ok is false and the answer is
// written.
func refundTotalSummary(w http.ResponseWriter, r *http.Request, d *common.Deps, e data.LegEntry) (summary, seen string, ok bool) {
	locale := httpx.ResolveLocale(w, r)
	fail := func(status int, key string) (string, string, bool) {
		writeLegCard(w, r, d, status, httpx.T(locale, key), true, true)
		return "", "", false
	}
	facts, err := data.NewPaymentLegJournalRepo(d.Db).RefundFacts(r.Context(), e.RequestID)
	var p refundPicture
	if err == nil {
		p, err = refundPictureOf(r.Context(), d, e)
	}
	if err != nil {
		logging.L().Errorf("payment legs resolve: %v", err)
		return fail(http.StatusInternalServerError, "common.error.server")
	}
	switch {
	case refundDecisionOf(e) == refundDecisionRefunded:
		return fail(http.StatusConflict, "pay.attention.refund_decision.booked_stays")
	case !data.RefundDecisionOpen(e):
		return fail(http.StatusConflict, "pay.attention.not_resolvable")
	case facts.Confirmed:
		return fail(http.StatusConflict, "pay.attention.refund_decision.provider_confirmed")
	}
	totals, err := p.readTotals(r, e, locale)
	switch {
	case err != nil && len(p.Payments) > 1:
		return fail(http.StatusBadRequest, "pay.attention.total.invalid_many")
	case err != nil:
		return fail(http.StatusBadRequest, "pay.attention.total.invalid")
	}
	seen = p.seen(totals)
	if was := r.PostFormValue("total_seen"); was != "" && was != seen {
		return fail(http.StatusConflict, "pay.attention.total.changed")
	}
	money := func(minor int64) string {
		return httpx.FormatMoneyInDisplay(minor, strings.ToUpper(e.Currency), locale)
	}
	total, recorded := sum(totals), p.Recorded()
	perPayment := ""
	if len(p.Payments) > 1 {
		for i, x := range p.Payments {
			perPayment += " " + fmt.Sprintf(httpx.T(locale, "pay.attention.total.per_payment"), i+1, money(totals[i]), money(x.Recorded))
		}
		if p.Loose > 0 {
			perPayment += " " + fmt.Sprintf(httpx.T(locale, "pay.attention.total.per_payment_unknown"), money(p.Loose))
		}
	}
	key := ""
	switch res, _ := p.Judge(totals); {
	case res == refundBelow:
		return fail(http.StatusConflict, "pay.attention.total.below")
	case res == refundUnclear:
		key = "pay.attention.total.unclear"
		if p.Partial {
			key = "pay.attention.total.unclear_part"
		}
		renderLegCard(w, r, d, http.StatusConflict, legCardView{ShowList: true, FlashWarn: true, Unbookable: e.RequestID,
			Flash: fmt.Sprintf(httpx.T(locale, key), money(total), money(recorded), money(total-recorded)) + perPayment})
		return "", "", false
	case p.mustLook(totals) && r.PostFormValue("other_tills_looked") == "":
		return fail(http.StatusConflict, "pay.attention.total.look_first")
	case res == refundMissing:
		key = "pay.attention.total.summary_made"
	case p.Uncounted() != "":
		key = "pay.attention.total.summary_held"
	case total > recorded:
		key = "pay.attention.total.summary_other"
	default:
		key = "pay.attention.total.summary_none"
	}
	method := httpx.MethodLabel(locale, paymentMethodLabels(r.Context(), d, locale), e.MethodID)
	return fmt.Sprintf(httpx.T(locale, key), money(total), money(recorded), money(e.AmountMinor), method) + perPayment, seen, true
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
