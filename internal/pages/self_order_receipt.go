package pages

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/print"
)

// The kiosk's "Print receipt" (owner 2026-12-29). The kiosk's routes are
// anonymous, so the button never names a receipt: it carries a random ticket
// for the one order just paid, good for one printed copy and a short time.
const (
	kioskReceiptFor   = 3 * time.Minute
	kioskReceiptTries = 3
	kioskReceiptMax   = 200
)

type kioskReceipt struct {
	receiptNo, locale string
	expires           time.Time
	tries             int
	busy, auto        bool
}

type kioskReceipts struct {
	mu   sync.Mutex
	open map[string]*kioskReceipt
}

func newKioskReceipts() *kioskReceipts { return &kioskReceipts{open: map[string]*kioskReceipt{}} }

// add returns the ticket for receiptNo, "" when none can be given.
func (k *kioskReceipts) add(receiptNo, locale string, auto bool, now time.Time) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	for id, t := range k.open {
		if !t.busy && now.After(t.expires) {
			delete(k.open, id)
		}
	}
	if len(k.open) >= kioskReceiptMax {
		return ""
	}
	id := hex.EncodeToString(b)
	k.open[id] = &kioskReceipt{receiptNo: receiptNo, locale: locale, auto: auto, expires: now.Add(kioskReceiptFor)}
	return id
}

// take claims the ticket for one print; done(ok) ends it. ok=false when it is
// unknown, spent, out of time or printing already.
func (k *kioskReceipts) take(id string, now time.Time) (receiptNo, locale string, done func(printed bool), ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	t := k.open[id]
	if t == nil || t.busy || now.After(t.expires) {
		return "", "", nil, false
	}
	t.busy = true
	t.tries++
	return t.receiptNo, t.locale, func(printed bool) {
		k.mu.Lock()
		defer k.mu.Unlock()
		t.busy = false
		if printed || t.tries >= kioskReceiptTries {
			delete(k.open, id)
		}
	}, true
}

// peek returns the ticket's order without using it up.
func (k *kioskReceipts) peek(id string, now time.Time) (auto, ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	t := k.open[id]
	if t == nil || now.After(t.expires) {
		return false, false
	}
	return t.auto, true
}

// offerKioskReceipt gives the confirmation screen its receipt ticket, "" when
// no receipt can come out here: no printer, or this till may not hand out
// customer documents (ADR-0124).
func offerKioskReceipt(ctx context.Context, d *common.Deps, k *kioskReceipts, receiptNo, locale string) string {
	if customerDocumentsSuppressed(ctx, d) {
		return ""
	}
	cfg, err := printerConfigChecked(ctx, d)
	if err != nil || !cfg.Enabled() {
		return ""
	}
	return k.add(receiptNo, locale, cfg.AutoPrint, time.Now())
}

// The states of the confirmation screen's receipt part.
const (
	kioskReceiptOffer    = "offer"    // the button
	kioskReceiptPrinting = "printing" // the shop prints every receipt by itself
	kioskReceiptPrinted  = "printed"
	kioskReceiptNoPaper  = "no_paper"
	kioskReceiptFailed   = "failed"
)

// kioskPaperSettle lets the printer pull the receipt before it is asked again:
// a roll that ends half way is told to the customer too.
var kioskPaperSettle = 1500 * time.Millisecond

func registerSelfOrderReceipt(mux *http.ServeMux, d *common.Deps, k *kioskReceipts) {
	limiter := newPairRateLimiter(time.Minute, 30)
	render := func(w http.ResponseWriter, r *http.Request, state, ticket string) {
		w.Header().Set("Cache-Control", "no-store")
		if state == kioskReceiptFailed || state == kioskReceiptNoPaper {
			// 4xx: the kiosk page shows these answers (htmx:beforeSwap).
			w.WriteHeader(http.StatusConflict)
		}
		httpx.RenderPartial("ui/partials/self_order_receipt.html", map[string]any{"State": state, "Ticket": ticket})(w, r)
	}

	// What the confirmation screen shows once the printer was asked.
	mux.HandleFunc("GET /api/self-order/receipt/{ticket}", func(w http.ResponseWriter, r *http.Request) {
		ticket := r.PathValue("ticket")
		auto, ok := k.peek(ticket, time.Now())
		if !ok || !limiter.allow(sourceOf(r)) {
			render(w, r, kioskReceiptFailed, "")
			return
		}
		switch {
		case print.ReceiptPaper(r.Context(), printerConfig(r.Context(), d)).CannotPrint():
			render(w, r, kioskReceiptNoPaper, "")
		case auto:
			render(w, r, kioskReceiptPrinting, "")
		default:
			render(w, r, kioskReceiptOffer, ticket)
		}
	})

	mux.HandleFunc("POST /api/self-order/receipt/{ticket}", func(w http.ResponseWriter, r *http.Request) {
		if !limiter.allow(sourceOf(r)) {
			render(w, r, kioskReceiptFailed, "")
			return
		}
		receiptNo, locale, done, ok := k.take(r.PathValue("ticket"), time.Now())
		if !ok {
			render(w, r, kioskReceiptFailed, "")
			return
		}
		// The paper comes out even if the customer walks away.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancel()
		cfg := printerConfig(ctx, d)
		state, reason := kioskReceiptPrinted, ""
		if print.ReceiptPaper(ctx, cfg).CannotPrint() {
			state, reason = kioskReceiptNoPaper, "no paper, or printer not reachable"
		} else if _, err := printReceiptWith(ctx, d, receiptNo, locale, receiptPrintOpts{}); err != nil {
			state, reason = kioskReceiptFailed, err.Error()
			if errors.Is(err, errCustomerDocumentsSuppressed) {
				reason = ""
			}
		} else {
			time.Sleep(kioskPaperSettle)
			if print.ReceiptPaper(ctx, cfg) == print.PaperOut {
				state, reason = kioskReceiptNoPaper, "paper ran out"
			}
		}
		done(state == kioskReceiptPrinted)

		wctx, wcancel := recordPrintFailureCtx()
		defer wcancel()
		now := time.Now().UTC().Format(time.RFC3339)
		repo := data.NewPOSRepo(d.Db)
		_ = repo.InsertAudit(wctx, nil, "kiosk", "sale", receiptNo, "receipt_printed_at_kiosk",
			map[string]any{"ok": state == kioskReceiptPrinted, "error": reason}, now, "")
		switch {
		case state == kioskReceiptPrinted:
			_ = repo.SetReceiptPrintFailed(wctx, receiptNo, "")
		case reason != "":
			_ = repo.SetReceiptPrintFailed(wctx, receiptNo, now) // staff see it on /orders
		}
		render(w, r, state, "")
	})
}
