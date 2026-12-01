package pages

import (
	"context"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/devicepay"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// On-reader app routes (ADR-0235). Neutral names only: the four provider
// settings URLs live in the Kotlin shell, never in Go or a template.

// readerSettingsTargets is the closed set of names the page may ask the shell
// to open. The shell maps each to one fixed constant of its own.
var readerSettingsTargets = map[string]bool{
	"reader_settings": true,
	"network":         true,
	"registration":    true,
	"appearance":      true,
}

func registerReaderApp(mux *http.ServeMux, d *common.Deps) {
	// The cashier's Cancel on #reader-paying (ux U-1). It only REQUESTS a
	// cancel of the collect in flight; the pending tender request answers with
	// the native verdict (cancelled, or approved/pending when the card was
	// already read) and swaps the basket, so no state is invented here.
	// Reader app only (tester N1, architect s7 "the channel IS the switch"):
	// 404 on every other build, so a phone's in-flight Tap to Pay collect
	// cannot be cancelled through it (the phone uses /pay/tap/check cancel=1).
	mux.HandleFunc("POST /pay/tap/cancel", func(w http.ResponseWriter, r *http.Request) {
		if !buildinfo.OnReaderApp() {
			http.NotFound(w, r)
			return
		}
		if !tapSignedIn(w, r) {
			return
		}
		devicepay.CancelActive()
		w.WriteHeader(http.StatusNoContent)
	})

	// The shell asks this (with the page's cookie) before it opens one of the
	// reader's own settings screens: the manager permission is enforced here,
	// not by the link being visible. 204 = the shell may launch its constant
	// for this name; 403 = not a manager; 404 off the reader app.
	mux.HandleFunc("POST /api/reader/open-settings", func(w http.ResponseWriter, r *http.Request) {
		if !buildinfo.OnReaderApp() {
			http.NotFound(w, r)
			return
		}
		if !canPerform(d, r, "settings") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_ = r.ParseForm()
		if !readerSettingsTargets[r.Form.Get("name")] {
			http.Error(w, "unknown target", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// The link target of the drawer / settings rows. The shell intercepts the
	// navigation before it reaches here; this answers a plain browser (no
	// shell) with nothing to do, never a page.
	mux.HandleFunc("GET /reader/open/{name}", func(w http.ResponseWriter, r *http.Request) {
		if !buildinfo.OnReaderApp() || !readerSettingsTargets[r.PathValue("name")] {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// readerRecordOnlyCard (ux.md round 2 R2.1, ut-docs#7093 D5): on the reader
// app a card-type method that does not go through the built-in reader (the
// seeded "card", "card_external", any plugin card method) would only RECORD a
// card payment, and the reader has no other terminal to take it on (ADR-0235
// Decision 2). Never offered there, never accepted. False on every other
// build, so nothing changes off the reader.
func readerRecordOnlyCard(ctx context.Context, d *common.Deps, m data.PaymentMethod) bool {
	if !buildinfo.OnReaderApp() || !strings.EqualFold(strings.TrimSpace(m.Type), "card") {
		return false
	}
	_, isTap := tapEntry(ctx, d, m.ID)
	return !isTap
}

// withoutReaderRecordOnlyCards drops readerRecordOnlyCard methods (the Pay
// grid and the Split list). Off the reader it returns ms unchanged.
func withoutReaderRecordOnlyCards(ctx context.Context, d *common.Deps, ms []data.PaymentMethod) []data.PaymentMethod {
	if !buildinfo.OnReaderApp() {
		return ms
	}
	out := make([]data.PaymentMethod, 0, len(ms))
	for _, m := range ms {
		if !readerRecordOnlyCard(ctx, d, m) {
			out = append(out, m)
		}
	}
	return out
}

// readerOffersTapMethod reports whether the grid still carries a tap entry
// of its own (a tap method not handled by the one "Card reader" button).
func readerOffersTapMethod(ctx context.Context, d *common.Deps, ms []data.PaymentMethod) bool {
	for _, m := range ms {
		if _, isTap := tapEntry(ctx, d, m.ID); isTap {
			return true
		}
	}
	return false
}

// readerCardGate is the server side of R2.1 (defence in depth: a crafted
// request, a stale page, a Split leg). On the reader any leg on a record-only
// card method is refused before any fiscal start, journal or authorize, with
// the existing "not ready" start failure: nothing is recorded, the basket is
// not locked. The method's type is read whatever its active state (an
// inactive "card" row would otherwise still be written). A read failure
// refuses (fail closed). No-op off the reader.
func readerCardGate(ctx context.Context, d *common.Deps, methods []string) error {
	if !buildinfo.OnReaderApp() {
		return nil
	}
	repo := data.NewPOSRepo(d.Db)
	for _, id := range methods {
		typ, _, err := repo.PaymentMethodType(ctx, id)
		if err != nil || readerRecordOnlyCard(ctx, d, data.PaymentMethod{ID: id, Type: typ}) {
			return &tapStartFailedError{Method: id, NotReady: true}
		}
	}
	return nil
}
