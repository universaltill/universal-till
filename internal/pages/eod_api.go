package pages

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/print"
)

// End-of-day report (docs: architecture/end-of-day-report.md, G30).
const (
	keyEODEnabled = "reports.eod_enabled"
	keyEODTime    = "reports.eod_time" // local "HH:MM"
	// keyReportsBusinessDayStart is the shop-wide business-day boundary
	// (written through the main till on an additional till, ut-docs#2997) used
	// by /reports' calendar-aligned period picker (ut-docs#519):
	// day/week/month/year periods cross over at this local "HH:MM" instead
	// of naive midnight, so a bar (or any shop trading past midnight) can
	// push it later and keep one night's takings on a single report day.
	// Empty/unset defaults to "00:00" (see parseBusinessDayStart in
	// reports_page.go) — calendar-midnight behavior, unchanged from before
	// this setting existed. Same settings panel/endpoint as the EOD
	// schedule below (POST /api/settings/eod), not a new settings page.
	keyReportsBusinessDayStart = "reports.business_day_start"
	// keyEODArticlePrintMode/keyEODArticlePrintCap (ut-docs#1650) control
	// ONLY the printed Z-report's "BY ARTICLE" footer section — the
	// on-screen archived-report list (reports_tab_eod.html) always shows
	// every article behind its own closed-by-default <details>, unaffected
	// by this setting, per the card's own acceptance criteria. A high-SKU
	// shop (200-400 distinct articles/day) otherwise gets a correspondingly
	// long, unconditional printed roll with no way to turn it off (found
	// reviewing ut-docs#1010). Same settings panel/endpoint as the EOD
	// schedule above, not a new settings page.
	keyEODArticlePrintMode = "reports.eod_article_print_mode" // "all" | "capped" | "off"
	keyEODArticlePrintCap  = "reports.eod_article_print_cap"  // positive int as string
)

// Article print-mode values (keyEODArticlePrintMode) and the shipped
// default cap — chosen (ut-docs#1650 research: Square, Toast) so a
// low-SKU shop's printed output is unchanged in practice (fewer than 30
// articles prints identically to "all") while a high-SKU shop's roll
// length is bounded.
const (
	eodArticlePrintAll        = "all"
	eodArticlePrintCapped     = "capped"
	eodArticlePrintOff        = "off"
	eodArticlePrintCapDefault = 30
	eodArticlePrintCapMax     = 999 // sane ceiling, same spirit as eodTimeRe bounding its own field
)

// resolveEODArticlePrintSettings reads keyEODArticlePrintMode/
// keyEODArticlePrintCap and normalizes them to a value buildEODDoc can act
// on directly — unset/invalid always resolves to a valid state (the
// shipped default) rather than buildEODDoc having to guess at malformed
// stored data. mode falls back to "capped" (the default) on anything other
// than the three recognized values; cap falls back to
// eodArticlePrintCapDefault on anything that isn't a positive integer.
func resolveEODArticlePrintSettings(ctx context.Context, d *common.Deps) (mode string, articleCap int) {
	get := func(key string) string {
		v, _, _ := d.Settings.Get(ctx, key)
		return strings.TrimSpace(v)
	}
	mode = get(keyEODArticlePrintMode)
	if mode != eodArticlePrintAll && mode != eodArticlePrintOff && mode != eodArticlePrintCapped {
		mode = eodArticlePrintCapped
	}
	articleCap = eodArticlePrintCapDefault
	if raw := get(keyEODArticlePrintCap); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= eodArticlePrintCapMax {
			articleCap = n
		}
	}
	return mode, articleCap
}

// eodTimeRe validates any local "HH:MM" setting this file's settings panel
// stores — the EOD schedule time AND (ut-docs#519) the business-day-start
// boundary share it rather than duplicating the pattern.
var eodTimeRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// eodDateRe guards /api/reports/eod/range's from/to params. Without this, a
// non-YYYY-MM-DD value (e.g. an un-padded "2026-1-1", or garbage) still
// passes the `from > to` string check — SQLite's BETWEEN then compares that
// raw text against date(created_at) and either silently matches nothing or
// silently widens the range, handing back a financially wrong Z-report with
// a 200 and no error (2026-08-02 review finding). It also keeps the
// downloaded filename, which embeds from/to verbatim, free of path
// separators.
var eodDateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// validateEODAnnotation guards POST /api/reports/eod/run's optional
// annotation field (ut-docs#1012, independent review finding): the raw
// value reaches print.Render's ESC/POS output verbatim (buildEODDoc's
// annotation footer line), and escpos.go's line-encoding does not
// strip control bytes — an annotation containing one would be emitted as
// a literal printer command, not text. Same bound/character-class
// convention as internal/pos's validateVoucherID: a generous but bounded
// length (long enough for a real note, short enough to stay sane), no
// control characters (0x00-0x1f, 0x7f). CLAUDE.md requires validating all
// external input; this is manager-gated but still external input.
func validateEODAnnotation(s string) error {
	if len(s) > 200 {
		return errors.New("annotation must be at most 200 characters")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return errors.New("annotation contains control characters")
		}
	}
	return nil
}

// rateTableRows renders a set of VAT-rate rows (rate/net/tax/gross) with
// the adaptive-width-then-tight-collapse layout: comfortable historical
// widths when they fit print.Width, collapsed to each column's exact
// widest cell when they don't — the layout "BY VAT RATE" has always used,
// proven to keep every digit printable up to ~£1M (ut-docs#1003 review
// finding, 2026-08-25). Shared by "BY VAT RATE" and, per-method, by
// "BY METHOD & VAT RATE" (ut-docs#1004 review finding): an earlier draft
// of the method x rate section used its own 5-column layout, which — with
// a 5th (Method) column eating into the same print.Width=42 budget —
// clipped digits at perfectly ordinary amounts like £11,900, not just at
// ~£1M extremes. Grouping by method and reusing THIS proven 4-column
// layout under a method heading line sidesteps the problem instead of
// inventing a new, less-tested one.
func rateTableRows(rates []int, net, tax, gross []int64, money func(int64) string, hdr rateTableHeader) []string {
	n := len(rates)
	rate, netS, taxS, grossS := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	// tight: header floors, in display columns like the cells below (a
	// translated header, ut-docs#4330, can be longer than the en one and
	// non-ASCII, with ZWNJ/combining marks that take no column, #4689).
	tw := [4]int{0, print.DisplayWidth(hdr.Net), print.DisplayWidth(hdr.Tax), print.DisplayWidth(hdr.Gross)}
	for i := range rates {
		rate[i], netS[i], taxS[i], grossS[i] = fmtRateBP(rates[i]), money(net[i]), money(tax[i]), money(gross[i])
		for j, s := range []string{rate[i], netS[i], taxS[i], grossS[i]} {
			// Display columns, not len(): the ESC/POS renderer clips footer
			// lines at Width display columns, so a byte count charges every
			// £ (2 bytes, 1 column) a phantom column — enough to push a
			// tight-collapsed £1M row to 44 visible columns and clip the
			// gross's pence after all (ut-docs#1004 review finding). Zero-
			// width ZWNJ/combining marks take none (ut-docs#4689).
			if r := print.DisplayWidth(s); r > tw[j] {
				tw[j] = r
			}
		}
	}
	w := tw
	for j, min := range [4]int{6, 11, 10, 11} { // historical layout when it fits
		if w[j] < min {
			w[j] = min
		}
	}
	if w[0]+w[1]+w[2]+w[3]+3 > print.Width {
		w = tw
	}
	lines := make([]string, 0, n+1)
	lines = append(lines, padEnd("", w[0])+" "+padStart(hdr.Net, w[1])+" "+padStart(hdr.Tax, w[2])+" "+padStart(hdr.Gross, w[3]))
	for i := range rates {
		lines = append(lines, padEnd(rate[i], w[0])+" "+padStart(netS[i], w[1])+" "+padStart(taxS[i], w[2])+" "+padStart(grossS[i], w[3]))
	}
	return lines
}

// padStart left-pads s with spaces to width display columns (print.DisplayWidth,
// not runes: fmt's %*s counts a ZWNJ or combining mark as a column, ut-docs#4689);
// an s already that wide is returned as is, like fmt.
func padStart(s string, width int) string {
	if n := width - print.DisplayWidth(s); n > 0 {
		return strings.Repeat(" ", n) + s
	}
	return s
}

// padEnd right-pads s with spaces to width display columns; see padStart.
func padEnd(s string, width int) string {
	if n := width - print.DisplayWidth(s); n > 0 {
		return s + strings.Repeat(" ", n)
	}
	return s
}

// rateTableHeader is the Net/Tax/Gross column header rateTableRows prints,
// in the shop's locale (ut-docs#4330).
type rateTableHeader struct{ Net, Tax, Gross string }

// eodRateTableHeader reads the column header from the existing on-screen
// keys, whose en values are the literals the printed table always used.
func eodRateTableHeader(locale string) rateTableHeader {
	return rateTableHeader{
		Net:   httpx.T(locale, "reports.eod.net"),
		Tax:   httpx.T(locale, "basket.tax"),
		Gross: httpx.T(locale, "reports.eod.gross"),
	}
}

// titleFirst upper-cases a label's first character for display (payment
// method ids are lower_snake_case, e.g. "cash", "card"). Rune-safe, unlike
// a byte slice (s[:1] + s[1:]), which panics on an empty string and can
// split a multi-byte first character into invalid UTF-8 (ut-docs#1004
// review finding — this replaces three separate copies of that byte-slice
// pattern in this file: rep.Methods, rep.Tips, and the new method x
// VAT-rate grouping).
func titleFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	return strings.ToUpper(string(r[0])) + string(r[1:])
}

// fmtRateBP renders a basis-point tax rate as a percentage label for the
// Z-report's VAT band footer: 700 → "7%", 1900 → "19%", and a non-whole
// rate like 1050 → "10.5%" (trailing zeros trimmed, integer arithmetic
// only — no floats near money-adjacent figures). Defensive on negatives:
// nothing in the codebase validates tax_rate_bp >= 0, and the naive
// "%d.%02d" on e.g. -50 rendered the garbage "0.-5%" — so the sign is
// pulled out and the digits formatted from the absolute value instead of
// assuming non-negative input.
func fmtRateBP(bp int) string {
	sign := ""
	if bp < 0 {
		sign, bp = "-", -bp
	}
	if bp%100 == 0 {
		return fmt.Sprintf("%s%d%%", sign, bp/100)
	}
	return sign + strings.TrimRight(fmt.Sprintf("%d.%02d", bp/100, bp%100), "0") + "%"
}

// eodPeriodMeta renders the report's period header line: "END OF DAY <day>"
// (in the shop's locale, ut-docs#4397) for a legacy calendar-day report
// (rep.Day set), or a close-to-close
// "Period <from> - <to>" line (ADR-0066 Decision 6, ut-docs#1141) when
// rep.Day is empty (the "eod" kind's new path). The label is a locale key
// (ut-docs#7775), so German shops get "Zeitraum" back through Weblate.
// rep.From is empty only on the till's first-ever close (ADR-0066 Decision
// 3, unbounded lower bound) — "Period to <to>" rather than a bare leading
// " - " for that open-ended case.
func eodPeriodMeta(rep data.EODReport, locale string) string {
	if rep.Day != "" {
		return fmt.Sprintf(httpx.T(locale, "reports.zpaper.end_of_day"), rep.Day)
	}
	if rep.From == "" {
		return fmt.Sprintf(httpx.T(locale, "reports.zpaper.period_to"), rep.To)
	}
	return fmt.Sprintf(httpx.T(locale, "reports.zpaper.period"), rep.From, rep.To)
}

// footerRow right-aligns amount against label within print.Width columns,
// clipping an overlong label instead of letting it overflow — the same
// algorithm internal/print's own (unexported) kvRow uses for sale lines,
// reimplemented here because eod_api.go builds doc.Footer as plain strings
// and has no access to that unexported helper. Unlike a fixed "%-N s %s"
// format, this guarantees the amount is never pushed
// past the printer's own line-clip by an overlong label (ut-docs#1010
// review finding 1 — sale_lines.name_snapshot is free-text and can easily
// exceed a fixed pad width). Measured in display columns like internal/print
// (print.DisplayWidth / print.Clip), not runes: Width tracks visible columns,
// a ZWNJ or combining mark takes none (fa/ar labels, ut-docs#4689), and a
// byte-based cut can split a multi-byte character (£, ä/ö/ü/ß, ar/fa/tr text).
func footerRow(label, amount string) string {
	space := print.Width - print.DisplayWidth(label) - print.DisplayWidth(amount)
	if space < 1 {
		max := print.Width - print.DisplayWidth(amount) - 1
		if max < 0 {
			max = 0
		}
		label = print.Clip(label, max)
		space = 1
	}
	return label + strings.Repeat(" ", space) + amount
}

// eodRow prints a Z-report row the way "%-20s %s" always has, so an en
// row stays byte-for-byte the same, but a translated label long enough to
// push the amount past print.Width goes through footerRow instead, which
// clips the label and keeps the amount (ut-docs#4397). The 20-column pad is
// by display columns, not fmt's runes (ut-docs#4689).
func eodRow(label, amount string) string {
	padded := padEnd(label, 20)
	if print.DisplayWidth(padded)+1+print.DisplayWidth(amount) <= print.Width {
		return padded + " " + amount
	}
	return footerRow(label, amount)
}

// buildEODDoc renders the Z-report for the receipt printer. articleMode/
// articleCap (ut-docs#1650) control only the "BY ARTICLE" footer section
// below — already-resolved values (resolveEODArticlePrintSettings), never
// raw/unvalidated settings strings, so this function never has to guess at
// malformed stored data; pass eodArticlePrintAll/0 for the pre-#1650
// unconditional-print-everything behavior.
func buildEODDoc(rep data.EODReport, storeName, charset string, articleMode string, articleCap int) print.Doc {
	// printLocale: same grouping/decimal + date-order convention as the
	// sale receipt's own printLocale (print_api.go), and the same reason
	// for the *Latin variants below — ESC/POS text mode can't render
	// non-Latin numeral glyphs, RTL needs bitmap mode (ut-docs#1130).
	//
	// Every label follows the store locale too (ut-docs#4330 and #4397, the
	// sale receipt's ut-docs#4199 convention); the en values are the
	// literals they replaced. The period line, vouchers and voids headings,
	// generated-by and annotation are keys too (ut-docs#7775, ADR-0066
	// Decision 6); only the ÖKC slip names stay as they are.
	printLocale := httpx.DefaultLocale()
	T := func(key string) string { return httpx.T(printLocale, key) }
	money := func(minor int64) string { return httpx.FormatMoneyPrint(minor, printLocale, charset) }
	method := func(id string) string { return receiptMethodLabel(printLocale, id) }
	hdr := eodRateTableHeader(printLocale)
	generatedAt := rep.GeneratedAt
	if t, err := time.Parse(time.RFC3339, rep.GeneratedAt); err == nil {
		generatedAt = httpx.FormatDateLatin(t.Local(), printLocale) + " " + t.Local().Format("15:04")
	}
	generated := fmt.Sprintf(T("reports.zpaper.generated"), generatedAt)
	doc := print.Doc{
		StoreName: storeName,
		Meta: []string{
			eodPeriodMeta(rep, printLocale),
			generated,
		},
		Charset: charset,
	}
	doc.Totals = []print.KV{
		{Label: fmt.Sprintf(T("reports.zpaper.sales"), rep.SalesCount), Amount: money(rep.Gross)},
		{Label: fmt.Sprintf(T("reports.zpaper.refunds"), rep.RefundCount), Amount: "-" + money(rep.RefundTotal)},
		{Label: T("reports.zpaper.tax_net"), Amount: money(rep.TaxNet)},
		{Label: T("reports.zpaper.net"), Amount: money(rep.DisplayNet().Minor()), Strong: true},
	}
	if rep.HandRefundCount > 0 { // part of the refunds above, never added (ut-docs#8978)
		doc.Footer = append(doc.Footer, eodRow(fmt.Sprintf(T("reports.zpaper.hand_refunds"), rep.HandRefundCount), "-"+money(rep.HandRefundTotal)))
		doc.Footer = append(doc.Footer, print.WrapWords(T("reports.zpaper.hand_refunds_note"), print.Width)...)
	}
	for _, m := range rep.Methods {
		doc.Payments = append(doc.Payments, print.KV{Label: method(m.Method), Amount: money(m.In - m.Out)})
	}
	// Tips by payment method (ut-docs#1007), as footer lines rather than
	// folded into doc.Payments above -- the reference day-close reports
	// tips held OUT of revenue, never mixed into the payment-method
	// takings those KV rows represent, and this section only appears at
	// all once there's at least one tipped payment for the period (an
	// empty rep.Tips -- e.g. a terminal with tipping disabled and zero
	// cash tips -- prints nothing, same convention Departments/Tills
	// below already follow).
	if len(rep.Tips) > 0 {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.tips"))
		var tipTotal int64
		for _, tp := range rep.Tips {
			label := method(tp.Method)
			doc.Footer = append(doc.Footer, eodRow(fmt.Sprintf("%dx %s", tp.Count, label), money(tp.Amount)))
			tipTotal += tp.Amount
		}
		doc.Footer = append(doc.Footer, eodRow(T("receipt.paper.total"), money(tipTotal)))
	}
	// Per-VAT-rate breakdown (ut-docs#1003) + department breakdown (E1b) +
	// per-register breakdown, as footer lines so they print on the Z-report
	// without depending on new Doc fields.
	if len(rep.TaxBands) > 0 {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.by_vat_rate"))
		rates := make([]int, len(rep.TaxBands))
		net := make([]int64, len(rep.TaxBands))
		tax := make([]int64, len(rep.TaxBands))
		gross := make([]int64, len(rep.TaxBands))
		for i, b := range rep.TaxBands {
			rates[i], net[i], tax[i], gross[i] = b.RateBP, b.Net, b.Tax, b.Gross
		}
		doc.Footer = append(doc.Footer, rateTableRows(rates, net, tax, gross, money, hdr)...)
	}
	// Method x VAT-rate cross-tab (ut-docs#1004) — the grid the accounting
	// export posts from: one "BY METHOD & VAT RATE" heading, then one
	// per-method sub-heading + the SAME 4-column rate table as "BY VAT
	// RATE" above, rather than a single 5-column table. An earlier draft
	// used a dedicated 5-column layout, which — with a Method column
	// sharing the same print.Width=42 budget as the 4 money/rate columns —
	// clipped digits at perfectly ordinary amounts (e.g. a single £11,900
	// cell), not just at ~£1M extremes (ut-docs#1004 review finding,
	// 2026-08-25). Grouping by method and reusing rateTableRows' proven
	// ~£1M headroom sidesteps the problem instead of re-deriving a new,
	// less-tested 5-column budget. rep.MethodTaxBands is already sorted
	// Method-then-RateBP (see eod_method_tax_bands.go), so a method's rows
	// are always contiguous — no grouping/sorting needed here.
	if len(rep.MethodTaxBands) > 0 {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.by_method_vat_rate"))
		i := 0
		for i < len(rep.MethodTaxBands) {
			j := i
			for j < len(rep.MethodTaxBands) && rep.MethodTaxBands[j].Method == rep.MethodTaxBands[i].Method {
				j++
			}
			group := rep.MethodTaxBands[i:j]
			rates := make([]int, len(group))
			net := make([]int64, len(group))
			tax := make([]int64, len(group))
			gross := make([]int64, len(group))
			for k, b := range group {
				rates[k], net[k], tax[k], gross[k] = b.RateBP, b.Net, b.Tax, b.Gross
			}
			doc.Footer = append(doc.Footer, method(group[0].Method)+":")
			doc.Footer = append(doc.Footer, rateTableRows(rates, net, tax, gross, money, hdr)...)
			i = j
		}
	}
	if len(rep.Departments) > 0 {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.by_department"))
		for _, d := range rep.Departments {
			name := d.Department
			if name == "" {
				name = T("reports.uncategorized")
			}
			doc.Footer = append(doc.Footer, eodRow(name, money(d.Revenue)))
		}
	}
	if len(rep.Tills) > 0 {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.by_till"))
		for _, t := range rep.Tills {
			name := t.Name
			if name == "" {
				name = T("reports.this_till")
			}
			doc.Footer = append(doc.Footer, eodRow(name, money(t.Revenue)))
		}
	}
	// Rows recorded late from other tills (ut-docs#5776): an explanation of
	// the totals above, never an extra amount; absent when nothing is late.
	doc.Footer = append(doc.Footer, eodLateNoteFooter(rep.LateEntries, T, money, func(s string) string {
		ts, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return ""
		}
		return httpx.FormatDateTimeLatin(ts.Local(), printLocale)
	})...)
	// Fiscal device (ÖKC) Z-status/reconciliation (ut-docs#2410) — TR shops
	// only; nil for every other market (see attachEODFiscalDevice's own
	// doc comment), so this section is entirely absent from every other
	// till's printed Z-report, byte-for-byte, same as before this card.
	if fd := rep.FiscalDevice; fd != nil {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.fiscal_device.title"))
		// Empty (ut-docs#2410 review finding): no device receipts AND no
		// till tenders on the device in this window is not the same thing
		// as "device and till agree" — Total==TillOKCTenders==0 would
		// otherwise print a false MATCH for a window where the fiscal-
		// device plugin might simply not have run at all. One explicit
		// line instead of a table + verdict, and nothing else for the
		// section.
		if fd.Empty() {
			doc.Footer = append(doc.Footer, T("reports.zpaper.fiscal_device.no_activity"))
		} else {
			// footerRow, not "%-20s %s" (review precedent: BY ARTICLE
			// GROUP/BY ARTICLE/BY OPERATOR above) — a device serial or the
			// multi-Z hint text is free-ish text that can exceed a fixed
			// 20-char pad's remaining budget under print.Width=42;
			// footerRow clips the LABEL instead, so the value (what
			// matters to reconcile against) always survives.
			doc.Footer = append(doc.Footer, footerRow(T("reports.zpaper.fiscal_device.serial"), fd.Serial))
			if fd.Maker != "" {
				doc.Footer = append(doc.Footer, footerRow(T("fiscaldevice.device.maker"), fd.Maker))
			}
			zNo := ""
			for i, z := range fd.ZNos {
				if i > 0 {
					zNo += ", "
				}
				zNo += fmt.Sprintf("%d", z)
			}
			if len(fd.ZNos) > 1 {
				zNo = fmt.Sprintf(T("reports.zpaper.fiscal_device.z_closed_mid"), zNo)
			}
			doc.Footer = append(doc.Footer, footerRow(T("reports.zpaper.fiscal_device.z_no"), zNo))
			doc.Footer = append(doc.Footer, fmt.Sprintf("%-20s %d", "Mali fis", fd.MaliFis))
			doc.Footer = append(doc.Footer, fmt.Sprintf("%-20s %d", "Iade fisi", fd.IadeFisi))
			// Bilgi fisi / Other (ut-docs#2410): omitted entirely when
			// zero, same "no line beats a permanent zero line" convention
			// as GUTSCHEINE/STORNOS/TIPS above. The three slip names are
			// the device's own Turkish vocabulary, printed as they are in
			// every locale.
			if fd.BilgiFisi > 0 {
				doc.Footer = append(doc.Footer, fmt.Sprintf("%-20s %d", "Bilgi fisi", fd.BilgiFisi))
			}
			if fd.Other > 0 {
				doc.Footer = append(doc.Footer, eodRow(T("reports.zpaper.fiscal_device.other"), fmt.Sprintf("%d", fd.Other)))
			}
			doc.Footer = append(doc.Footer, eodRow(T("reports.zpaper.fiscal_device.till_tenders"), fmt.Sprintf("%d", fd.TillOKCTenders)))
			if fd.Total == fd.TillOKCTenders {
				doc.Footer = append(doc.Footer, T("reports.zpaper.fiscal_device.match"))
			} else {
				doc.Footer = append(doc.Footer, fmt.Sprintf(T("reports.zpaper.fiscal_device.mismatch"), fd.Total, fd.TillOKCTenders))
			}
		}
	}
	// Article-group/article/operator breakdowns (ut-docs#1010) — same
	// footer-section precedent as BY DEPARTMENT/BY TILL above: one heading
	// line + one row per entry, printed with Gross (matching BY DEPARTMENT's
	// own use of Revenue, its total_after_tax equivalent), and omitted
	// entirely when the slice is empty (same "no line at all beats an empty
	// section" convention every other optional section here follows).
	// Single-day only — see EODReport.ArticleGroups/Articles/Operators' own
	// doc comment; a range report simply has nothing here.
	//
	// Uses footerRow, NOT the "%-20s %s" layout (eodRow) the sibling
	// sections use (review finding 1): eodRow keeps a short label's 20-column
	// pad, which suits a department/till name, "TOTAL" or "Issued (n)".
	// sale_lines.name_snapshot is free-text product name text where 34+
	// runes is completely ordinary, so these rows always right-align the
	// amount and clip the label, guaranteeing the revenue figure survives
	// on a financial document.
	if len(rep.ArticleGroups) > 0 {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.by_article_group"))
		for _, g := range rep.ArticleGroups {
			name := g.Group
			if name == "" {
				name = T("reports.uncategorized")
			}
			doc.Footer = append(doc.Footer, footerRow(name, money(g.Gross.Minor())))
		}
	}
	// Per-store print-mode setting (ut-docs#1650): "off" omits this section
	// entirely (the on-screen report is unaffected regardless — see
	// keyEODArticlePrintMode's doc comment); "capped" (default) prints only
	// the top articleCap articles by revenue, followed by a "+N more" line
	// (in the shop's locale, ut-docs#4397), since rep.Articles already arrives sorted
	// `ORDER BY gross DESC` (ArticleSalesForDay/ArticleSalesForInstantWindow)
	// — taking the first articleCap IS the top-N by revenue, no extra sort
	// needed. "all" reproduces the pre-#1650 unconditional behavior.
	if len(rep.Articles) > 0 && articleMode != eodArticlePrintOff {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.by_article"))
		articles := rep.Articles
		omitted := 0
		if articleMode == eodArticlePrintCapped && articleCap > 0 && len(articles) > articleCap {
			omitted = len(articles) - articleCap
			articles = articles[:articleCap]
		}
		for _, a := range articles {
			doc.Footer = append(doc.Footer, footerRow(a.Name, money(a.Gross.Minor())))
		}
		if omitted > 0 {
			doc.Footer = append(doc.Footer, fmt.Sprintf(T("reports.zpaper.articles_more"), omitted))
		}
	}
	if len(rep.Operators) > 0 {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.by_operator"))
		for _, o := range rep.Operators {
			name := o.DisplayName
			if name == "" {
				name = T("reports.eod.unattributed")
			}
			doc.Footer = append(doc.Footer, footerRow(name, money(o.Gross.Minor())))
		}
	}
	// BY STAFF (ut-docs#7947 R7): who did the work (the staff on the lines),
	// beside BY OPERATOR (who rang it up). Name (items) and net after refunds;
	// a Nobody row for lines without staff. Information only.
	if len(rep.Staff) > 0 {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.by_staff"))
		for _, s := range rep.Staff {
			name := s.Name
			if s.StaffID == "" {
				name = T("reports.eod.staff_nobody")
			}
			label := fmt.Sprintf(T("reports.zpaper.staff_row"), name, int64(math.Round(s.Qty)))
			doc.Footer = append(doc.Footer, footerRow(label, money(s.Net.Minor())))
		}
	}
	// Order-type (dine-in/takeaway) breakdown (ut-docs#1015) — same
	// footer-section precedent as BY ARTICLE GROUP/BY ARTICLE/BY OPERATOR
	// above, decomposed by sale_lines.order_type so a mixed sale's revenue
	// splits across both buckets rather than needing a third "mixed" one.
	// Labels follow the shop's locale, the sale basket's own dine-in/
	// takeaway keys (ut-docs#4397).
	// ut-docs#3632: omitted for a shop with the order type switched off
	// when every row is dine-in (eodOrderTypesForDisplay).
	if orderTypes := eodOrderTypesForDisplay(rep.OrderTypes); len(orderTypes) > 0 {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.by_order_type"))
		for _, o := range orderTypes {
			name := T("basket.order_type.dine_in")
			if o.OrderType == pos.OrderTypeTakeaway {
				name = T("basket.order_type.takeaway")
			}
			doc.Footer = append(doc.Footer, footerRow(name, money(o.Gross.Minor())))
		}
	}
	// Voucher liability flows (ut-docs#1008) — their own footer section,
	// SEPARATE from and never summed into the article/department figures: an
	// issue is a 0% liability (inside the day's overall total, outside
	// Artikelumsatz and every per-rate VAT band), a redemption is a payment
	// method. Same footer-line precedent as BY DEPARTMENT / BY TILL above;
	// The heading and its lines follow the shop's locale (ut-docs#4397,
	// #7775). Omitted entirely on a day with no
	// voucher activity.
	if rep.VouchersIssuedCount > 0 || rep.VouchersRedeemedCount > 0 || rep.VouchersImportedCount > 0 || rep.VouchersAdjustedCount > 0 {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.vouchers_title"))
		doc.Footer = append(doc.Footer, eodRow(fmt.Sprintf(T("reports.zpaper.vouchers_issued"), rep.VouchersIssuedCount), money(rep.VouchersIssued)))
		doc.Footer = append(doc.Footer, eodRow(fmt.Sprintf(T("reports.zpaper.vouchers_redeemed"), rep.VouchersRedeemedCount), money(rep.VouchersRedeemed)))
		// Imported (ut-docs#1834): a separate line, own condition — most
		// days have none, and unlike Issued/Redeemed (which always print as
		// a pair once either is nonzero) this would otherwise add a
		// permanent "Imported (0)" line to every single day's report.
		if rep.VouchersImportedCount > 0 {
			doc.Footer = append(doc.Footer, eodRow(fmt.Sprintf(T("reports.zpaper.vouchers_imported"), rep.VouchersImportedCount), money(rep.VouchersImported)))
		}
		// Adjusted (ut-docs#4253): manager balance corrections — no money
		// moved, never in Gross/Net or a VAT band. Same own-condition rule
		// as Imported; the amount is the SIGNED net, printed sign-first
		// either way so a correction up can't be read as a sale.
		if rep.VouchersAdjustedCount > 0 {
			net := "+" + money(rep.VouchersAdjusted)
			if rep.VouchersAdjusted < 0 {
				net = "-" + money(-rep.VouchersAdjusted)
			}
			doc.Footer = append(doc.Footer, eodRow(fmt.Sprintf(T("reports.zpaper.vouchers_adjusted"), rep.VouchersAdjustedCount), net))
		}
	}
	// Cancellations (ut-docs#1012): a completed sale later VOIDED — e.g.
	// a same-day correction — reported as its own STORNOS section,
	// separate from Refunds (a formal return processed afterward).
	// The heading is the locale's word for a cancelled/reversed receipt
	// (ut-docs#7775); it is NOT a pre-tender abandoned-
	// basket count — a basket cleared with New sale before tender is the
	// separate cleared-baskets section below (cleared_baskets,
	// ut-docs#1122), never a voided sale. A voided sale is already excluded from
	// Gross/Net (status != 'completed'), so this is purely
	// informational — never summed into doc.Totals, same reasoning as
	// GUTSCHEINE's issued/redeemed lines. Omitted entirely on a day with
	// none, same convention as GUTSCHEINE/TIPS: a permanent "-£0.00"
	// line on every report would be worse than no line at all.
	if rep.CancelCount > 0 {
		doc.Footer = append(doc.Footer, "", fmt.Sprintf(T("reports.zpaper.voids_title"), T("reports.zpaper.stornos_note")))
		doc.Footer = append(doc.Footer, eodRow(fmt.Sprintf(T("reports.zpaper.voided"), rep.CancelCount), money(rep.CancelTotal)))
	}
	// Cleared baskets (ut-docs#1122): live baskets with lines cleared with
	// New sale before any tender (and not re-parked) — no sale happened, so
	// purely informational, never summed into doc.Totals. Its own section,
	// omitted on a day with none (same convention as STORNOS above).
	if rep.ClearedBasketCount > 0 {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.cleared_title"))
		doc.Footer = append(doc.Footer, eodRow(fmt.Sprintf(T("reports.zpaper.cleared_baskets"), rep.ClearedBasketCount), money(rep.ClearedBasketTotal)))
	}
	// No-sale drawer opens (ut-docs#5753): no money moved — informational,
	// never in doc.Totals. Omitted on a day with none (STORNOS/CLEARED
	// convention). footerRow per cashier: names are free text (BY OPERATOR).
	if rep.NoSaleCount > 0 {
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.no_sale_title"))
		doc.Footer = append(doc.Footer, footerRow(T("reports.zpaper.no_sale_total"), strconv.Itoa(rep.NoSaleCount)))
		for _, o := range rep.NoSaleOperators {
			name := o.DisplayName
			if name == "" {
				name = T("reports.eod.unattributed")
			}
			doc.Footer = append(doc.Footer, footerRow(name, strconv.Itoa(o.Count)))
		}
	}
	// Cash-drawer reconciliation (ut-docs#1006) — printed only when at
	// least one shift was closed that day; a day-close without one still
	// renders a complete report. Amounts stored negative (skim, pay-outs)
	// print sign-first ("-£411.10"), same convention as the Refunds line.
	if rc := rep.CashReconciliation; rc != nil {
		signed := func(minor int64) string {
			if minor < 0 {
				return "-" + money(-minor)
			}
			return money(minor)
		}
		line := func(key string, amount string) string {
			return eodRow(T(key), amount)
		}
		varianceLine := line("shifts.variance", signed(rc.Variance))
		if rc.Variance != 0 {
			// Flag a count discrepancy so it can't be missed on paper.
			varianceLine += " !!"
		}
		doc.Footer = append(doc.Footer, "", T("reports.zpaper.cash.title"),
			line("reports.zpaper.cash.opening_float", signed(rc.OpeningFloat)),
			line("reports.zpaper.cash.cash_sales", signed(rc.CashSales)),
		)
		// Tips held out (ut-docs#1046): only printed when non-zero, same "no
		// line at all beats a permanent -£0.00 line" convention as
		// GUTSCHEINE/STORNOS above -- cash tipping is off today, so this never
		// appears on a real report yet, but the figure is correct the moment
		// it is turned on.
		if rc.TipsHeldOut != 0 {
			doc.Footer = append(doc.Footer, line("reports.zpaper.cash.tips_held_out", signed(rc.TipsHeldOut)))
		}
		doc.Footer = append(doc.Footer,
			line("reports.zpaper.cash.pay_ins", signed(rc.PayIns)),
			line("reports.zpaper.cash.pay_outs", signed(rc.PayOuts)),
			line("reports.zpaper.cash.calculated", signed(rc.Calculated)),
			line("shifts.counted", signed(rc.Counted)),
			varianceLine,
			line("shifts.skim", signed(rc.Skim)),
			line("reports.zpaper.cash.new_float", signed(rc.NewFloat)),
		)
	}
	// First Z after a backup restore (ut-docs#5068): say why the numbers
	// jump, so the gap in the paper trail is explained on paper.
	if rb := rep.RestoredFromBackup; rb != nil {
		lastReceipt := rb.LastReceipt
		if lastReceipt == "" {
			lastReceipt = "-"
		}
		doc.Footer = append(doc.Footer, "",
			fmt.Sprintf(T("reports.zpaper.restored_receipts"), rb.NextReceipt, lastReceipt),
			fmt.Sprintf(T("reports.zpaper.restored_z"), rb.NextZ, rb.LastZ))
	}
	if rep.FirstReceipt != "" {
		doc.Footer = append(doc.Footer, "", fmt.Sprintf(T("reports.zpaper.receipts_range"), rep.FirstReceipt, rep.LastReceipt))
	}
	// Who generated the close, plus an optional annotation (ut-docs#1012),
	// matching the reference Z-Bon's own note / generated-by lines; both
	// labels are locale keys (ut-docs#7775).
	// GeneratedBy is always set (generateEOD resolves it, falling back to
	// the raw actor id, e.g. "system" for the unattended scheduler tick);
	// Annotation is optional and omitted entirely when blank.
	if rep.GeneratedBy != "" {
		doc.Footer = append(doc.Footer, "", fmt.Sprintf(T("reports.zpaper.generated_by"), rep.GeneratedBy))
	}
	if rep.Annotation != "" {
		doc.Footer = append(doc.Footer, fmt.Sprintf(T("reports.zpaper.annotation"), rep.Annotation))
	}
	return doc
}

// eodClock is the close's clock seam (ut-docs#5831): tests swap it to pin the
// instant and to observe the wait; production uses the wall clock.
var eodClock = struct {
	now       func() time.Time
	waitUntil func(context.Context, time.Time) error
}{now: time.Now, waitUntil: waitUntilWall}

// zCloseBound is the close's `to` (ADR-0066 amendment, ut-docs#5831): the
// next whole second after now, always strictly later (an exact S.000 gives
// S+1). Stored stamps are whole seconds, so every row recorded before the
// close is stamped < the bound. Truncate also drops the monotonic reading.
func zCloseBound(now time.Time) time.Time {
	return now.Truncate(time.Second).Add(time.Second)
}

// waitUntilWall blocks until the wall clock has reached t or ctx ends.
func waitUntilWall(ctx context.Context, t time.Time) error {
	for {
		d := time.Until(t)
		if !time.Now().Before(t) {
			return nil
		}
		if d <= 0 {
			d = time.Millisecond
		}
		timer := time.NewTimer(d)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// eodDoneToday reports whether the latest close already covers now's local
// day. A close belongs to the local day of its bound minus one second (the
// last instant its window covers), so a close run in the last second before
// midnight is that day's, not the next (ut-docs#5831).
func eodDoneToday(latest *time.Time, now time.Time) bool {
	return latest != nil && latest.Add(-time.Second).Local().Format("2006-01-02") == now.Format("2006-01-02")
}

// eodHoldDeadline bounds generateEOD's held write-lock section (M1).
const eodHoldDeadline = 4 * time.Second

// eodWindowFrom is the start of the next Z's window: the last archived
// close instant, raised to a promoted till's floor. Zero on a till's
// first-ever close. Shared by generateEOD and the day-so-far X (ut-docs#5800).
func eodWindowFrom(ctx context.Context, d *common.Deps, repo *data.POSRepo) (time.Time, error) {
	latest, err := repo.LatestArchivedAt(ctx, "eod")
	if err != nil {
		return time.Time{}, err
	}
	var from time.Time
	if latest != nil {
		from = *latest
	}
	// ut-docs#5074 M6: a promoted till starts its next Z no earlier than
	// the previous main till's last copied close — everything before it was
	// in that till's Z. Unset on every till that was never promoted with a
	// copy, so the window is unchanged there.
	if floor := eodWindowFloor(ctx, d); floor.After(from) {
		from = floor
	}
	return from, nil
}

// readEODWindow reads the Z figures for [from, to): the instant report, the
// per-VAT-rate and method x rate breakdowns from ONE snapshot read of the
// sales, and the display-only local From/To stamps. It does not attach a
// fiscal device and writes nothing.
func readEODWindow(ctx context.Context, repo *data.POSRepo, from, to time.Time) (data.EODReport, error) {
	rep, err := repo.EndOfDayInstant(ctx, from, to)
	if err != nil {
		return rep, err
	}
	// Per-VAT-rate breakdown (ut-docs#1003) + method x VAT-rate cross-tab
	// (ut-docs#1004): SalesForTaxBandsInstant DIRECTLY, never the existing
	// attachEODBands/rep.Day=="" fallback into the calendar-date
	// SalesForTaxBands (ADR-0066 Decision 6) — SQLite's date() parses an
	// RFC3339 bound without error, so that fallback would silently degrade
	// this report to calendar-day banding with no error and no test
	// failure, breaking sum(band.Tax) == TaxNet in the one artifact an
	// accountant reconciles against. One snapshot read (same ut-docs#1004
	// review finding attachEODBands' own doc comment cites: two independent
	// reads a moment apart could let a sale completing in between appear in
	// one breakdown and not the other), computed here, not inside
	// EndOfDayInstant, because the banding math needs internal/pos (see
	// eod_tax_bands.go). Must succeed BEFORE the report is archived: the
	// archive is write-once per period, so a report archived without these
	// tables could never be repaired.
	salesForBands, err := repo.SalesForTaxBandsInstant(ctx, from, to)
	if err != nil {
		return rep, err
	}
	rep.TaxBands = computeEODTaxBandsFromSales(salesForBands)
	rep.MethodTaxBands = computeEODMethodTaxBandsFromSales(salesForBands)
	// Display-only period (ADR-0066 Decision 6): the shop's LOCAL offset,
	// never UTC — a UTC-stamped close on a till at a large positive offset
	// would display a calendar date shifted from the shop's own, the exact
	// confusion ADR-0057 removed. from stays "" (omitempty) on the till's
	// first-ever close — there is no previous close instant to show.
	// rep.Day is left empty (its zero value) — this is the "eod" kind's new
	// path, not EndOfDay's calendar-day one.
	if !from.IsZero() {
		rep.From = from.Local().Format(time.RFC3339)
	}
	rep.To = to.Local().Format(time.RFC3339)
	return rep, nil
}

// eodActorName resolves a user id to its display name for the printed
// "generated by" line; the raw id when unresolvable.
func eodActorName(ctx context.Context, d *common.Deps, actor string) string {
	name := actor
	if actor != "" {
		if u, ok, lerr := data.NewAuthRepo(d.Db).GetUser(ctx, actor); lerr == nil && ok && u.DisplayName != "" {
			name = u.DisplayName
		}
	}
	return name
}

// generateEOD produces, archives and (best-effort) prints the close-to-close
// report (ADR-0066). Idempotent per local calendar day: returns
// createdNew=false when a close already happened today (ArchiveReport's
// atomic double-close guard, ut-docs#1140 — the real correctness boundary;
// see eodDue's pre-check below for the cheap up-front version).
//
// The window is [previous close, to) — ADR-0066 Decision 2/3: `from` comes
// from LatestArchivedAt (nil on the till's first-ever close → unbounded
// lower bound), `to` is the NEXT WHOLE SECOND after the clock (zCloseBound,
// ut-docs#5831: stored stamps are whole seconds, so a truncated `to` would
// push same-second rows into the next close; the write lock is held until
// the clock reaches `to`, at most one second) captured ONCE here so the query window,
// the archived period, and the NEXT close's `from` (read back via
// LatestArchivedAt off this row's own created_at) all agree — a second,
// independent clock read anywhere in this path would leave a sub-second gap
// or overlap between consecutive closes (Decision 5's clock-skew fix).
//
// actor/blockedActorID (ut-docs#794) let the two very different callers
// each get the audit attribution they need from the SAME function, rather
// than forking generateEOD in two: StartEODScheduler's unattended ticker
// passes ("system", "") — unchanged from before this card, no elevation
// involved, never prompts. POST /api/reports/eod/run runs checkOrElevate
// FIRST and passes the resolved actor (session user, or the approver once
// elevated) plus blockedActorID (the originally-blocked session user, set
// only when elevated) so the eod_generated entry gets the same dual
// attribution every other checkOrElevate site already writes.
//
// annotation (ut-docs#1012) is an optional free-text note carried onto the
// report itself (rep.Annotation) and printed on the Z-Bon — "" for the
// unattended scheduler tick (same "no operator involved" convention as
// actor="system" above), or whatever the manual run's form supplied.
func generateEOD(ctx context.Context, d *common.Deps, actor, blockedActorID, annotation string) (data.EODReport, bool, error) {
	eodInFlight.Add(1) // no restart and no update under it (ut-docs#8701)
	defer eodInFlight.Add(-1)
	repo := data.NewPOSRepo(d.Db)
	from, err := eodWindowFrom(ctx, d, repo)
	if err != nil {
		return data.EODReport{}, false, err
	}
	// ut-docs#5769 (ADR-0066 amendment): take the write lock BEFORE `to` and
	// hold it until every window read is done, so a concurrent apply (sale
	// replay, journaled no-sale/cleared basket) either committed before
	// (stamp < to, visible here) or runs after (stamp >= to, the next Z).
	// Released before the archive write below, which takes the lock itself.
	//
	// M1: the held section carries its own deadline, below the 5 s
	// busy_timeout other writers wait on: a slow Z fails ITSELF (nothing is
	// archived; the scheduler retries next tick) rather than stalling a
	// checkout past busy_timeout. Every read below uses hctx.
	hctx, hcancel := context.WithTimeout(ctx, eodHoldDeadline)
	heldAt := time.Now()
	release, lerr := repo.HoldWriteLock(hctx)
	if lerr != nil {
		hcancel()
		return data.EODReport{}, false, lerr
	}
	var relOnce sync.Once
	releaseHeld := func() {
		relOnce.Do(func() {
			release()
			hcancel()
			if held := time.Since(heldAt); held > time.Second {
				logging.L().Warnf("eod: write lock held %s (checkouts queue behind it)", held.Round(time.Millisecond))
			} else {
				logging.L().Debugf("eod: write lock held %s", held.Round(time.Millisecond))
			}
		})
	}
	defer releaseHeld()
	// ut-docs#5831: the next whole second (see zCloseBound); the lock is held
	// below until the clock reaches it.
	to := zCloseBound(eodClock.now())
	rep, err := readEODWindow(hctx, repo, from, to)
	if err != nil {
		return rep, false, err
	}
	// Turkish YN ÖKC device Z-status/reconciliation (ut-docs#2410) — same
	// [from, to) window, best-effort (see attachEODFiscalDevice's own doc
	// comment): a non-TR shop, or TR without the plugin active, leaves
	// rep.FiscalDevice nil.
	attachEODFiscalDevice(hctx, d, repo, &rep, from, to)
	// Hold the lock until the clock reaches `to`: a row committed after the
	// release is then stamped >= to (next Z), never inside [from, to) unseen.
	// Overlaps the read time above, so at most one second. A ctx error (hold
	// deadline) fails the Z itself; nothing is archived and the scheduler retries.
	// M1: skipped when the latest close already covers this day: the archive
	// below refuses it, nothing is written, so the lock need not be held on.
	latest, lerr2 := repo.LatestArchivedAt(hctx, "eod")
	if lerr2 != nil {
		return rep, false, lerr2
	}
	if !eodDoneToday(latest, to.Add(-time.Second)) {
		if werr := eodClock.waitUntil(hctx, to); werr != nil {
			return rep, false, werr
		}
	}
	releaseHeld() // every window read is done (idempotent)
	// Who generated it, plus the annotation (ut-docs#1012). GeneratedBy
	// resolves actor (a user id) to its display name via the same
	// users-table join precedent internal/data's audit/order-status
	// lookups already use — this also covers the unattended scheduler's
	// "system" actor, itself a real seeded user (migration
	// 003_system_user.sql: id='system', display_name='System'), so it
	// prints as "System" rather than the raw lowercase id. Falls back to
	// the raw actor string only for a genuinely unresolvable id (a stale/
	// deleted user) or a lookup error — never blocks report generation on
	// a resolution failure.
	rep.GeneratedBy = eodActorName(ctx, d, actor)
	rep.Annotation = strings.TrimSpace(annotation)
	// period = the close instant itself, same local-offset RFC3339 form as
	// rep.To (ADR-0066 Decisions 4 and 6 — period's text form matches what
	// gets displayed, and stays sort-safe against old calendar-date periods
	// since a same-day RFC3339 value is a strict text extension of its date
	// prefix). This is now report_archive's own unique key for this row,
	// replacing the old "day" string as the audit entry's entity_id too.
	period := rep.To
	// A restore jump not yet reported rides on this Z (ut-docs#5068). A read
	// failure is logged and the Z still closes: the jump itself is already
	// in force, only its explanatory note is lost.
	if m, merr := repo.PendingRestoreMarker(ctx); merr != nil {
		logging.L().Errorf("eod: read restore marker: %v", merr)
	} else {
		rep.RestoredFromBackup = m
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		return rep, false, err
	}
	// rep.FirstReceipt/LastReceipt (MIN/MAX receipt_no, computed in
	// EndOfDayInstant) ride along as queryable columns (ut-docs#1080) so a
	// future accounting export (ut-docs#1036) needn't parse content_json.
	// closedAt=to (ADR-0066 Decision 4/5): written INTO created_at instead
	// of a second, independent datetime('now') read — this is both the
	// clock-skew fix (the next close's `from`, read back via
	// LatestArchivedAt, must be byte-identical to this `to`) and what arms
	// the atomic double-close guard folded into this same insert.
	created, err := repo.ArchiveReport(ctx, "eod", period, raw, rep.FirstReceipt, rep.LastReceipt, to)
	if err != nil || !created {
		return rep, created, err
	}
	// Noted before the print, which can take 15 seconds; sent after it, in the
	// background.
	closing, tell := saveFiscalDayClose(ctx, d, period, to)
	if rep.RestoredFromBackup != nil {
		if cerr := repo.ClearRestoreMarker(ctx); cerr != nil {
			logging.L().Errorf("eod: clear restore marker: %v", cerr)
		}
	}
	payload := map[string]any{"net": rep.Net, "sales": rep.SalesCount}
	now := time.Now().UTC().Format(time.RFC3339)
	if blockedActorID != "" {
		_ = repo.InsertAuditElevated(ctx, nil, actor, blockedActorID, "report", period, "eod_generated", payload, now, "")
	} else {
		_ = repo.InsertAudit(ctx, nil, actor, "report", period, "eod_generated", payload, now, "")
	}
	if cfg := printerConfig(ctx, d); cfg.Enabled() {
		articleMode, articleCap := resolveEODArticlePrintSettings(ctx, d)
		doc := buildEODDoc(rep, shopNameOrEmpty(ctx, d), cfg.Charset, articleMode, articleCap)
		doc.TestLine = testShopLine(ctx, d, httpx.DefaultLocale())
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if perr := print.PrintDoc(pctx, cfg, doc); perr != nil {
			logging.L().Errorf("eod print: %v", perr)
		}
	}
	if tell {
		startDayClose(ctx, d, closing)
	}
	return rep, true, nil
}

// eodDue is the pure schedule decision: run when enabled, past the
// configured local time, and today's report doesn't exist yet — so a till
// that was off at closing time catches up at next boot.
func eodDue(now time.Time, enabled bool, hhmm string, alreadyDone bool) bool {
	if !enabled || alreadyDone || !eodTimeRe.MatchString(hhmm) {
		return false
	}
	nowHM := now.Format("15:04")
	return nowHM >= hhmm
}

// reportPruneDue is the pure once-per-calendar-day gate for the
// report_archive age-based prune step hosted on StartEODScheduler's own
// tick (ADR-0040 §2, ut-docs#571 card 1). Unlike eodDue, the prune has no
// DB-backed idempotency marker of its own (there's no "already archived
// today" row to check) — StartEODScheduler's closure tracks lastPruneDay
// in-memory instead; an extra run after a process restart on the same day
// is harmless because the delete itself is naturally idempotent.
func reportPruneDue(today, lastPruneDay string) bool {
	return today != lastPruneDay
}

// reportRetentionCutoff is "now minus 10 calendar years" formatted
// "YYYY-MM-DD" (ADR-0040 §2, till mode) — the bound PruneReportArchiveOlderThan
// compares as plain text against report_archive.period. Since ADR-0066 a
// "eod" row's period is no longer always this format (it's the close
// instant, RFC3339, for a close generated under the new scheme), but this
// bare-date cutoff still compares correctly against either form (see
// PruneReportArchiveOlderThan's own doc comment) — no change needed here
// beyond this note.
// Deliberately calendar years (AddDate), not a fixed day count: 10 calendar
// years always spans at least data.GlobalArchiveMinDays (3650) days — every
// 10-year span contains 2 or 3 leap days, so this window is always a few
// days *more* generous than the country_settings floor, never less.
// TestReportRetentionCutoffNeverShorterThanGlobalArchiveMinDays (below)
// pins that relationship so the two can't silently drift the other way
// (ut-docs#659 review finding B2 — GlobalArchiveMinDays and this cutoff
// used to be two independently-spelled "10 years" with nothing tying them
// together).
func reportRetentionCutoff(now time.Time) string {
	return now.AddDate(-10, 0, 0).Format("2006-01-02")
}

// pruneReportArchive runs the report_archive prune once per calendar day
// (ADR-0040 §2 as amended by ADR-0147 §4). The predicate depends on the
// retention mode, the same on every till:
//
//	till  → rows older than 10 years
//	cloud → rows the cloud has acked (any age)
//	both  → rows acked AND older than 10 years
//
// Every till uploads its own Z chain (cloudsync.pushReportArchives, an
// additional till under its own till_id — ut-docs#4438, ADR-0147
// amendment 2), so on every till cloud_acked_at means the cloud holds that
// till's row. Every predicate keeps each kind's newest and highest-Z row
// (data.reportArchiveKeepClause), so the Z chain survives. An unknown mode
// value prunes like till — never more than the 10-year floor allows.
// lastPruneDay is only advanced past a successful run — a transient DB
// error is retried on the next tick rather than skipped for the day.
func pruneReportArchive(ctx context.Context, d *common.Deps, repo *data.POSRepo, now time.Time, lastPruneDay *string) {
	today := now.Format("2006-01-02")
	if !reportPruneDue(today, *lastPruneDay) {
		return
	}
	mode, _, _ := d.Settings.Get(ctx, common.KeyReportRetentionMode)
	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = common.ReportRetentionModeTill
	}
	mainTill := reportArchiveOnMainTill(ctx, d)
	cutoff := reportRetentionCutoff(now)
	var n int64
	var err error
	predicate := "age"
	switch {
	case mode == common.ReportRetentionModeCloud:
		predicate = "acked"
		n, err = repo.PruneReportArchiveAcked(ctx)
	case mode == common.ReportRetentionModeBoth:
		predicate = "acked_and_age"
		n, err = repo.PruneReportArchiveAckedOlderThan(ctx, cutoff)
	default:
		n, err = repo.PruneReportArchiveOlderThan(ctx, cutoff)
	}
	if err != nil {
		logging.L().Errorf("report archive prune: %v", err)
		return
	}
	*lastPruneDay = today
	logging.L().Infof("report archive pruned: %d row(s) (mode %s, %s, cutoff %s)", n, mode, predicate, cutoff)
	if n > 0 {
		// This permanently destroys rows ADR-0040 itself designates a
		// retained legal record -- unlike a manager-triggered action (e.g.
		// ResetTransactionHistory), it's fully automatic, so the audit
		// trail is the only record that it happened at all. Best-effort:
		// the rows are already gone either way, so a failed audit write
		// logs but doesn't retry/block the scheduler.
		if err := repo.InsertAudit(ctx, nil, "system", "report_archive", cutoff, "report_archive_pruned",
			map[string]any{"rows_deleted": n, "cutoff": cutoff, "mode": mode, "predicate": predicate, "main_till": mainTill},
			time.Now().UTC().Format(time.RFC3339), ""); err != nil {
			logging.L().Errorf("report archive prune: audit write failed: %v", err)
		}
	}
}

// reportArchiveOnMainTill reports whether this till is the shop's main (or
// only) till: no sync.primary_url — the same test cloudsync uses to decide
// whether its uploads carry a till_id. Recorded on the prune audit row.
func reportArchiveOnMainTill(ctx context.Context, d *common.Deps) bool {
	v, _, _ := d.Settings.Get(ctx, "sync.primary_url")
	return strings.TrimSpace(v) == ""
}

// eodSchedulerTick is StartEODScheduler's per-tick body, pulled out to a
// package-level function (ut-docs#794 review — same shape as
// pruneReportArchive below) so a test can drive the REAL scheduler code
// path directly instead of only proving generateEOD behaves given
// test-supplied ("system", "") args. Unattended by construction: there is
// no *http.Request here, so it's never reachable through checkOrElevate —
// generateEOD is always called with the literal ("system", "") actor pair.
func eodSchedulerTick(ctx context.Context, d *common.Deps, repo *data.POSRepo) {
	eodSchedulerTickAt(ctx, d, repo, time.Now())
}

func eodSchedulerTickAt(ctx context.Context, d *common.Deps, repo *data.POSRepo, now time.Time) {
	get := func(key string) string {
		v, _, _ := d.Settings.Get(ctx, key)
		return strings.TrimSpace(v)
	}
	enabled := get(keyEODEnabled) == "true"
	hhmm := get(keyEODTime)
	// alreadyDone (ADR-0066 Decision 5, ut-docs#1140/#1141): moved off
	// HasArchivedReport(ctx, "eod", day) — there is no "day" concept for
	// the "eod" kind anymore — to LatestArchivedAt's result falling on
	// TODAY's LOCAL calendar day. This is the cheap up-front pre-check
	// only, so a due-but-already-closed tick doesn't even attempt
	// generation; the actual guard against a double-close is the atomic
	// insert-time predicate ArchiveReport folds into its INSERT (Decision
	// 4). latest is parsed UTC-naive (see LatestArchivedAt's own doc
	// comment) — convert with .Local(), never time.ParseInLocation, so
	// this doesn't reproduce ADR-0057's original off-UTC bug class.
	latest, err := repo.LatestArchivedAt(ctx, "eod")
	if err != nil {
		return
	}
	done := eodDoneToday(latest, now)
	// An open sale goes first (ut-docs#9002). A close that waits stays due until
	// it ran or somebody closed the day by hand.
	state := get(keyEODWait)
	since, waiting := eodWaitingSince(state, now)
	if state != "" && (!waiting || !enabled || done) {
		saveEODWait(ctx, d, state, "")
		state, waiting = "", false
	}
	// A schedule change made from my. today may keep or skip today's close.
	if !waiting && !eodDue(now, enabled, eodTimeToday(now, hhmm, get(keyEODCarry)), done) {
		return
	}
	if !waiting {
		since = now
	}
	if now.Before(eodWaitEnd(since, get(keyReportsBusinessDayStart))) && eodHeldBySale(ctx, d) {
		if !waiting {
			saveEODWait(ctx, d, state, since.UTC().Format(time.RFC3339))
			logging.L().Infof("end-of-day report waits for an open sale")
		}
		return
	}
	if _, created, err := generateEOD(ctx, d, "system", "", ""); err != nil {
		logging.L().Errorf("eod scheduled run: %v", err)
		return
	} else if created {
		logging.L().Infof("end-of-day report generated")
	}
	saveEODWait(ctx, d, state, "")
}

// StartEODScheduler runs the background end-of-day loop (docs: G30). Lives
// in pages because the printer/settings plumbing is here. wg registers the
// loop with app.Run's shutdown drain (ut-docs#153) — the caller must pass
// bgCtx (not ctx), same requirement as StartCloudSync.
func StartEODScheduler(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.eodScheduler")
		defer wg.Done()
		repo := data.NewPOSRepo(d.Db)
		lastPruneDay := ""
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				eodSchedulerTick(ctx, d, repo)
				cancelSignedNoSales(ctx, d, time.Now())
				retryFiscalDayClose(ctx, d, time.Now())
				askAgainCashMovements(ctx, d, time.Now())
				pruneReportArchive(ctx, d, repo, time.Now(), &lastPruneDay)
			}
		}
	}()
}

// registerEODAPI mounts run-now, settings and the archive list endpoints.
//
// ut-docs#794 / ADR-0052 §2 scope note: the ADR originally scoped
// checkOrElevate to handlers that ALREADY wrote an audit entry for their
// action — only POST /api/reports/eod/run met that bar (via generateEOD's
// own InsertAudit). The other 5 eod_report sites here (print/{period},
// range, and — in registerReportArchiveAPI below — report-retention and
// archive/export) wrote NO audit entry before this card, and 2 of those 5
// (range, archive/export) are read-only exports rather than state
// mutations, which §2 also carves out ("mutating ... actions only").
// Judgment call made here, not a formal ADR amendment: this card's own
// text named all 6 as in scope, an export still leaves a real trail of
// which financial data left the shop and to whom, and wiring elevation
// onto a site without also giving it the audit write §2 requires would be
// a silent, undetectable gap — so all 5 get the same
// checkOrElevate/InsertAuditElevated treatment as the 3 already-shipped
// sites, rather than leaving 5 of this card's own 6 named sites
// unimplemented. Mirrors migration 042's own precedent of recording a
// judgment call inline rather than blocking on a new ADR for it.

func registerEODAPI(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewPOSRepo(d.Db)
	registerEODDayX(mux, d)                                                    // ut-docs#5800: day-so-far X report
	mux.HandleFunc("GET /api/reports/eod/closing", handleFiscalClosingLine(d)) // ut-docs#9002
	mux.HandleFunc("GET /ui/fiscal/closing-wait", handleFiscalClosingWait())   // ut-docs#9002

	mux.HandleFunc("POST /api/reports/eod/run", func(w http.ResponseWriter, r *http.Request) {
		// Mutating + audit-writing (ut-docs#557/#794): a denied session gets
		// an in-place PIN re-auth instead of a flat 403. generateEOD's own
		// audit write (inside it, not here) is what actually needs the
		// resolved actor/blockedActorID — see its doc comment.
		elev := checkOrElevate(d, r, "eod_report", r.FormValue("override_pin"))
		if elev.Outcome == needsElevation {
			locale := httpx.ResolveLocale(w, r)
			renderElevationPrompt(w, r, "/api/reports/eod/run", "#eod-msg",
				httpx.T(locale, "elevation.summary.eod_run"), nil, elev)
			return
		}
		actorID := elev.ActorID
		blockedActorID := ""
		if elev.Outcome == elevated {
			actorID = elev.ApproverID
			blockedActorID = elev.ActorID
		}
		// actorID is who generateEOD's GeneratedBy (ut-docs#1012) prints
		// on the Z-Bon. On an elevated run that's the APPROVING manager,
		// not the originally-blocked cashier who triggered the request —
		// same choice InsertAuditElevated already makes for the audit
		// entry's primary actor (blockedActorID rides along there, but
		// the printed report only ever shows the one name).
		// ADR-0066 Decision 5: a manual run IS a close now, exactly like the
		// scheduler's — its window is [LatestArchivedAt(ctx,"eod"), now),
		// computed inside generateEOD itself; no "day" request concept
		// threaded through here anymore.
		locale := httpx.ResolveLocale(w, r)
		// annotation (ut-docs#1012): an optional free-text form value —
		// no dedicated UI input yet (see the issue's close-out note), but
		// any client (a future UI, or a manual request) can already send
		// it, and it's stored + printed the moment it does. Validated
		// BEFORE generateEOD runs, not after: a rejected annotation must
		// not consume the day's one-shot archive attempt.
		annotation := r.FormValue("annotation")
		if err := validateEODAnnotation(annotation); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rep, created, err := generateEOD(r.Context(), d, actorID, blockedActorID, annotation)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, httpx.T(locale, "reports.eod.failed"))
			return
		}
		if !created {
			fmt.Fprintf(w, `<span class="muted">%s</span> %s`, httpx.T(locale, "reports.eod.exists"), openClosingLine(r.Context(), d, locale))
			return
		}
		fmt.Fprintf(w, `<span>✓ %s — %s %s</span> %s`, httpx.T(locale, "reports.eod.done"),
			httpx.T(locale, "reports.eod.net"), httpx.FormatMoneyDisplay(rep.DisplayNet().Minor(), locale), fiscalClosingLine(r.Context(), d, "day-"+rep.To, locale))
	})

	// Reprint an archived report.
	mux.HandleFunc("POST /api/reports/eod/print/{period}", func(w http.ResponseWriter, r *http.Request) {
		period := r.PathValue("period")
		// ut-docs#794 review finding (nit): confirm the period actually
		// exists BEFORE elevating — sync_api.go's own precedent (cited
		// elsewhere in this file) is "don't burn a PIN entry/shared-device
		// lockout slot on a request that's refused either way."
		has, err := repo.HasArchivedReport(r.Context(), "eod", period)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "eod.err.check_failed", "eod_print_check", err)
			return
		}
		if !has {
			http.Error(w, "report not found", http.StatusNotFound)
			return
		}
		// Mutating + audit-writing (ut-docs#794): no extra form fields to
		// replay on retry — the dialog re-POSTs to r.URL.Path, which already
		// carries {period} — so no Hidden entries needed, unlike the sites
		// below whose fields live in the request body.
		elev := checkOrElevate(d, r, "eod_report", r.FormValue("override_pin"))
		if elev.Outcome == needsElevation {
			locale := httpx.ResolveLocale(w, r)
			renderElevationPrompt(w, r, r.URL.Path, "#eod-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.eod_reprint"), period), nil, elev)
			return
		}
		actorID := elev.ActorID
		if elev.Outcome == elevated {
			actorID = elev.ApproverID
		}
		// ut-docs#1323: a direct indexed (kind, period) lookup, in place of
		// loading up to 100 full report blobs (including their large
		// content_json) via ListArchivedReports just to linear-scan for
		// this one row — report_archive already has a UNIQUE(kind, period)
		// index to serve exactly this query.
		a, found, err := repo.GetArchivedReport(r.Context(), "eod", period)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "eod.err.list_failed", "eod_print_list", err)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !found {
			http.Error(w, "report not found", http.StatusNotFound)
			return
		}
		var rep data.EODReport
		if err := json.Unmarshal([]byte(a.Content), &rep); err != nil {
			http.Error(w, "report not found", http.StatusNotFound)
			return
		}
		cfg := printerConfig(r.Context(), d)
		if !cfg.Enabled() {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, httpx.T(locale, "settings.printer.test_failed"))
			return
		}
		// Deliberately the CURRENT live setting, not whatever was in effect
		// when this report was originally closed (ut-docs#1650 review finding
		// 2) — same convention this handler already follows for
		// shopNameOrEmpty/cfg.Charset just above: a reprint reflects
		// today's config. `rep.Articles` itself is unaffected (the archive's
		// content_json always holds every article; only how many of them
		// this handler prints changes), and the on-screen archived-report
		// list is a separate code path that always shows every article
		// regardless of this setting either way — so nothing is lost,
		// though a manager who switched to "off" since the original close
		// gets a reprint with no BY ARTICLE section and no "+N more"-style
		// marker that anything is missing, unlike "capped".
		articleMode, articleCap := resolveEODArticlePrintSettings(r.Context(), d)
		doc := buildEODDoc(rep, shopNameOrEmpty(r.Context(), d), cfg.Charset, articleMode, articleCap)
		doc.TestLine = testLineFor(r.Context(), d, a.TestMode, httpx.DefaultLocale())
		if perr := print.PrintDoc(r.Context(), cfg, doc); perr != nil {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, httpx.T(locale, "settings.printer.test_failed"))
			return
		}
		now := time.Now().UTC().Format(time.RFC3339)
		if elev.Outcome == elevated {
			_ = repo.InsertAuditElevated(r.Context(), nil, actorID, elev.ActorID, "report", period, "eod_reprinted", nil, now, "")
		} else {
			_ = repo.InsertAudit(r.Context(), nil, actorID, "report", period, "eod_reprinted", nil, now, "")
		}
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "journal.reprinted"))
	})

	// Date-ranged Z-report (ut-docs#57), summary granularity, ad hoc — not
	// archived or auto-printed, unlike the scheduled single-day flow above.
	// Downloaded directly as a JSON file (Content-Disposition: attachment),
	// same precedent as GET /api/backup/download/{name}.
	mux.HandleFunc("POST /api/reports/eod/range", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		from := strings.TrimSpace(r.Form.Get("from"))
		to := strings.TrimSpace(r.Form.Get("to"))
		if !eodDateRe.MatchString(from) || !eodDateRe.MatchString(to) {
			http.Error(w, "from and to must be YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		if from > to {
			http.Error(w, "from must not be after to", http.StatusBadRequest)
			return
		}
		// ut-docs#1321: unlike its sibling /api/reports/archive/export
		// (maxReportArchiveExportRange, small per-day report_archive blobs),
		// this endpoint loads full per-sale/sale_line/payment rows for the
		// whole span (EndOfDayRange) — the same heavy per-sale-row shape
		// data_api.go's export bounds with maxExportRange/maxExportRangeDays
		// (ut-docs#229), so it reuses that same 366-day cap rather than the
		// archive-export one. eodDateRe above only guarantees the DIGIT
		// SHAPE (\d{4}-\d{2}-\d{2}), not a valid calendar date — "9999-99-99"
		// matches it but fails time.Parse, and a discarded error there would
		// leave both dates at the zero value, making toDate.Sub(fromDate)==0
		// and silently bypassing this cap (independent review finding).
		// Explicit errors here, mirroring data_api.go's identical from/to
		// parse a few hundred lines up.
		fromDate, err := time.Parse("2006-01-02", from)
		if err != nil {
			http.Error(w, "from must be YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		toDate, err := time.Parse("2006-01-02", to)
		if err != nil {
			http.Error(w, "to must be YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		if toDate.Sub(fromDate) > maxExportRange {
			http.Error(w, fmt.Sprintf("date range exceeds the %d-day maximum", maxExportRangeDays), http.StatusBadRequest)
			return
		}
		// Mutating + audit-writing (ut-docs#794): the SAME checkOrElevate
		// gate as every other site here, but this handler's caller is raw
		// fetch(), not htmx (it needs Content-Disposition-triggered blob
		// download, which htmx can't do) — see app.js's
		// utPostWithElevation, which detects this HTML response by
		// Content-Type (renderElevationPrompt sets it explicitly for
		// exactly this reason) and drives the SAME shared dialog manually.
		elev := checkOrElevate(d, r, "eod_report", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/reports/eod/range", "#eod-range-msg",
				fmt.Sprintf(httpx.T(httpx.ResolveLocale(w, r), "elevation.summary.eod_range_export"), from, to),
				[]elevationHiddenField{{Name: "from", Value: from}, {Name: "to", Value: to}}, elev)
			return
		}
		actorID := elev.ActorID
		if elev.Outcome == elevated {
			actorID = elev.ApproverID
		}
		rep, err := repo.EndOfDayRange(r.Context(), from, to)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "eod.err.range_failed", "eod_range_query", err)
			return
		}
		// Per-VAT-rate breakdown (ut-docs#1003) + method x VAT-rate cross-tab
		// (ut-docs#1004), same as generateEOD's single-day flow — see
		// eod_tax_bands.go for why it's not inside EndOfDayRange itself, and
		// attachEODBands' own doc comment for why both come from one read.
		if err := attachEODBands(r.Context(), repo, &rep); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "eod.err.range_failed", "eod_range_bands", err)
			return
		}
		// Turkish YN ÖKC device Z-status/reconciliation (ut-docs#2410),
		// same best-effort convention as generateEOD's single-day flow.
		// fromDate/toDate above were parsed for the maxExportRange check
		// and sit at UTC midnight; EndOfDayRange itself buckets on the
		// shop's LOCAL calendar day (sales.local_date, ut-docs#869), so the
		// instant window handed to the device query must be the same local
		// days — localDayWindow re-anchors both to local midnight and makes
		// the upper bound exclusive so the whole `to` day is included.
		fromInstant, toInstant := localDayWindow(fromDate, toDate)
		attachEODFiscalDevice(r.Context(), d, repo, &rep, fromInstant, toInstant)
		raw, err := json.Marshal(rep)
		if err != nil {
			// Not provably unreachable, so it is handled rather than ignored:
			// EODReport (pos_repo.go) carries no chan/func/cyclic pointer, but
			// DeptSales.Qty IS a float64 (SUM over sale_lines.quantity, a REAL
			// column), and json.Marshal rejects a non-finite float outright
			// ("json: unsupported value: +Inf"). Departments is populated
			// whenever from == to, which a single-day range export does.
			// Reaching this therefore needs a non-finite quantity to already be
			// persisted; nothing on the write path currently rejects one (see
			// the follow-up card from the ut-docs#945 review), so there is no
			// forced-failure test here yet -- the guard exists precisely so
			// that day surfaces a translated message, not a raw encoder error.
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "eod.err.range_failed", "eod_range_encode", err)
			return
		}
		now := time.Now().UTC().Format(time.RFC3339)
		payload := map[string]any{"from": from, "to": to}
		if elev.Outcome == elevated {
			_ = repo.InsertAuditElevated(r.Context(), nil, actorID, elev.ActorID, "report", from+"_to_"+to, "eod_range_exported", payload, now, "")
		} else {
			_ = repo.InsertAudit(r.Context(), nil, actorID, "report", from+"_to_"+to, "eod_range_exported", payload, now, "")
		}
		filename := fmt.Sprintf("z-report-%s-to-%s.json", from, to)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	})

	// Schedule settings (manager): enable + local time, plus (ut-docs#519)
	// the reports business-day-start boundary — a sibling field on this
	// same settings panel/endpoint rather than a new settings page.
	mux.HandleFunc("POST /api/settings/eod", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		hhmm := strings.TrimSpace(r.Form.Get("time"))
		enabledRaw := r.Form.Get("enabled")
		enabled := enabledRaw == "on" || enabledRaw == "1"
		if enabled && !eodTimeRe.MatchString(hhmm) {
			http.Error(w, "time must be HH:MM", http.StatusBadRequest)
			return
		}
		bizDayStart := strings.TrimSpace(r.Form.Get("business_day_start"))
		if bizDayStart != "" && !eodTimeRe.MatchString(bizDayStart) {
			http.Error(w, "business_day_start must be HH:MM", http.StatusBadRequest)
			return
		}
		// First day of the week (ut-docs#8933). "" is the country's default,
		// stored as such so it keeps following the shop's country.
		weekStart := strings.TrimSpace(r.Form.Get("week_start"))
		if _, ok := data.ParseWeekday(weekStart); weekStart != "" && !ok {
			http.Error(w, "week_start must be a day of the week", http.StatusBadRequest)
			return
		}
		// Printed "BY ARTICLE" section (ut-docs#1650) — a sibling field on
		// this same panel/endpoint, same "blank means unconfigured/default"
		// convention as business_day_start above (resolveEODArticlePrintSettings
		// is what actually applies the shipped default at print time).
		articlePrintMode := strings.TrimSpace(r.Form.Get("article_print_mode"))
		if articlePrintMode != "" && articlePrintMode != eodArticlePrintAll &&
			articlePrintMode != eodArticlePrintCapped && articlePrintMode != eodArticlePrintOff {
			http.Error(w, "article_print_mode must be all, capped or off", http.StatusBadRequest)
			return
		}
		articlePrintCapRaw := strings.TrimSpace(r.Form.Get("article_print_cap"))
		if articlePrintCapRaw != "" {
			if n, err := strconv.Atoi(articlePrintCapRaw); err != nil || n < 1 || n > eodArticlePrintCapMax {
				http.Error(w, fmt.Sprintf("article_print_cap must be a whole number between 1 and %d", eodArticlePrintCapMax), http.StatusBadRequest)
				return
			}
		}
		// Mutating + audit-writing (ut-docs#794): validated above (sync_api.go's
		// precedent — don't burn a PIN entry on a request that 400s either
		// way), gated below. Hidden replays the other two fields so the
		// dialog's retry re-submits the SAME settings, not blank ones —
		// this form has hx-swap="none" (no visible hx-target of its own),
		// so HxTarget here points at a dedicated message span
		// (#eod-settings-msg, reports_tab_eod.html) that exists purely for
		// the elevation retry's response to land in.
		elev := settingsChangeCheck(d, r, "eod_report", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			locale := httpx.ResolveLocale(w, r)
			// ut-docs#794 review finding (should-fix): the summary must
			// name the actual value being approved, not just "the schedule
			// changed" — silently turning OFF the automatic Z-report is the
			// concrete risk a static summary would hide from the approver
			// (ADR-0052 §3).
			summary := httpx.T(locale, "elevation.summary.eod_settings_disabled")
			if enabled {
				summary = fmt.Sprintf(httpx.T(locale, "elevation.summary.eod_settings_enabled"), hhmm)
			}
			renderElevationPrompt(w, r, "/api/settings/eod", "#eod-settings-msg", summary,
				[]elevationHiddenField{
					{Name: "enabled", Value: enabledRaw},
					{Name: "time", Value: hhmm},
					{Name: "business_day_start", Value: bizDayStart},
					{Name: "week_start", Value: weekStart},
					{Name: "article_print_mode", Value: articlePrintMode},
					{Name: "article_print_cap", Value: articlePrintCapRaw},
				}, elev)
			return
		}
		actorID := elev.ActorID
		if elev.Outcome == elevated {
			actorID = elev.ApproverID
		}
		// ut-docs#2997: one batch. reports.business_day_start and
		// reports.week_start are shop-wide and go through the main till on an
		// additional till; the other four keys are per-till and are written
		// here only after the main till accepted them. A refusal writes
		// nothing and is not audited.
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{
			keyEODEnabled:              fmt.Sprintf("%t", enabled),
			keyEODTime:                 hhmm,
			keyReportsBusinessDayStart: bizDayStart,
			data.ReportsWeekStartKey:   weekStart,
			keyEODArticlePrintMode:     articlePrintMode,
			keyEODArticlePrintCap:      articlePrintCapRaw,
			keyEODCarry:                "", // a local save applies as entered (eod_carry.go)
		}); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "eod_settings_save", err)
			return
		}
		now := time.Now().UTC().Format(time.RFC3339)
		payload := map[string]any{
			"enabled": enabled, "time": hhmm, "business_day_start": bizDayStart,
			"week_start":         weekStart,
			"article_print_mode": articlePrintMode, "article_print_cap": articlePrintCapRaw,
		}
		if elev.Outcome == elevated {
			_ = repo.InsertAuditElevated(r.Context(), nil, actorID, elev.ActorID, "report", "-", "eod_settings_changed", payload, now, "")
			// ut-docs#794 review finding (should-fix): a 204 never swaps at
			// all under htmx (not even the dialog retry's own OOB content),
			// so the plain-session path below keeps its existing 204 +
			// page-managed reload, but the elevation dialog's retry — which
			// has no reload of its own — needs a real body landing in
			// #eod-settings-msg or the approver gets zero confirmation that
			// anything happened.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(httpx.ResolveLocale(w, r), "elevation.approved"))
			return
		}
		_ = repo.InsertAudit(r.Context(), nil, actorID, "report", "-", "eod_settings_changed", payload, now, "")
		w.WriteHeader(http.StatusNoContent)
	})
}

// maxReportArchiveExportRangeDays bounds POST /api/reports/archive/export's
// [from, to] span. report_archive rows are small (one JSON blob per closed
// day, per ADR-0040 §3's own capacity sizing — "tens of MB over ten
// years"), and the whole point of this export is letting a shop hand an
// auditor its full retained window in one go, so the bound here is the
// retention floor (data.GlobalArchiveMinDays — the same single source of
// truth reportRetentionCutoff above and the country_settings floor both
// use) plus 10 days' slack, rather than data_api.go's 366-day bound, which
// exists to cap a much heavier per-sale-row payload.
const maxReportArchiveExportRangeDays = data.GlobalArchiveMinDays + 10

const maxReportArchiveExportRange = time.Duration(maxReportArchiveExportRangeDays) * 24 * time.Hour

// registerReportArchiveAPI mounts the report-retention-mode setting and the
// report_archive date-range export (ADR-0040 §1/§7, ut-docs#571 card 1).
// Coverage (earliest/latest/count) is read server-side into the settings
// page's own template data (settings_page.go) rather than a separate
// endpoint here, to keep the surface small.
func registerReportArchiveAPI(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewPOSRepo(d.Db)

	// The mode setting lives in report_retention_api.go (ADR-0147 §1): its
	// subscription gate reads internal/entitlement, which this sale-path
	// file must never import (ADR-0060 §5/§7, salepath_imports_test.go).
	registerReportRetentionModeAPI(mux, d, repo)

	// Bounded date-range export of the archive (ADR-0040 §7) — a shop
	// handing an auditor its retained reports. CSV: one row per archived
	// report (id/kind/period/created_at plus the report body as a JSON-
	// text column, keeping the shape simple rather than flattening each
	// report kind's own fields). JSON: the same rows as an array.
	mux.HandleFunc("POST /api/reports/archive/export", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		from := strings.TrimSpace(r.Form.Get("from"))
		to := strings.TrimSpace(r.Form.Get("to"))
		format := strings.TrimSpace(r.Form.Get("format"))
		if !eodDateRe.MatchString(from) || !eodDateRe.MatchString(to) {
			http.Error(w, "from and to must be YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		if from > to {
			http.Error(w, "from must not be after to", http.StatusBadRequest)
			return
		}
		if format != "csv" && format != "json" {
			http.Error(w, "format must be csv or json", http.StatusBadRequest)
			return
		}
		fromDate, err := time.Parse("2006-01-02", from)
		if err != nil {
			http.Error(w, "from must be YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		toDate, err := time.Parse("2006-01-02", to)
		if err != nil {
			http.Error(w, "to must be YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		// ut-docs#229's precedent: reject an over-wide range before ever
		// touching the repo layer, same shape as data_api.go's export.
		if toDate.Sub(fromDate) > maxReportArchiveExportRange {
			http.Error(w, fmt.Sprintf("date range exceeds the %d-day maximum", maxReportArchiveExportRangeDays), http.StatusBadRequest)
			return
		}

		// Mutating + audit-writing (ut-docs#794): same raw-fetch shape as
		// /api/reports/eod/range above (file download, so htmx can't drive
		// it) — see app.js's utPostWithElevation.
		elev := checkOrElevate(d, r, "eod_report", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/reports/archive/export", "#retention-export-msg",
				fmt.Sprintf(httpx.T(httpx.ResolveLocale(w, r), "elevation.summary.archive_export"), from, to, format),
				[]elevationHiddenField{
					{Name: "from", Value: from},
					{Name: "to", Value: to},
					{Name: "format", Value: format},
				}, elev)
			return
		}
		actorID := elev.ActorID
		if elev.Outcome == elevated {
			actorID = elev.ApproverID
		}

		rows, err := repo.ArchivedReportsInRange(r.Context(), from, to)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "eod.err.archive_export_failed", "eod_archive_export", err)
			return
		}
		now := time.Now().UTC().Format(time.RFC3339)
		payload := map[string]any{"from": from, "to": to, "format": format}
		if elev.Outcome == elevated {
			_ = repo.InsertAuditElevated(r.Context(), nil, actorID, elev.ActorID, "report", from+"_to_"+to, "report_archive_exported", payload, now, "")
		} else {
			_ = repo.InsertAudit(r.Context(), nil, actorID, "report", from+"_to_"+to, "report_archive_exported", payload, now, "")
		}

		if format == "json" {
			filename := fmt.Sprintf("report-archive-%s-to-%s.json", from, to)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(rows)
			return
		}

		filename := fmt.Sprintf("report-archive-%s-to-%s.csv", from, to)
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
		w.WriteHeader(http.StatusOK)
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"id", "kind", "period", "created_at", "content_json"})
		for _, row := range rows {
			_ = cw.Write([]string{row.ID, row.Kind, row.Period, row.CreatedAt, row.Content})
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			// Headers and a 200 are already on the wire -- nothing left to
			// do for the client, but this must not vanish silently: a
			// truncated CSV under a 200 is worse than an ignored error.
			logging.L().Errorf("report archive export: csv write: %v", err)
		}
	})
}
