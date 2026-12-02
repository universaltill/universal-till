package pages

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/print"
)

// kitchenStation is the internal identifier and audit/failure-label for the
// DEFAULT kitchen ticket (unrouted lines, or every line when no kitchen
// stations are configured) — the "station" field written to InsertAudit
// calls and kitchenSendFailure.Station. It stays a FIXED, un-translated
// string on purpose: audits/logs need to stay grep-friendly and
// locale-independent regardless of the shop's configured language. The
// PRINTED ticket header for the default bucket is translated separately in
// kitchenTicketFor via the kitchen.ticket.station_default i18n key
// (ut-docs#261) so kitchen staff read it in their own language. Station-
// routed tickets print+audit the station's own shop-entered name instead
// (data.KitchenStation.Name, ut-docs#516) — that's the shop's own text,
// never translated, untouched by this card.
const kitchenStation = "KITCHEN"

// kitchenOrderTypeLabel translates a persisted sale order_type for display
// on a kitchen ticket. "" (dine-in) stays "" — printing nothing is the
// product decision (ut-docs#261), not a missing translation. Only
// pos.OrderTypeTakeaway ("takeaway") exists in the domain today; an
// unrecognized future value falls back to the raw string rather than
// erroring, so a new order type added later degrades to un-translated
// English instead of breaking kitchen printing. charset selects the
// ASCII-safe fallback below.
func kitchenOrderTypeLabel(locale, charset, orderType string) string {
	switch orderType {
	case "":
		return ""
	case pos.OrderTypeTakeaway:
		return kitchenTicketText(locale, charset, "basket.order_type.takeaway")
	case pos.OrderTypeMixed:
		// ADR-0073: a mixed sale prints a translated header and each
		// line carries its own marker (kitchenItemsFor).
		return kitchenTicketText(locale, charset, "basket.order_type.mixed")
	default:
		return orderType
	}
}

// kitchenLineModeLabel is the per-line marker for a MIXED sale's items
// (ut-docs#1181, ADR-0073 Decision 7). Uniform sales get "" for every line
// so their ticket bytes are unchanged.
func kitchenLineModeLabel(locale, charset, saleOrderType, lineOrderType string) string {
	if saleOrderType != pos.OrderTypeMixed {
		return ""
	}
	if lineOrderType == pos.OrderTypeTakeaway {
		return kitchenTicketText(locale, charset, "basket.order_type.takeaway")
	}
	return kitchenTicketText(locale, charset, "basket.order_type.dine_in")
}

// kitchenTicketText translates key for locale, with a printer-safe fallback
// (review finding, ut-docs#261; extended to cp858 in ut-docs#1243, to
// win1250/win1257/win1253 in ut-docs#1733, and to win1254 in ut-docs#1775):
// "ascii" and every single-byte code page can't render every script —
// encodeText (internal/print) maps
// every unmappable rune to "?" under any of them, so e.g. an ar/fa
// translation would print as a run of question marks on a cp858 printer.
// Before ut-docs#261, kitchen tickets were hardcoded English and never hit
// this path at all; now that they carry real translated text, degrade to the
// English string (always ASCII, so safe under every restricted charset)
// rather than garbage. utf8-charset setups (the default) are unaffected.
//
// A restricted charset is not automatically "Latin-only, so any non-ASCII
// text needs the fallback": win1253 (Greek) genuinely renders Greek, and
// cp858 genuinely renders every language in cp858Languages — so this checks
// actual encodability (print.Encodable) rather than assuming non-ASCII means
// unprintable, which would otherwise force a Greek shop's own kitchen
// tickets to English precisely on the locale this card exists to serve.
func kitchenTicketText(locale, charset, key string) string {
	v := httpx.T(locale, key)
	restricted := charset == "ascii" || charset == "cp858" ||
		charset == "win1250" || charset == "win1257" || charset == "win1253" ||
		charset == "win1254"
	if !restricted || isASCII(v) || print.Encodable(v, charset) {
		return v
	}
	return httpx.T("en", key)
}

func isASCII(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return true
}

// buildKitchenTicket assembles the legacy single kitchen ticket for a
// completed sale: item names + quantities, order number, order type and
// timestamp, no prices. Kept as the canonical zero-stations ticket — with no
// kitchen stations configured, printKitchen sends exactly these bytes
// (pinned by TestPrintKitchen_ZeroStations_ByteIdenticalLegacyTicket).
//
// Test-only-reachable by design, kept deliberately (ut-docs#1566 — on
// scripts/ci/deadcode-baseline.txt, not a deletion candidate): production
// printing goes through printKitchen → buildKitchenTargets (ut-docs#516/
// #2098 station routing), which assembles every ticket from the same
// kitchenTicketFor/kitchenItemsFor this wraps. It stays for two reasons.
// It is the INDEPENDENT oracle for the byte-identical pin above — deriving
// the expected bytes from buildKitchenTargets' own default bucket would
// compare printKitchen against itself and prove nothing. And the
// ticket-content tests (kitchen_print_test.go, line_order_type_test.go)
// assert on modifiers/order-type/charset through it without the
// station-routing fixtures buildKitchenTargets needs.
func buildKitchenTicket(ctx context.Context, d *common.Deps, receiptNo string) (print.KitchenTicket, error) {
	detail, ok, err := data.NewPOSRepo(d.Db).GetSaleDetail(ctx, receiptNo)
	if err != nil {
		return print.KitchenTicket{}, err
	}
	if !ok {
		return print.KitchenTicket{}, fmt.Errorf("receipt %s not found", receiptNo)
	}
	cfg := printerConfig(ctx, d)
	locale := httpx.DefaultLocale()
	return kitchenTicketFor(detail, cfg, locale, kitchenStation, true, kitchenItemsFor(detail, cfg, locale, detail.Lines)), nil
}

// kitchenTicketFor assembles one ticket from a sale's header fields, a
// station header and a subset of the sale's lines. Shared by the legacy
// single-ticket path and the per-station tickets so their byte layout can
// never drift apart. locale resolves the ticket's translated text
// (ut-docs#261) — callers pass httpx.DefaultLocale() (the shop's
// configured locale; there's no per-cashier request to resolve from here,
// these tickets are built server-side). isDefault is an explicit flag, NOT
// a `station == kitchenStation` string comparison (review finding,
// ut-docs#261): a shop can name a real station "KITCHEN" (no name
// validation in kitchen_stations_repo.go), and comparing by value would
// wrongly translate that shop's own text — exactly the case this ticket's
// own comment says must never happen.
func kitchenTicketFor(detail data.SaleDetail, cfg print.Config, locale, station string, isDefault bool, items []print.KitchenItem) print.KitchenTicket {
	header := station
	if isDefault {
		header = kitchenTicketText(locale, cfg.Charset, "kitchen.ticket.station_default")
	}
	return print.KitchenTicket{
		Station: header,
		// ut-docs#1817: DisplayNo is the short customer-facing order
		// number, already resolved to ReceiptNo when the sale has none.
		OrderNo:    detail.DisplayNo,
		OrderLabel: kitchenTicketText(locale, cfg.Charset, "kitchen.ticket.order_label"),
		OrderType:  kitchenOrderTypeLabel(locale, cfg.Charset, detail.OrderType),
		// Table (ut-docs#820, ADR-0054): detail.TableLabel is already
		// resolved by GetSaleDetail's join against `tables` -- "" when no
		// table was assigned, which print.KitchenTicket already treats as
		// "print nothing" (see its own doc comment).
		Table:     detail.TableLabel,
		Timestamp: detail.CreatedAt,
		Charset:   cfg.Charset,
		Items:     items,
	}
}

func kitchenItemsFor(detail data.SaleDetail, cfg print.Config, locale string, lines []data.SaleDetailLine) []print.KitchenItem {
	var items []print.KitchenItem
	for _, l := range lines {
		items = append(items, print.KitchenItem{
			// Latin digits regardless of locale, same ESC/POS text-mode
			// constraint as the sale receipt (print_api.go) — grouping/
			// decimal convention still follows locale (ut-docs#1130).
			Qty:       httpx.FormatQtyLatin(l.Qty, locale),
			Name:      l.Name,
			Modifiers: l.Modifiers,
			Mode:      kitchenLineModeLabel(locale, cfg.Charset, detail.OrderType, l.OrderType),
		})
	}
	return items
}

// kitchenTarget is one destination ticket: a station header, the printer
// address to send to, and the sale lines routed there.
type kitchenTarget struct {
	station   string // ticket header + audit label
	isDefault bool   // the unrouted/legacy bucket, not a real shop station (ut-docs#261)
	address   string
	items     []print.KitchenItem
	rendered  []byte // ESC/POS bytes, rendered at build time
}

// kitchenSendFailure reports one target that could not be printed; Station
// is the station name (or the default KITCHEN constant for the fallback
// bucket) for audits and operator feedback.
type kitchenSendFailure struct {
	Station string
	Err     error
}

// kitchenLineFilter (ut-docs#2703) narrows which sale lines -- and how much
// of each -- a kitchen print sends. i is the line's position in the sale
// (line_no order). It returns the line to print (Qty possibly reduced) and
// false to leave it off the ticket. nil means "every line, in full".
type kitchenLineFilter func(i int, l data.SaleDetailLine) (data.SaleDetailLine, bool)

// kitchenDeltaFilter (ut-docs#2703) builds the tender-time filter from the
// basket lines as they stood when the sale was completed: each line prints
// only what the kitchen does not already have (pos.KitchenPendingQty), so a
// table-QR order printed at checkout prints just the items the cashier
// added after recalling it. Sale lines are written 1:1 and in order from
// these basket lines (both tender handlers build SaleInput.Lines from one
// engine.Lines() read and pass this filter over that SAME slice), so
// position i maps line to line; the SKU check is
// defence in depth -- on any mismatch the line prints in full, because a
// duplicate ticket is recoverable and a lost one is not. nil (no filter)
// when nothing was ever sent, which is every basket except a recalled
// table order: the print is then exactly what it always was.
func kitchenDeltaFilter(lines []pos.BasketLine) kitchenLineFilter {
	anySent := false
	for _, l := range lines {
		if l.KitchenSentQty > 0 {
			anySent = true
			break
		}
	}
	if !anySent {
		return nil
	}
	return func(i int, l data.SaleDetailLine) (data.SaleDetailLine, bool) {
		if i >= len(lines) || lines[i].SKU != l.SKU {
			return l, true
		}
		pending := pos.KitchenPendingQty(lines[i])
		if pending <= 0 {
			return l, false
		}
		l.Qty = pending
		return l, true
	}
}

// buildKitchenTargets resolves station routing for a sale (ut-docs#516) and
// groups its lines into one ticket per destination:
//
//   - a line whose item resolves to stations (item routes override category
//     routes — data.POSRepo.ResolveKitchenStations owns that precedence)
//     appears on each of those stations' tickets — a line routed to two
//     stations is deliberately duplicated on both;
//   - a line that resolves to no station falls into ONE shared default
//     bucket: Station "KITCHEN", sent to the legacy printer.kitchen_addr —
//     with zero stations configured this is the entire sale, byte-identical
//     to the pre-#516 single ticket.
//
// Station tickets come first (sorted by name, deterministic), the default
// bucket last. Only stations that print (destination 'printer' or 'both' —
// data.KitchenStation.PrintsTickets) receive tickets; a 'display'-only
// station (ut-docs#544) shows its orders on a kitchen screen instead, so a
// line whose every resolved station is display-only joins the default
// bucket rather than silently vanishing — exactly as it did before the
// display type had a UI.
//
// stationID, when non-empty, scopes the result to that ONE station's own
// ticket (ut-docs#2098): a line that resolves to a real station but not
// THIS one is dropped entirely — it still counts as "routed" so it never
// leaks into the default bucket, it just isn't this station's business.
// The default bucket itself is never returned under a station filter: it
// has no real KitchenStation.ID to match, and a per-station board (the
// only caller that ever passes one) never wants "everything unrouted"
// mixed into its own resend. Empty stationID keeps the original
// unfiltered, every-destination behavior used by the shop-wide /orders
// board and by the automatic post-sale print.
//
// filter (ut-docs#2703) optionally narrows which lines -- and how much of
// each -- are sent, applied before routing so a delta print goes through
// exactly the same station routing as a full one; nil = every line in full.
func buildKitchenTargets(ctx context.Context, d *common.Deps, receiptNo, stationID string, filter kitchenLineFilter) ([]kitchenTarget, error) {
	repo := data.NewPOSRepo(d.Db)
	detail, ok, err := repo.GetSaleDetail(ctx, receiptNo)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("receipt %s not found", receiptNo)
	}
	if filter != nil {
		kept := make([]data.SaleDetailLine, 0, len(detail.Lines))
		for i, l := range detail.Lines {
			if fl, keep := filter(i, l); keep {
				kept = append(kept, fl)
			}
		}
		detail.Lines = kept
	}
	// Checked, not the plain printerConfig wrapper (ut-docs#1533, residual
	// gap left by #1153): a genuine settings-read error here used to be
	// discarded and silently fall back to defaults (wrong charset, missing
	// legacy kitchen address) instead of being noticed — unlike the
	// GetSaleDetail/ResolveKitchenStations errors right above, which
	// already propagate normally.
	cfg, err := printerConfigChecked(ctx, d)
	if err != nil {
		return nil, err
	}
	locale := httpx.DefaultLocale()

	itemIDs := make([]string, 0, len(detail.Lines))
	for _, l := range detail.Lines {
		if l.ItemID != "" {
			itemIDs = append(itemIDs, l.ItemID)
		}
	}
	routes, err := repo.ResolveKitchenStations(ctx, itemIDs)
	if err != nil {
		return nil, err
	}

	groups, defaultLines := routeKitchenLines(detail.Lines, func(l data.SaleDetailLine) string { return l.ItemID }, routes, stationID)
	var targets []kitchenTarget
	for _, g := range groups {
		targets = append(targets, kitchenTarget{
			station: g.station.Name,
			address: g.station.PrinterAddress,
			items:   kitchenItemsFor(detail, cfg, locale, g.lines),
		})
	}
	if len(defaultLines) > 0 {
		targets = append(targets, kitchenTarget{
			station:   kitchenStation,
			isDefault: true,
			address:   cfg.KitchenAddress,
			items:     kitchenItemsFor(detail, cfg, locale, defaultLines),
		})
	}
	// Render each ticket now so a per-target send failure later can't be a
	// build failure in disguise.
	for i := range targets {
		t := kitchenTicketFor(detail, cfg, locale, targets[i].station, targets[i].isDefault, targets[i].items)
		targets[i].rendered = print.RenderKitchenTicket(t)
	}
	return targets, nil
}

// printKitchen renders one kitchen ticket per routed destination and sends
// each independently, CONCURRENTLY, each on its own fresh timeout — one
// dead printer must never stop, slow down, or steal timeout budget from the
// others (offline-first; code review, ut-docs#516: a shared serial deadline
// meant 3+ unreachable network stations could starve a healthy one late in
// the list, and its audit write inherited the same expired context). Every
// failed target is audited separately (kitchen_print_failed, with the
// station label), on its own fresh background context so a caller-timeout
// can never suppress the audit row for the failure that caused it. The
// returned error is non-nil only when the tickets could not be built at all
// (sale missing, DB error); per-target send failures come back in failures
// so the manual print API can report partial success while
// printKitchenAsync ignores them. stationID scopes the resend to one
// station — see buildKitchenTargets' own doc comment (ut-docs#2098).
func printKitchen(ctx context.Context, d *common.Deps, receiptNo, actorID, stationID string) (total int, failures []kitchenSendFailure, err error) {
	return printKitchenFiltered(ctx, d, receiptNo, actorID, stationID, nil)
}

// printKitchenFiltered is printKitchen with an optional line filter
// (ut-docs#2703, see kitchenLineFilter).
func printKitchenFiltered(ctx context.Context, d *common.Deps, receiptNo, actorID, stationID string, filter kitchenLineFilter) (total int, failures []kitchenSendFailure, err error) {
	targets, err := buildKitchenTargets(ctx, d, receiptNo, stationID, filter)
	if err != nil {
		return 0, nil, err
	}
	posRepo := data.NewPOSRepo(d.Db)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, target := range targets {
		wg.Add(1)
		go func(target kitchenTarget) {
			defer logging.RecoverAndLog("pages.kitchenPrintTarget")
			defer wg.Done()
			sendCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if sendErr := sendKitchenTicket(sendCtx, target); sendErr != nil {
				mu.Lock()
				failures = append(failures, kitchenSendFailure{Station: target.station, Err: sendErr})
				mu.Unlock()
				auditCtx, auditCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer auditCancel()
				_ = posRepo.InsertAudit(auditCtx, nil, actorID, "sale", receiptNo, "kitchen_print_failed",
					map[string]any{"error": sendErr.Error(), "station": target.station},
					time.Now().UTC().Format(time.RFC3339), "")
			}
		}(target)
	}
	wg.Wait()
	return len(targets), failures, nil
}

func sendKitchenTicket(ctx context.Context, target kitchenTarget) error {
	tr, err := print.TransportForAddress(target.address)
	if err != nil {
		return err
	}
	if tr == nil {
		return fmt.Errorf("no kitchen printer configured")
	}
	return tr.Print(ctx, target.rendered)
}

// kitchenPrintingEnabled reports whether ANY kitchen destination exists: the
// legacy default printer (printer.kitchen_addr) or at least one enabled
// station with a printer address. A shop that only configures stations —
// and never fills the legacy setting — must still print (ut-docs#516).
func kitchenPrintingEnabled(ctx context.Context, d *common.Deps) bool {
	enabled, _ := kitchenPrintingEnabledChecked(ctx, d)
	return enabled
}

// kitchenPrintingEnabledChecked is kitchenPrintingEnabled plus the first
// genuine read error hit (settings, or ListKitchenStations), if any — so a
// caller that must not confuse "couldn't tell" with "off" (the async print
// path, ut-docs#1153) can react to it instead of silently no-op'ing.
func kitchenPrintingEnabledChecked(ctx context.Context, d *common.Deps) (bool, error) {
	cfg, cfgErr := printerConfigChecked(ctx, d)
	if cfgErr != nil {
		return false, cfgErr
	}
	if cfg.KitchenEnabled() {
		return true, nil
	}
	stations, err := data.NewPOSRepo(d.Db).ListKitchenStations(ctx)
	if err != nil {
		return false, err
	}
	for _, s := range stations {
		if s.Enabled && s.PrintsTickets() && strings.TrimSpace(s.PrinterAddress) != "" {
			return true, nil
		}
	}
	return false, nil
}

// printKitchenAsync sends kitchen tickets without ever blocking the caller:
// fired as a goroutine, a missing printer is a no-op and per-target failures
// are audited (inside printKitchen, ut-docs#516, each on its own fresh
// context) — the sale NEVER fails or waits no matter how many targets are
// down. The /orders warning (ut-docs#517a) is set when the ticket build
// fails OR any target fails, cleared once every resolved target succeeds;
// "no attempt" (kitchen printing off everywhere, or nothing resolved to
// send) must neither overwrite a real prior failure nor falsely clear one.
// Tracked on d.AsyncWork (ut-docs#425), same reasoning as printReceiptAsync.
//
// filter (ut-docs#2703): the tender path passes kitchenDeltaFilter so a
// recalled table order prints only what the kitchen does not have yet; nil
// prints every line.
func printKitchenAsync(d *common.Deps, receiptNo string, actorID string, filter kitchenLineFilter) {
	d.AsyncWork.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.kitchenPrintAsync")
		defer d.AsyncWork.Done()
		ctx, cancel := context.WithTimeout(context.Background(), printAsyncTimeout)
		defer cancel()
		posRepo := data.NewPOSRepo(d.Db)
		enabled, enabledErr := kitchenPrintingEnabledChecked(ctx, d)
		if enabledErr != nil {
			// A genuine read failure (settings or station list), not
			// "kitchen printing off everywhere" (ut-docs#1153) — must not
			// take the silent no-op path below.
			wctx, wcancel := recordPrintFailureCtx()
			defer wcancel()
			_ = posRepo.InsertAudit(wctx, nil, actorID, "sale", receiptNo, "kitchen_print_failed",
				map[string]any{"error": "kitchen settings read failed: " + enabledErr.Error()}, time.Now().UTC().Format(time.RFC3339), "")
			_ = posRepo.SetKitchenPrintFailed(wctx, receiptNo, time.Now().UTC().Format(time.RFC3339))
			return
		}
		if !enabled {
			// No attempt (kitchen printing off everywhere) — must neither
			// overwrite a real prior failure nor falsely clear one.
			return
		}
		total, failures, err := printKitchenFn(ctx, d, receiptNo, actorID, "", filter) // async post-sale print is always every destination, never station-scoped
		if err != nil {
			// Fresh context: a hung/out-of-paper printer burns the whole
			// print budget before failing, so ctx is already expired here —
			// see recordPrintFailureCtx.
			wctx, wcancel := recordPrintFailureCtx()
			defer wcancel()
			_ = posRepo.InsertAudit(wctx, nil, actorID, "sale", receiptNo, "kitchen_print_failed",
				map[string]any{"error": err.Error()}, time.Now().UTC().Format(time.RFC3339), "")
			_ = posRepo.SetKitchenPrintFailed(wctx, receiptNo, time.Now().UTC().Format(time.RFC3339))
			return
		}
		if total == 0 {
			// Nothing resolved to send — not a failure, nothing was attempted.
			return
		}
		if len(failures) > 0 {
			// Per-target failures are already audited inside printKitchen on
			// their own fresh per-target context; this just makes the
			// CURRENT state visible on /orders, also on a fresh context —
			// the wg.Wait() inside printKitchen can itself run long enough
			// to expire the outer ctx above (same reasoning as the err!=nil
			// branch: this loop's whole point is a printer that didn't fail
			// fast).
			wctx, wcancel := recordPrintFailureCtx()
			defer wcancel()
			_ = posRepo.SetKitchenPrintFailed(wctx, receiptNo, time.Now().UTC().Format(time.RFC3339))
			return
		}
		// Every target succeeded — clear any stale flag from an earlier attempt.
		_ = posRepo.SetKitchenPrintFailed(ctx, receiptNo, "")
	}()
}

// registerKitchenPrintAPI mounts the manual kitchen-ticket print endpoint. Like
// labels, any operator may fire it — sending an order to the kitchen is normal
// floor work, not a manager action.
func registerKitchenPrintAPI(mux *http.ServeMux, d *common.Deps) {
	posRepo := data.NewPOSRepo(d.Db)

	mux.HandleFunc("POST /api/print/kitchen", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		receiptNo := strings.TrimSpace(r.Form.Get("receipt_no"))
		// ut-docs#2098: optional, set only by the per-station kitchen-display
		// board (orders_list.html carries its own .StationID into every
		// resend button it renders) — "" from the shop-wide /orders board
		// keeps the original every-destination behavior.
		stationID := strings.TrimSpace(r.Form.Get("station_id"))
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fail := func(status int, key string) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, httpx.T(locale, key))
		}
		if receiptNo == "" {
			fail(http.StatusBadRequest, "kitchen.print.no_receipt")
			return
		}
		if !kitchenPrintingEnabled(r.Context(), d) {
			fail(http.StatusBadRequest, "kitchen.print.off")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		total, failures, err := printKitchen(ctx, d, receiptNo, getSessionUserID(r), stationID)
		ok := err == nil && len(failures) == 0 && total > 0
		_ = posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "sale", receiptNo, "kitchen_printed",
			map[string]any{"ok": ok, "station_id": stationID}, time.Now().UTC().Format(time.RFC3339), "")
		// Keep the /orders warning honest (ut-docs#517a) — and, since
		// ut-docs#2098, honest about what a STATION-SCOPED call can actually
		// speak for. kitchen_print_failed is a flag on the whole SALE, not
		// one per station (order_status_repo.go), so:
		//   - total==0 (nothing routed to this call at all — the unfiltered
		//     legacy "nothing to build" case, OR a station filter that
		//     matched no target: a display-only station's own board, or a
		//     stale/unknown station id) is NOT evidence either way about
		//     the sale's real print state. Independent review (ut-docs#2098)
		//     caught this reporting false success and silently clearing a
		//     real warning — leave the flag untouched.
		//   - a station-scoped SUCCESS never clears the flag: it only proves
		//     THIS station is fine, and another station's ticket can still
		//     be sitting unsent (independent review, ut-docs#2098) — only an
		//     unfiltered call (the shop-wide /orders board, or the
		//     automatic post-sale print) ever clears it clean.
		//   - a station-scoped FAILURE still sets the flag: real evidence
		//     the sale isn't fully printed, exactly as before.
		switch {
		case err == nil && total == 0:
			// leave the flag alone — nothing was actually attempted
		case ok && stationID == "":
			_ = posRepo.SetKitchenPrintFailed(r.Context(), receiptNo, "")
		case !ok:
			_ = posRepo.SetKitchenPrintFailed(r.Context(), receiptNo, time.Now().UTC().Format(time.RFC3339))
		}
		switch {
		case err != nil:
			fail(http.StatusBadGateway, "kitchen.print.failed")
		case total == 0:
			// Never the ✓ span here (ut-docs#2098): a station-scoped call
			// with nothing to send must read as distinctly "nothing to do",
			// not as a false "printed".
			fail(http.StatusBadRequest, "kitchen.print.station_nothing_to_send")
		case len(failures) == 0:
			fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "kitchen.print.done"))
		case len(failures) < total:
			// Partial: some stations printed, some did not.
			fail(http.StatusBadGateway, "kitchen.print.partial")
		default:
			fail(http.StatusBadGateway, "kitchen.print.failed")
		}
	})
}

// kitchenGroup is one real station's share of an order's lines.
type kitchenGroup[L any] struct {
	station data.KitchenStation
	lines   []L
}

// routeKitchenLines is buildKitchenTargets' station routing (ut-docs#516,
// #544, #2098), shared with the delivery ticket (ut-docs#6988 T2) so a sale
// and a delivery order route the same way: a line goes to every printing
// station with an address its item resolves to; a line with none falls into
// the default bucket (never returned under a stationID filter). Station groups
// come back sorted by name, then id.
func routeKitchenLines[L any](lines []L, itemID func(L) string, routes map[string][]data.KitchenStation, stationID string) ([]kitchenGroup[L], []L) {
	groups := map[string]*kitchenGroup[L]{}
	var defaultLines []L
	for _, l := range lines {
		routed := false
		for _, s := range routes[itemID(l)] {
			if !s.PrintsTickets() {
				continue // display-only station: on-screen, never a ticket (ut-docs#544)
			}
			// A station with no configured address can't be sent to — fall
			// back to the default bucket instead of silently dropping the
			// line (code review, ut-docs#516).
			if strings.TrimSpace(s.PrinterAddress) == "" {
				continue
			}
			routed = true // a real destination exists, whether or not it matches the filter below
			if stationID != "" && s.ID != stationID {
				continue // routed elsewhere, not to the station this call is scoped to (ut-docs#2098)
			}
			g, ok := groups[s.ID]
			if !ok {
				g = &kitchenGroup[L]{station: s}
				groups[s.ID] = g
			}
			g.lines = append(g.lines, l)
		}
		if !routed && stationID == "" {
			defaultLines = append(defaultLines, l)
		}
	}
	ordered := make([]kitchenGroup[L], 0, len(groups))
	for _, g := range groups {
		ordered = append(ordered, *g)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].station.Name != ordered[j].station.Name {
			return ordered[i].station.Name < ordered[j].station.Name
		}
		return ordered[i].station.ID < ordered[j].station.ID
	})
	return ordered, defaultLines
}
