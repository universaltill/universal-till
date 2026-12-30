package pages

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
	"github.com/universaltill/universal-till/internal/catalogtypes"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/print"
)

// Printer settings keys (docs: architecture/receipt-printing.md).
const (
	keyPrinterMode    = "printer.mode"    // off | network | device
	keyPrinterAddress = "printer.address" // host[:port]
	keyPrinterDevice  = "printer.device"  // /dev/usb/lp0
	keyPrinterCharset = "printer.charset" // utf8 | ascii | cp858 | win1250 | win1257 | win1253 | win1254
	// keyPrinterAuto is the LEGACY boolean (ADR-0089 superseded it with the
	// three-way keyPrinterReceiptPolicy). Read-only from now on: never
	// written by new saves, only consulted when keyPrinterReceiptPolicy is
	// unset so a shop that saved under the old checkbox keeps its behaviour
	// bit-for-bit without a migration.
	keyPrinterAuto = "printer.auto_print"
	// keyPrinterReceiptPolicy: always | ask | never (ADR-0089 Decision 1).
	keyPrinterReceiptPolicy = "printer.receipt_policy"
	keyPrinterKitchen       = "printer.kitchen_addr" // kitchen printer host[:port] or device path
	keyPrinterDrawerPin     = "printer.drawer_pin"   // "2" | "5" (ut-docs#1136)
	// keyPrinterVoucherSlip: "true" prints a slip per issued gift voucher
	// after the receipt; anything else is off (ut-docs#4247).
	keyPrinterVoucherSlip = "printer.voucher_slip"

	// Read-only here: the store identity the printer charset default is
	// resolved from (ut-docs#1728). Owned by settings.SaveRuntimeConfig.
	keyStoreCurrency = "store.currency"
	keyStoreLocale   = "store.locale"
	// keyStoreCountry: no longer read by this file (ADR-0089 addendum,
	// 2026-09-16 — the DE receipt-policy carve-out is rescinded); kept for
	// the tests in this package that still exercise country-keyed rows.
	keyStoreCountry = common.KeyCountry
)

// parseDrawerPin resolves the drawer_pin setting to 2 or 5. Anything else --
// unset, empty, corrupted, a future value this build doesn't know about --
// falls back to 2, the connector pin nearly every drawer already ships wired
// to and the byte Doc.DrawerPin's own zero value already defaults to; this
// keeps a garbled setting exactly as safe as never having set it at all.
func parseDrawerPin(v string) int {
	if strings.TrimSpace(v) == "5" {
		return 5
	}
	return 2
}

// printerConfig reads the printer.* settings into a print.Config. Callers
// that don't need to distinguish "genuinely off" from "settings read
// failed" (everything except the async print paths, ut-docs#1153) use this.
func printerConfig(ctx context.Context, d *common.Deps) print.Config {
	cfg, _ := printerConfigChecked(ctx, d)
	return cfg
}

// printerConfigChecked is printerConfig plus the first error hit while
// reading the underlying settings, if any. data.SettingsRepo.Get already
// distinguishes "key not set" (ok=false, err=nil) from a genuine read
// failure (err!=nil) — this surfaces that distinction instead of discarding
// it, so the async print paths can tell "off" from "couldn't tell" and
// avoid silently no-op'ing a real DB fault (ut-docs#1153).
func printerConfigChecked(ctx context.Context, d *common.Deps) (print.Config, error) {
	return resolvePrinterConfig(ctx, d, true)
}

// printerConfigForSettings is the config the Settings page renders: the
// stored policy (legacy derivation and plugin clamp applied) WITHOUT the
// ADR-0124 shadow override. Showing the forced "never" there would make the
// next save of any printer setting silently overwrite the shop's own choice
// (ut-docs#3169 review); the page explains the override instead.
func printerConfigForSettings(ctx context.Context, d *common.Deps) print.Config {
	cfg, _ := resolvePrinterConfig(ctx, d, false)
	return cfg
}

func resolvePrinterConfig(ctx context.Context, d *common.Deps, applyShadowGate bool) (print.Config, error) {
	var firstErr error
	get := func(key, def string) string {
		if firstErr != nil {
			// Already know the read is broken (review nit, ut-docs#1153):
			// don't fire 6 more doomed queries once the first one fails —
			// the caller only wants a definite error, not a fully-filled
			// (and here, meaningless) cfg.
			return def
		}
		v, ok, err := d.Settings.Get(ctx, key)
		if err != nil {
			firstErr = err
			return def
		}
		if ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}
	cfg := print.Config{
		Mode:           get(keyPrinterMode, "off"),
		Address:        get(keyPrinterAddress, ""),
		Device:         get(keyPrinterDevice, ""),
		Charset:        get(keyPrinterCharset, ""),
		ReceiptPolicy:  get(keyPrinterReceiptPolicy, ""),
		KitchenAddress: get(keyPrinterKitchen, ""),
		DrawerPin:      parseDrawerPin(get(keyPrinterDrawerPin, "2")),
		VoucherSlip:    get(keyPrinterVoucherSlip, "false") == "true",
	}
	// ADR-0089 Decision 1: an unset (or unrecognized) printer.receipt_policy
	// derives from the LEGACY printer.auto_print boolean, resolved on read
	// rather than by a migration — the same idiom as the charset default
	// below, and for the same lazy-argument reason: the legacy read only
	// fires when nothing usable is stored under the new key. "true"/unset →
	// always, anything else → never, which is exactly the old
	// `get(keyPrinterAuto, "true") == "true"` truth table, so an existing
	// shop's behaviour is bit-for-bit unchanged until it opts into "ask".
	if !isReceiptPolicy(cfg.ReceiptPolicy) {
		cfg.ReceiptPolicy = receiptPolicyNever
		if get(keyPrinterAuto, "true") == "true" {
			cfg.ReceiptPolicy = receiptPolicyAlways
		}
	}
	// ADR-0089 Decision 2: an installed country-tax plugin may narrow the
	// permitted set; a stored choice outside it is clamped here, at read
	// time, never left silently in effect. No answer = unrestricted. Skipped
	// once the settings read itself is known broken — the caller only wants
	// the definite error then, and the bus would have to hit the same DB.
	if firstErr == nil {
		if allowed, ok := receiptPolicyAskerFor(d.Db).AskReceiptPolicy(ctx); ok {
			cfg.ReceiptPolicy = clampReceiptPolicy(cfg.ReceiptPolicy, allowed)
		}
	}
	// ADR-0124 §3 (amends ADR-0089): in a market whose shipped data forbids
	// customer documents from a shadow till, the effective policy is
	// "never" — applied AFTER the plugin clamp, so no plugin answer (nor a
	// stored "always"/"ask") can re-enable printing or the ask prompt.
	// Suppression wins. Not gated on firstErr: the gate reads no printer
	// setting, and a forbidden market is decided with no I/O at all.
	if applyShadowGate && customerDocumentsSuppressed(ctx, d) {
		cfg.ReceiptPolicy = receiptPolicyNever
	}
	// AutoPrint stays the one bit printReceiptAsync gates on: only "always"
	// prints unprompted; "ask" and "never" both leave printing to the
	// receipt screen (the prompt, or the manual Print button).
	cfg.AutoPrint = cfg.ReceiptPolicy == receiptPolicyAlways
	// ut-docs#1728: an unset charset resolves from the store's own
	// currency/locale rather than the hardcoded "utf8" that used to sit in
	// the get() default above. That hardcoded value is what made
	// ut-docs#1243's CP858 support opt-in: the transcode worked, but no till
	// used it unless a human found the Characters dropdown, so real receipts
	// kept printing "âÎ¬2.50" for "€2.50".
	//
	// Resolved HERE rather than as get()'s default argument because Go
	// evaluates arguments eagerly: passing it inline would fire the two
	// store.* reads on every printerConfig call, including the overwhelming
	// majority where the operator HAS chosen a charset and the result is
	// discarded. An explicit choice still wins — this branch is only
	// reached when nothing is stored.
	if cfg.Charset == "" {
		cfg.Charset = print.DefaultCharset(get(keyStoreCurrency, ""), get(keyStoreLocale, ""))
	}
	return cfg, firstErr
}

// receiptDesign mirrors the receipt.* settings (docs: receipt-designer.md).
type receiptDesign struct {
	Header []string // up to 3 lines under the shop name
	Footer string
	// VoucherSlipText is the shop's own text printed at the foot of every gift
	// voucher slip, never on the receipt (ut-docs#6179): LF-joined, already
	// normalised; "" = none.
	VoucherSlipText string
	ShowSKU         bool
	ShowCustomer    bool // owner 2026-12-13: the attached customer (name, address when held) under the header, off by default
	ShowStaff       bool // ut-docs#7941: the staff member who did each line, off unless the shop ticks it
	ShowTax         bool // subtotal+tax rows; off = TOTAL only
	ShowBarcode     bool
	ShowLogo        bool   // uploaded logo as a GS v 0 raster above the name
	LogoAlign       string // "left", "center" (default) or "right" (ut-docs#7941)
	ShowVAT         bool   // print "VAT Number: ..." at the bottom when the shop has one (default on)
	VATNumber       string // the shop's VAT number (Invoices setting); not edited in the designer
	// ShowTrackingQR (ut-docs#908): a counter sale's receipt carries the
	// customer order-tracking QR — still only on a plan that offers order
	// tracking (receiptTrackingQROffered). Unset defaults to on, except for
	// a shop with the dine-in/takeaway prompt switched off.
	ShowTrackingQR bool
}

const (
	keyReceiptHeader1 = "receipt.header1"
	keyReceiptHeader2 = "receipt.header2"
	keyReceiptHeader3 = "receipt.header3"
	keyReceiptFooter  = "receipt.footer"
	// keyReceiptVoucherSlipText (ut-docs#6179): the shop's own text printed at the
	// foot of every gift voucher slip, never on the receipt. LF-separated lines,
	// normalised by normalizeVoucherSlipText on every write; unset/"" = none.
	keyReceiptVoucherSlipText = "receipt.voucher_slip_text"
	keyReceiptShowSKU         = "receipt.show_sku"
	keyReceiptShowStaff       = "receipt.show_staff"
	keyReceiptShowCustomer    = "receipt.show_customer"
	keyReceiptShowTax         = "receipt.show_tax"
	keyReceiptShowBarcode     = "receipt.show_barcode"
	keyReceiptShowLogo        = "receipt.show_logo"
	keyReceiptLogoAlign       = "receipt.logo_align"
	keyReceiptShowVAT         = "receipt.show_vat"
	// keyReceiptShowTrackingQR: "true" | "false" (ut-docs#908); unset →
	// receiptTrackingQRDefault.
	keyReceiptShowTrackingQR = "receipt.show_tracking_qr"
)

// receiptTrackingQRDefault is receipt.show_tracking_qr's value while the
// shop never chose one (ut-docs#908): on — a counter customer can follow the
// order — except for a shop with the dine-in/takeaway prompt switched off
// (httpx.OrderTypeOff: what the setup wizard gives retail and service shops,
// ut-docs#3632), which hands goods over at the till and has nothing to
// track.
func receiptTrackingQRDefault() bool { return !httpx.OrderTypeOff() }

// receiptLogoPath is where the designer stores the uploaded logo — the
// stable per-user data directory, NOT the release tree: a self-update
// replaces the release tree wholesale (see internal/pages/static_page.go's
// fallbackFS doc comment), which silently deleted a shop's uploaded logo
// when this was "web/public/assets/logo/receipt-logo.png". A function, not
// a const: paths.DataDir() resolves at runtime (paths.Init runs during
// config load, after this package's consts would already be evaluated).
func receiptLogoPath() string { return paths.Data("public", "assets", "logo", "receipt-logo.png") }

// receiptLogoRaster loads and encodes the uploaded logo when the design
// wants it; nil (no logo) on any failure — never block a receipt.
func receiptLogoRaster(rd receiptDesign) []byte {
	if !rd.ShowLogo {
		return nil
	}
	raw, err := os.ReadFile(receiptLogoPath())
	if err != nil {
		return nil
	}
	return print.RasterLogo(raw)
}

// receiptBrandRaster is the logo and shop name drawn side by side, for the
// "logo left, name right" and "logo right, name left" layouts; nil for the
// centred layout or when it cannot be drawn (then the stacked layout prints).
func receiptBrandRaster(rd receiptDesign, shopName string) []byte {
	if !rd.ShowLogo || rd.LogoAlign == "center" || rd.LogoAlign == "" || strings.TrimSpace(shopName) == "" {
		return nil
	}
	raw, err := os.ReadFile(receiptLogoPath())
	if err != nil {
		return nil
	}
	return print.RasterBrand(raw, shopName, rd.LogoAlign == "right")
}

// receiptDesignFromSettings loads the saved design with friendly defaults.
// Unlike printerConfig/kitchenPrintingEnabled (see printerConfigChecked), a
// genuine settings-read error here is deliberately left unsurfaced —
// reviewed, ut-docs#1533, residual gap left by #1153: this only feeds
// cosmetic receipt formatting (header/footer lines, SKU/tax/barcode/logo
// toggles), and buildReceiptDoc's callers unconditionally build and send
// the receipt regardless of whether this read succeeded. A failure here
// degrades the design silently; it never turns into a missed/failed
// receipt the way a printer-config or kitchen-routing failure would, so
// there is no failure-reporting obligation to satisfy.
func receiptDesignFromSettings(ctx context.Context, d *common.Deps) receiptDesign {
	get := func(key, def string) string {
		if v, ok, _ := d.Settings.Get(ctx, key); ok {
			return strings.TrimSpace(v)
		}
		return def
	}
	rd := receiptDesign{
		Footer: get(keyReceiptFooter, "Thank you!"),
		// ut-docs#6179: stored normalised; stray whitespace in an older or
		// hand-edited row is trimmed by get.
		VoucherSlipText: get(keyReceiptVoucherSlipText, ""),
		ShowSKU:         get(keyReceiptShowSKU, "false") == "true",
		ShowStaff:       get(keyReceiptShowStaff, "false") == "true",
		ShowCustomer:    get(keyReceiptShowCustomer, "false") == "true",
		ShowTax:         get(keyReceiptShowTax, "true") != "false",
		ShowBarcode:     get(keyReceiptShowBarcode, "true") != "false",
		ShowLogo:        get(keyReceiptShowLogo, "false") == "true",
		LogoAlign:       normaliseLogoAlign(get(keyReceiptLogoAlign, "center")),
		ShowVAT:         get(keyReceiptShowVAT, "true") != "false",
		VATNumber:       get(keyInvoiceSellerVATNo, ""),
	}
	switch get(keyReceiptShowTrackingQR, "") {
	case "true":
		rd.ShowTrackingQR = true
	case "false":
		rd.ShowTrackingQR = false
	default:
		rd.ShowTrackingQR = receiptTrackingQRDefault()
	}
	for _, k := range []string{keyReceiptHeader1, keyReceiptHeader2, keyReceiptHeader3} {
		if v := get(k, ""); v != "" {
			rd.Header = append(rd.Header, v)
		}
	}
	return rd
}

// receiptTaxRowsShown reports whether the receipt carries the lump
// Subtotal and Tax rows.
// The designer switch (receipt.show_tax) decides first. A shop whose own
// standard rate is 0 % does not print a zero tax row: where there is no
// tax, "Tax 0.00" and a Subtotal equal to the total are noise
// (ut-docs#8894). A sale that carries any tax always shows the rows.
func receiptTaxRowsShown(showTax bool, shopTaxRateBP int, saleTaxTotal int64) bool {
	if !showTax {
		return false
	}
	return shopTaxRateBP != 0 || saleTaxTotal != 0
}

// buildReceiptDoc assembles the printable receipt for a completed sale.
func buildReceiptDoc(ctx context.Context, d *common.Deps, receiptNo string) (print.Doc, error) {
	return buildReceiptDocIn(ctx, d, receiptNo, httpx.DefaultLocale())
}

// customerReceiptDoc is the receipt a self-order kiosk customer takes away
// (ut-docs#4705): in the language they picked at the kiosk (ut-docs#4200),
// or the shop's when customerLocale is "" or not an installed locale (it
// can arrive on a replica's held-order payload, so it is device input).
// A restricted-charset printer that cannot encode that language — a cp858
// printer and a Persian pick, say — prints the shop's language instead:
// the shop's own receipt beats a page of '?'. Reprints from the journal and
// every other print stay in the shop's language (buildReceiptDoc).
func customerReceiptDoc(ctx context.Context, d *common.Deps, receiptNo, customerLocale string) (print.Doc, error) {
	if customerLocale == httpx.DefaultLocale() || !httpx.InstalledLocale(customerLocale) {
		return buildReceiptDoc(ctx, d, receiptNo)
	}
	doc, err := buildReceiptDocIn(ctx, d, receiptNo, customerLocale)
	if err != nil || receiptDocEncodable(doc) {
		return doc, err
	}
	// Fall back only when the shop's own receipt does print: text that is
	// the same in every language (a store name, an item name) and does not
	// encode is no reason to drop the customer's language.
	shopDoc, err := buildReceiptDoc(ctx, d, receiptNo)
	if err != nil || !receiptDocEncodable(shopDoc) {
		return doc, nil
	}
	return shopDoc, nil
}

// receiptDocEncodable reports whether every text the receipt prints
// survives its printer's charset (print.Encodable) — the same test the
// kitchen ticket applies to its translated labels (kitchenTicketText).
func receiptDocEncodable(doc print.Doc) bool {
	texts := []string{doc.StoreName, doc.TrackingCaption, doc.VoucherHeading, doc.TestLine}
	texts = append(texts, doc.Header...)
	texts = append(texts, doc.Meta...)
	texts = append(texts, doc.Footer...)
	for _, l := range doc.Lines {
		texts = append(texts, l.Name, l.Qty, l.Amount, l.Sub)
	}
	for _, kv := range append(append([]print.KV(nil), doc.Totals...), doc.Payments...) {
		texts = append(texts, kv.Label, kv.Amount)
	}
	for _, v := range doc.Vouchers {
		// SlipDate is a translated label (ut-docs#6179). The shop's slip text is
		// left out on purpose: it is identical in both docs, so it cannot
		// decide the shop-language fallback.
		texts = append(texts, v.Label, v.Amount, v.Holder, v.Balance, v.BalanceLabel, v.BalanceAmount, v.Void, v.SlipDate)
	}
	for _, t := range texts {
		if !print.Encodable(t, doc.Charset) {
			return false
		}
	}
	return true
}

// receiptCustomerLines is the customer block a receipt shows for saleID, used
// by the paper and the on-screen receipt alike (ut-docs#8255): ("", nil) when
// the design hides it, no customer is attached, the customer was erased, or
// the lookup failed. Never logs the name or address.
func receiptCustomerLines(ctx context.Context, d *common.Deps, rd receiptDesign, saleID string) (string, []string) {
	if !rd.ShowCustomer || saleID == "" {
		return "", nil
	}
	name, lines, err := data.NewPOSRepo(d.Db).SaleCustomerReceiptLines(ctx, saleID)
	if err != nil || name == "" {
		return "", nil
	}
	return name, lines
}

// buildReceiptDocIn renders the receipt with every label, number and date
// in printLocale.
func buildReceiptDocIn(ctx context.Context, d *common.Deps, receiptNo, printLocale string) (print.Doc, error) {
	detail, ok, err := data.NewPOSRepo(d.Db).GetSaleDetail(ctx, receiptNo)
	if err != nil {
		return print.Doc{}, err
	}
	if !ok {
		return print.Doc{}, fmt.Errorf("receipt %s not found", receiptNo)
	}
	cfg := printerConfig(ctx, d)
	rd := receiptDesignFromSettings(ctx, d)
	// printLocale drives grouping/decimal-separator and date-order
	// convention (ut-docs#1130) — the shop's own configured locale, not a
	// per-request one, since a background/scheduled print has no request
	// to resolve from (httpx.DefaultLocale's own doc). Digit SHAPE stays
	// forced Latin regardless of printLocale: ESC/POS text mode can't
	// render non-Latin numeral glyphs, RTL needs bitmap mode (spec) — so
	// money/date below use the *Latin variants, not FormatMoney/FormatDate,
	// even though those would also accept printLocale.
	// ut-docs#4199: every label is printLocale's too (the printed invoice's
	// convention). The receipt.paper.* keys are printf formats so a
	// language can put the value first; their en values are the literals
	// this function used to print, so an en receipt is unchanged.
	// printLocale is the shop's except on a kiosk customer's own receipt
	// (customerReceiptDoc, ut-docs#4705).
	// ut-docs#5410: the shop's currency display mode, with the ISO code
	// where the printer's charset cannot print the symbol.
	money := func(minor int64) string { return httpx.FormatMoneyPrint(minor, printLocale, cfg.Charset) }
	T := func(key string) string { return httpx.T(printLocale, key) }
	Tf := func(key string, args ...any) string { return fmt.Sprintf(T(key), args...) }
	// ut-docs#1632: FormatDateTimeLatin is FormatDateLatin plus the same
	// "15:04" clock this used to hand-concatenate — same output, one call.
	receiptDate := detail.CreatedAt
	if t, err := time.Parse(time.RFC3339, detail.CreatedAt); err == nil {
		receiptDate = httpx.FormatDateTimeLatin(t.Local(), printLocale)
	}

	shopName := shopNameOrEmpty(ctx, d)
	logoRaster, brandRaster := receiptLogoRaster(rd), receiptBrandRaster(rd, shopName)
	if brandRaster != nil {
		logoRaster = nil
	}
	doc := print.Doc{
		StoreName: shopName,
		Logo:      logoRaster,
		Brand:     brandRaster,
		Header:    rd.Header,
		Meta: []string{
			Tf("receipt.paper.receipt_no", detail.ReceiptNo),
			receiptDate,
		},
		Charset:   cfg.Charset,
		DrawerPin: cfg.DrawerPin,
	}
	// ADR-0204 (ut-docs#8080): a test shop's receipt says so, top and bottom.
	doc.TestLine = testLineFor(ctx, d, detail.TestMode, printLocale)
	// ut-docs#1817 / ut-docs#6663: the short order number is an ADDITIONAL
	// identity, never a replacement for "Receipt " above (receipt_no stays
	// the printed legal identity and the scan-to-refund barcode target).
	// Always printed when the sale has one, big, under the store header, a
	// reprint included; a legacy sale with no display_no prints none.
	if detail.DisplayNo != "" {
		doc.OrderNo = detail.DisplayNo
		// The already-translated "Order %s" with the number left out: a short
		// label for the line above the big number (42 columns, so no long
		// translated phrase), translated in every installed language.
		doc.OrderLabel = strings.TrimSpace(Tf("receipt.paper.order_no", ""))
	}
	if rd.ShowBarcode {
		// Scan-to-refund (G28): the receipt number as a barcode.
		doc.Barcode = detail.ReceiptNo
	}
	if detail.SaleType == "return" {
		meta := []string{T("receipt.paper.refund")}
		if orig, ok, _ := data.NewPOSRepo(d.Db).OriginalReceiptFor(ctx, detail.ID); ok {
			meta = append(meta, Tf("receipt.paper.for_receipt", orig))
		}
		doc.Meta = append(meta, doc.Meta...)
	}
	// ut-docs#3337: a VAT-registered seller (invoice.seller_vat_no set)
	// prints its VAT number — and its address, unless the receipt header
	// already carries it — so the till receipt holds the seller identity a
	// VAT invoice needs. No VAT number configured = no change at all.
	seller, _ := sellerConfig(ctx, d)
	vatRegistered := seller.VATNo != ""
	// Where sales are signed the receipt always names the seller, its address
	// and the VAT rates, with or without a VAT number (KassenSichV section 6
	// numbers 1 and 5).
	sellerAndRates := vatRegistered || fiscal.SupportsSigningProviderChoice(d.CurrentState().Country)
	if sellerAndRates {
		if fiscal.SupportsSigningProviderChoice(d.CurrentState().Country) && seller.Name != "" && !strings.EqualFold(seller.Name, strings.TrimSpace(doc.StoreName)) && !headerHasLine(rd.Header, seller.Name) {
			doc.Meta = append(doc.Meta, seller.Name)
		}
		if seller.Address != "" && !headerHasLine(rd.Header, seller.Address) {
			doc.Meta = append(doc.Meta, seller.Address)
		}
		// ut-docs#3337 review (S1): a shop that already typed its VAT number
		// into a header line (the only way to print it before this card)
		// must not get it twice — headerContains is a substring match (the
		// header line is free text, e.g. "VAT No: GB123456789" or
		// "VAT GB123456789", never byte-identical to this Meta line the way
		// the address check above can be).
		if vatRegistered && !headerContains(rd.Header, seller.VATNo) {
			doc.Meta = append(doc.Meta, Tf("receipt.paper.vat_no", seller.VATNo))
		}
	}
	// Owner 2026-12-13: the customer block, only when the design shows it
	// and a customer is attached. The whole receipt is already refused where
	// customer documents are suppressed (applyShadowGate, ADR-0124), so the
	// block never prints in a shadow pilot. Nothing here is logged.
	if name, lines := receiptCustomerLines(ctx, d, rd, detail.ID); name != "" {
		doc.Meta = append(doc.Meta, name)
		doc.Meta = append(doc.Meta, lines...)
	}
	// ADR-0073 Decision 7: a MIXED sale marks each line's mode; a uniform
	// sale prints exactly as before.
	mixed := detail.OrderType == pos.OrderTypeMixed
	if mixed {
		doc.Meta = append(doc.Meta, T("receipt.paper.mixed"))
	}
	// Owner 2026-12-16 (one receipt): the dining table the screen receipt
	// showed is on the paper too (ut-docs#820).
	if tl := strings.TrimSpace(detail.TableLabel); tl != "" {
		doc.Meta = append(doc.Meta, T("basket.table.label")+": "+tl)
	}
	for _, l := range detail.Lines {
		qty := httpx.FormatQtyLatin(l.Qty, printLocale)
		name := l.Name
		if rd.ShowSKU && l.SKU != "" {
			name += " [" + l.SKU + "]"
		}
		if rd.ShowStaff && l.StaffName != "" {
			name += " (" + l.StaffName + ")"
		}
		if mixed {
			if l.OrderType == pos.OrderTypeTakeaway {
				name += " " + T("receipt.paper.line_takeaway")
			} else {
				name += " " + T("receipt.paper.line_dine_in")
			}
		}
		// Owner 2026-12-16: the chosen options (ADR-0020) and a line discount
		// under the line, so the customer sees why the amount is what it is.
		var sub []string
		if len(l.Modifiers) > 0 {
			sub = append(sub, strings.Join(l.Modifiers, ", "))
		}
		if l.LineDiscount > 0 {
			sub = append(sub, T("basket.discount")+" -"+money(l.LineDiscount))
		}
		doc.Lines = append(doc.Lines, print.Line{Name: name, Qty: qty, Amount: money(l.LineTotal), Sub: strings.Join(sub, "; ")})
	}
	taxRows := receiptTaxRowsShown(rd.ShowTax, d.CurrentState().TaxRateBP, detail.TaxTotal)
	if taxRows {
		doc.Totals = []print.KV{{Label: T("basket.subtotal"), Amount: money(detail.Subtotal)}}
	}
	if detail.DiscountTotal != 0 {
		doc.Totals = append(doc.Totals, print.KV{Label: T("basket.discount"), Amount: "-" + money(detail.DiscountTotal)})
	}
	if taxRows {
		doc.Totals = append(doc.Totals, print.KV{Label: T("basket.tax"), Amount: money(detail.TaxTotal)})
	}
	if detail.ServiceCharge != 0 {
		doc.Totals = append(doc.Totals, print.KV{Label: T("journal.detail.service_charge"), Amount: money(detail.ServiceCharge)})
	}
	// ut-docs#5739: multi-purpose vouchers issued by this sale are in TOTAL
	// but deliberately in neither Subtotal nor Tax (a liability, not revenue),
	// so without this row the rows above do not add up to TOTAL. Same row the
	// journal detail page shows (ut-docs#4256). Only the designer switch
	// hides it: a 0 % shop drops the empty tax rows but still needs this one
	// to explain the total (ut-docs#8894).
	if rd.ShowTax && detail.VoucherIssueTotal != 0 {
		doc.Totals = append(doc.Totals, print.KV{Label: T("receipt.vouchers.issued"), Amount: money(detail.VoucherIssueTotal)})
	}
	doc.Totals = append(doc.Totals, print.KV{Label: T("receipt.paper.total"), Amount: money(detail.Total), Strong: true})
	// ut-docs#3337: the per-rate breakdown (gross charged at each VAT rate)
	// a VAT-registered seller's receipt needs. Deliberately NOT gated by
	// rd.ShowTax — that toggle keeps hiding only the lump Subtotal/Tax rows
	// above. Same vatBreakdown the issued invoice uses, so the two agree.
	if sellerAndRates {
		for _, b := range vatBreakdown(detail) {
			doc.Totals = append(doc.Totals, print.KV{
				Label:  T("receipt.total_incl_vat") + " " + httpx.FormatPercentBP(int64(b.RateBP), printLocale),
				Amount: money(b.Gross),
			})
		}
	}
	// A payment plugin's method prints its own name (e.g. "Card (Acme)"), as on
	// the screen receipt (withMethodNames), never its raw id.
	methodNames := receiptMethodNames(ctx, data.NewPOSRepo(d.Db))
	for _, p := range detail.Payments {
		label := receiptMethodLabel(printLocale, p.Method)
		if _, builtin := httpx.PaymentMethodKey(p.Method); !builtin {
			if n := strings.TrimSpace(methodNames[p.Method]); n != "" && n != p.Method {
				label = T(n)
			}
		}
		doc.Payments = append(doc.Payments, print.KV{Label: label, Amount: money(p.Amount)})
		// The card's last digits and auth code (ut-docs#543), as the screen
		// receipt showed them; never the full number (the PSP never sends it).
		if p.MaskedPAN != "" {
			ref := "  " + p.MaskedPAN
			if p.AuthCode != "" {
				ref += " " + T("receipt.auth_code") + " " + p.AuthCode
			}
			doc.Payments = append(doc.Payments, print.KV{Label: ref})
		}
		if p.ChangeGiven > 0 {
			doc.Payments = append(doc.Payments, print.KV{Label: T("receipt.change"), Amount: money(p.ChangeGiven)})
		}
		if p.TipAmount > 0 {
			doc.Payments = append(doc.Payments, print.KV{Label: T("receipt.tip"), Amount: money(p.TipAmount)})
		}
		// The payment plugin's own slip text, under the tender lines (stored
		// already sanitised and capped; an empty one adds nothing).
		if p.ReceiptText != "" {
			doc.PaymentSlip = append(doc.PaymentSlip, strings.Split(p.ReceiptText, "\n")...)
		}
		if p.Method == "cash" {
			doc.KickDrawer = true
		}
	}
	// ADR-0048: mark the printed receipt if this sale was taken during an
	// active TSE-override window. Derived from the sale's own audit row
	// (written by completeTender at tender time), not from current fiscal
	// settings — printing (and especially a reprint) can happen well after
	// the override window that was active when the sale completed, so
	// re-reading current settings here would give a stale or wrong answer.
	notSigned := false
	if hasOverride, auditErr := data.NewPOSRepo(d.Db).HasAuditEntry(ctx, "sale", detail.ID, "unsigned_override"); auditErr == nil && hasOverride {
		doc.Meta = append(doc.Meta, T("receipt.fiscal.unsigned_override"))
		notSigned = true // the override line is this sale's one notice
	}
	// ADR-0044 proceed-and-declare (ut-docs#675): same audit-row derivation
	// as the override line above — the sale's own unsigned_fiscal_signing /
	// unsigned_fiscal_cannot_sign marker, written by completeTender at
	// tender time, decides the notice; a reprint long after the fact still
	// shows what happened to THIS sale. Suppressed only for a HISTORICAL
	// fiscal_signing_resolved row a pre-1.4.0 build's background retry
	// wrote — no current code writes that row (ADR-0056, ut-docs#839); the
	// gap is permanent, so the notice states it as a fact, never a promise
	// of later signing. The two notices are worded differently on purpose
	// (ut-docs#835): a genuine outage vs. a signer's deterministic "cannot
	// sign this one" must never look like the same thing.
	gapKind := saleFiscalSigningGapKind(ctx, data.NewPOSRepo(d.Db), detail.ID)
	switch gapKind {
	case fiscalSignGapActionSigning:
		// Outage kind: only the ADR-0241 not-signed notice below prints
		// (legal review N7: one notice, no promise about the future).
	case fiscalSignGapActionCannotSign:
		doc.Meta = append(doc.Meta, T("receipt.fiscal.unsigned_cannot_sign"))
	}
	// ADR-0241 Decision 4.2: ONE notice per unsigned sale. Override and
	// cannot-sign sales already printed their own line above; the generic
	// not-signed line is the outage kind's notice only.
	if !notSigned && gapKind == fiscalSignGapActionSigning {
		doc.Meta = append(doc.Meta, T("receipt.fiscal.not_signed_notice"))
	}
	// ut-docs#585: the sale's recorded §6 KassenSichV TSE evidence, when any
	// — same per-sale derivation as the two notices above (the sale's own
	// fiscal_tse_signatures row, written at tender time) as plain-text
	// lines. The scannable QR is no longer derived from these fields
	// (ut-docs#2880 removed core's provisional payload): it comes from the
	// signer's own stored receipt.qr_payload — see the fiscal receipt block
	// below. Fields the signer didn't return are skipped — never
	// placeholders — and a read error degrades to no lines, same
	// conservative policy as the audit-derived notices.
	// Fiscal DEVICE receipt (Turkey's YN ÖKC, fiscal_device_hook.go): the
	// device printed the legal receipt; this thermal copy carries its
	// receipt number, serial and Z counter so the two can be matched. Same
	// per-sale derivation and skip-what-is-absent policy as the TSE block
	// below.
	if dev, ok, devErr := data.NewPOSRepo(d.Db).GetFiscalDeviceReceipt(ctx, detail.ID); devErr == nil && ok {
		doc.Meta = append(doc.Meta, Tf("receipt.paper.device.receipt_no", dev.ReceiptNo))
		if dev.Serial != "" {
			doc.Meta = append(doc.Meta, Tf("receipt.paper.device.serial", dev.Serial))
		}
		if dev.ZNo != 0 {
			doc.Meta = append(doc.Meta, Tf("receipt.paper.device.z_no", strconv.FormatInt(dev.ZNo, 10)))
		}
		if dev.IssuedAt != "" {
			doc.Meta = append(doc.Meta, Tf("receipt.paper.device.issued_at", dev.IssuedAt))
		}
	}
	if sig, ok, sigErr := data.NewPOSRepo(d.Db).GetFiscalTSESignature(ctx, detail.ID); sigErr == nil && ok {
		if isSimulatorSerial(sig.SerialNumber) {
			doc.Meta = append(doc.Meta, T("receipt.paper.tse.simulator"))
		}
		if sig.SerialNumber != "" {
			doc.Meta = append(doc.Meta, Tf("receipt.paper.tse.serial", sig.SerialNumber))
		}
		if sig.TransactionNumber != 0 {
			doc.Meta = append(doc.Meta, Tf("receipt.paper.tse.transaction_no", strconv.FormatInt(sig.TransactionNumber, 10)))
		}
		if sig.SignatureCounter != 0 {
			doc.Meta = append(doc.Meta, Tf("receipt.paper.tse.signature_counter", strconv.FormatInt(sig.SignatureCounter, 10)))
		}
		if sig.StartTime != "" {
			doc.Meta = append(doc.Meta, Tf("receipt.paper.tse.start", sig.StartTime))
		}
		if sig.LogTime != "" {
			doc.Meta = append(doc.Meta, Tf("receipt.paper.tse.end", sig.LogTime))
		}
		if sig.SignatureAlgorithm != "" {
			doc.Meta = append(doc.Meta, Tf("receipt.paper.tse.algorithm", sig.SignatureAlgorithm))
		}
		if sig.Signature != "" {
			doc.Meta = append(doc.Meta, Tf("receipt.paper.tse.signature", sig.Signature))
		}
	}
	// ut-docs#2880 (contract fiscal-sign-ask.md 1.10.0): the signer's own
	// receipt object, stored at tender time — its lines under the fiscal
	// block, and the scannable QR (ut-docs#1245's GS v 0 raster) encoding
	// the STORED qr_payload verbatim, so a reprint prints exactly what the
	// signer returned and never re-derives it. No row = no QR. 240px source
	// gives RasterLogo enough modules to stay crisp after 1-bit
	// thresholding; an encode/raster failure or read error degrades
	// silently to no QR — a receipt without a QR beats no receipt.
	// Receipt-template plugins' legal text (the plugin version active when
	// the sale completed), on the paper as it was on the screen receipt.
	if completedAt, _, caErr := data.NewPOSRepo(d.Db).SaleCompletedAt(ctx, detail.ID); caErr == nil {
		if blocks, lbErr := loadReceiptLegalBlocks(ctx, d.Db, completedAt); lbErr == nil {
			for _, lb := range blocks {
				doc.Meta = append(doc.Meta, Tf("receipt.legal.plugin_label", lb.PluginName, lb.PluginVersion))
				doc.Meta = append(doc.Meta, lb.Lines...)
			}
		}
	}
	if ev, ok, evErr := data.NewPOSRepo(d.Db).GetFiscalReceiptEvidence(ctx, detail.ID); evErr == nil && ok {
		doc.Meta = append(doc.Meta, ev.Lines...)
		if ev.QRPayload != "" {
			if png, qrErr := qrcode.Encode(ev.QRPayload, qrcode.Medium, 240); qrErr == nil {
				doc.TSEQR = print.RasterLogo(png)
			}
		}
	}
	// ut-docs#4224: every gift voucher this sale issued, rebuilt from the
	// vouchers table so a reprint shows the same block — value, holder and
	// the code as a CODE128 symbol, so scanning the receipt redeems it. A
	// voided voucher prints marked, never as a scannable symbol. A read
	// error degrades to no block: a receipt without it beats no receipt.
	if vs, vErr := data.NewPOSRepo(d.Db).VouchersIssuedInSale(ctx, detail.ID); vErr == nil && len(vs) > 0 {
		doc.VoucherHeading = T("receipt.vouchers.issued")
		for _, v := range vs {
			vb := issuedVoucherBlock(v, printLocale, cfg.Charset)
			// ut-docs#6179: the slip's own date, from the stored row, so a
			// reprint prints the original (never today's) date.
			vb.SlipDate = slipDateLine(printLocale, "receipt.vouchers.issued_on", v.CreatedAt)
			doc.Vouchers = append(doc.Vouchers, vb)
		}
	}
	// ut-docs#4252: every voucher this sale TOPPED UP, labelled as a top-up
	// with the value added and the balance right after (summed from the
	// ledger, so a reprint prints what the first print did). A top-up whose
	// sale was voided prints marked, never as a scannable symbol. Same
	// degrade-to-no-block rule on a read error.
	if tops, tErr := data.NewPOSRepo(d.Db).VoucherTopUpsInSale(ctx, detail.ID); tErr == nil && len(tops) > 0 {
		doc.VoucherHeading = T("receipt.vouchers.issued")
		for _, t := range tops {
			vb := print.VoucherBlock{
				Label:   T("receipt.vouchers.top_up"),
				Amount:  "+" + money(t.AmountMinor),
				Balance: Tf("receipt.vouchers.new_balance", money(t.BalanceAfterMinor)),
				Code:    t.VoucherID,
				// ut-docs#5793: a top-up gets its own slip too, unless the
				// voucher is void now.
				Slip: !t.VoucherVoid,
				// ut-docs#6179: this top-up's own date, not the voucher's issue date.
				SlipDate: slipDateLine(printLocale, "receipt.vouchers.topped_up_on", t.CreatedAt),
			}
			if t.HolderLabel != "" {
				vb.Holder = Tf("basket.gift_voucher.for", t.HolderLabel)
			}
			// A top-up taken back says so; otherwise a voucher void since
			// (its top-up not reversed) prints the issued block's void
			// notice, so the code is never a scannable symbol for a void
			// voucher (ut-docs#5794).
			switch {
			case t.Reversed:
				vb.Void = T("receipt.vouchers.top_up_void")
			case t.VoucherVoid:
				vb.Void = T("receipt.vouchers.void")
			}
			doc.Vouchers = append(doc.Vouchers, vb)
		}
	}
	// ut-docs#908: the customer order-tracking QR on a counter sale's
	// receipt — display-only and best-effort (receiptTrackingPrint never
	// fails the receipt; a reprint reuses the sale's one token).
	if receiptTrackingQROffered(ctx, d, detail.SaleType, detail.Status, rd) {
		doc.TrackingQR, doc.TrackingCaption, doc.TrackingURL = receiptTrackingPrint(ctx, d, detail.ReceiptNo, printLocale, cfg.Charset)
	}
	if rd.Footer != "" {
		doc.Footer = []string{rd.Footer}
	}
	// ut-docs#7941: the designer's "VAT Number" footer line, unless the
	// number is already printed above (the ut-docs#3337 "VAT No" Meta line
	// or the shop's own header text): a VAT-registered shop gets it once.
	if v := receiptVATLine(rd, printLocale); v != "" &&
		!headerContains(rd.Header, rd.VATNumber) && !headerContains(doc.Meta, rd.VATNumber) {
		doc.Footer = append(doc.Footer, v) // last line at the bottom
	}
	doc.VoucherSlipText = voucherSlipLines(rd.VoucherSlipText) // ut-docs#6179: slips only
	return doc, nil
}

// issuedVoucherBlock is the printed block of one issued gift voucher — the
// receipt's (ut-docs#4224) and the slip's (ut-docs#4247/#5740).
func issuedVoucherBlock(v data.Voucher, locale, charset string) print.VoucherBlock {
	vb := print.VoucherBlock{
		Label:  httpx.T(locale, "catalog.item_type.gift_voucher"),
		Amount: httpx.FormatMoneyPrint(v.OriginalAmountMinor, locale, charset),
		Code:   v.ID,
		Slip:   true,
	}
	if v.HolderLabel != "" {
		vb.Holder = fmt.Sprintf(httpx.T(locale, "basket.gift_voucher.for"), v.HolderLabel)
	}
	if v.Status == "void" {
		vb.Void = httpx.T(locale, "receipt.vouchers.void")
	}
	return vb
}

// receiptMethodLabel names a payment on the printed receipt (ut-docs#4199).
// The built-in method ids carry their tender.* key (en "Cash"/"Card"/
// "Voucher", what the title-cased id printed before), as does the legacy
// "gift" row (ut-docs#4626); any other id — a plugin tender — keeps its
// title-cased id.
func receiptMethodLabel(locale, method string) string {
	if key, ok := httpx.PaymentMethodKey(method); ok {
		return httpx.T(locale, key)
	}
	return titleFirst(method)
}

// Test seams for the "printer hung until the deadline" regression
// (TestAsyncPrintFailureIsRecordedWhenPrintCtxExpired). Production always runs
// the real functions with the real 15s budget; a test shortens the budget and
// substitutes a print that blocks until the budget runs out, which is the one
// sequence that used to lose the failure silently. Vars, not consts/direct
// calls, purely for that — nothing outside _test.go ever reassigns them.
var (
	printAsyncTimeout = 15 * time.Second
	printReceiptFn    = printReceiptNoSlips
	printKitchenFn    = printKitchenFiltered
)

// printReceiptNoSlips is the auto-print path's view of printReceiptIn: only
// the reprint handler audits the slip count (ut-docs#5783).
func printReceiptNoSlips(ctx context.Context, d *common.Deps, receiptNo, customerLocale string) error {
	_, err := printReceiptIn(ctx, d, receiptNo, customerLocale)
	return err
}

// recordPrintFailureCtx returns the short-lived context used to WRITE a print
// failure down (audit row + the /orders warning flag, ut-docs#517a).
//
// It deliberately does not inherit the print attempt's own context. A printer
// that is out of paper, unplugged mid-write or hung does not fail fast: both
// transports block until the print context's deadline (deviceTransport selects
// on ctx.Done(); networkTransport hands the deadline to SetWriteDeadline), so
// by the time printReceiptIn/printKitchen returns that error, its context is
// already expired — and every write made with it would be dropped by
// database/sql before touching the DB. Reusing it would silently lose exactly
// the failures this feature exists to surface.
func recordPrintFailureCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

// printReceiptAsync prints a completed sale without ever blocking checkout:
// fired as a goroutine after tender, failures are logged + audited and
// flagged on the sale (ut-docs#517a) so /orders can surface them.
// Tracked on d.AsyncWork (ut-docs#425) so a caller tearing down shared state
// (a test closing Db, graceful shutdown) can wait for it to actually finish
// instead of racing it — see AsyncWork's doc comment on common.Deps.
// customerLocale is a self-order customer's language pick for their receipt
// (customerReceiptDoc); "" prints in the shop's language.
func printReceiptAsync(d *common.Deps, receiptNo, actorID, customerLocale string) {
	d.AsyncWork.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.printReceiptAsync")
		defer d.AsyncWork.Done()
		ctx, cancel := context.WithTimeout(context.Background(), printAsyncTimeout)
		defer cancel()
		posRepo := data.NewPOSRepo(d.Db)
		// ADR-0124: in a forbidden market this receipt could never print, so
		// nothing below (including a settings-read failure) is a print
		// failure. Decided before the settings read; a forbidden market
		// needs no I/O to know.
		if customerDocumentsSuppressed(ctx, d) {
			// No drawer pulse either (ADR-0279): a shadow till runs next to
			// the shop's certified system, which takes the cash.
			return
		}
		cfg, cfgErr := printerConfigChecked(ctx, d)
		if cfgErr != nil {
			// The settings read itself failed (SQLite busy, disk error, ...)
			// — this is NOT "printing off" and must not be treated as one
			// (ut-docs#1153): a paid order's receipt would silently vanish
			// with no audit row and no /orders warning.
			wctx, wcancel := recordPrintFailureCtx()
			defer wcancel()
			_ = posRepo.InsertAudit(wctx, nil, actorID, "sale", receiptNo, "print_failed",
				map[string]any{"error": "printer settings read failed: " + cfgErr.Error()}, time.Now().UTC().Format(time.RFC3339), "")
			_ = posRepo.SetReceiptPrintFailed(wctx, receiptNo, time.Now().UTC().Format(time.RFC3339))
			return
		}
		if cfg.Enabled() && !cfg.AutoPrint {
			// Owner 2026-12-22 (ADR-0279): no receipt prints now, so a cash
			// sale under "never" or a cash refund gets the drawer pulse
			// alone; a sale under "ask" waits for the cashier's answer.
			openSaleDrawerAfterTender(ctx, d, receiptNo, actorID)
		}
		if !cfg.Enabled() || !cfg.AutoPrint {
			// No attempt (printing off/manual) — must neither overwrite a
			// real prior failure nor falsely clear one.
			return
		}
		if err := printReceiptFn(ctx, d, receiptNo, customerLocale); err != nil {
			if errors.Is(err, errCustomerDocumentsSuppressed) {
				// A withheld document (ADR-0124) is not a broken printer:
				// no audit failure, no /orders warning.
				return
			}
			wctx, wcancel := recordPrintFailureCtx()
			defer wcancel()
			_ = posRepo.InsertAudit(wctx, nil, actorID, "sale", receiptNo, "print_failed",
				map[string]any{"error": err.Error()}, time.Now().UTC().Format(time.RFC3339), "")
			_ = posRepo.SetReceiptPrintFailed(wctx, receiptNo, time.Now().UTC().Format(time.RFC3339))
			return
		}
		// Success clears any stale flag from an earlier failed attempt.
		_ = posRepo.SetReceiptPrintFailed(ctx, receiptNo, "")
	}()
}

// printReceiptIn prints a receipt; customerLocale is a kiosk customer's own
// language for their receipt (customerReceiptDoc), "" the shop's language.
// slips is the number of gift voucher slips (ut-docs#4247) in the print job:
// 0 when the setting is off, the sale issued or topped up none, or the job was refused or
// never built (no printer, doc error). A job that was built but failed
// (transport or send error) still reports its slips, as they were attempted —
// the reprint audit row records the count (ut-docs#5783).
func printReceiptIn(ctx context.Context, d *common.Deps, receiptNo, customerLocale string) (slips int, err error) {
	return printReceiptWith(ctx, d, receiptNo, customerLocale, receiptPrintOpts{})
}

// receiptPrintOpts narrows a receipt print (ut-docs#5838).
type receiptPrintOpts struct {
	// skipSlips leaves the gift voucher slips out of the job even when the
	// slip setting is on: the journal's "Print without voucher slips".
	skipSlips bool
}

// printReceiptWith is printReceiptIn with options; see there for the
// meaning of customerLocale and slips.
func printReceiptWith(ctx context.Context, d *common.Deps, receiptNo, customerLocale string, o receiptPrintOpts) (slips int, err error) {
	// ADR-0124 §3: the shared choke point every receipt print path reaches
	// (tender and refund auto-print, manual print, reprint) refuses here as
	// well, so a handler that misses the gate still cannot print.
	if customerDocumentsSuppressed(ctx, d) {
		return 0, errCustomerDocumentsSuppressed
	}
	cfg := printerConfig(ctx, d)
	if !cfg.Enabled() {
		return 0, fmt.Errorf("no printer configured")
	}
	doc, err := customerReceiptDoc(ctx, d, receiptNo, customerLocale)
	if err != nil {
		return 0, err
	}
	// PrintDocWithSlips renders ESC/POS for a thermal printer or plain text
	// via lp for a regular (system) printer, per the configured type. The
	// voucher slips (ut-docs#4247) ride in the same job as the receipt.
	var vs []print.VoucherSlip
	if cfg.VoucherSlip && !o.skipSlips {
		vs = voucherSlips(doc)
	}
	return len(vs), print.PrintDocWithSlips(ctx, cfg, doc, vs)
}

// voucherSlips derives the stand-alone slips (ut-docs#4247) from the receipt
// doc itself, so they share its locale, charset and logo: one per voucher the
// sale issued or topped up; none for a voided voucher, a top-up
// taken back, or a top-up of a voucher void since (ut-docs#5793).
func voucherSlips(doc print.Doc) []print.VoucherSlip {
	var out []print.VoucherSlip
	for _, v := range doc.Vouchers {
		if !v.Slip || v.Void != "" {
			continue
		}
		out = append(out, print.VoucherSlip{
			StoreName: doc.StoreName, Header: doc.Header,
			Logo: doc.Logo, Charset: doc.Charset, Voucher: v,
			Date: v.SlipDate, Text: doc.VoucherSlipText, // ut-docs#6179
		})
	}
	return out
}

// slipBearingVouchers counts the slips a receipt print would add for a sale's
// issued vouchers and top-ups (ut-docs#5838). It must mirror the Slip/Void
// rules of customerReceiptDoc and voucherSlips (#4247, #5793, #5794); a test
// pins the parity.
func slipBearingVouchers(issued []data.Voucher, tops []data.VoucherTopUp) int {
	n := 0
	for _, v := range issued {
		if v.Status != "void" {
			n++
		}
	}
	for _, t := range tops {
		if !t.Reversed && !t.VoucherVoid {
			n++
		}
	}
	return n
}

// clampCopies bounds a requested label copy count to [1, 50] — never zero
// (a blank/unparseable form field must still print something) and never
// unbounded (a typo like "999" must not queue an absurd print job).
func clampCopies(n int) int {
	if n < 1 {
		return 1
	}
	if n > 50 {
		return 50
	}
	return n
}

// registerPrintAPI mounts printer settings, test print and reprint.
func registerPrintAPI(mux *http.ServeMux, d *common.Deps) {
	registerSaleDrawerAPI(mux, d) // owner 2026-12-22: "No receipt" opens the drawer
	posRepo := data.NewPOSRepo(d.Db)

	// Printer settings (manager): mode/address/device/charset/receipt policy.
	// ut-docs#866: checkOrElevate/InsertAuditElevated (#557/#796) — same
	// mechanism as settings_page.go's own sites. ParseForm moved ahead of
	// the gate solely so override_pin is readable (ut-docs#796 convention).
	mux.HandleFunc("POST /api/settings/printer", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mode := strings.TrimSpace(r.Form.Get("mode"))
		if mode != "off" && mode != "network" && mode != "device" && mode != "system" {
			http.Error(w, "mode must be off, network, device or system", http.StatusBadRequest)
			return
		}
		charset := strings.TrimSpace(r.Form.Get("charset"))
		switch charset {
		case "ascii", "cp858", "win1250", "win1257", "win1253", "win1254": // explicit allow-list (ut-docs#1243, extended ut-docs#1733, #1775)
		default:
			charset = "utf8"
		}
		address := strings.TrimSpace(r.Form.Get("address"))
		device := strings.TrimSpace(r.Form.Get("device"))
		kitchenAddr := strings.TrimSpace(r.Form.Get("kitchenAddr"))
		// receiptPolicy (ADR-0089): always | ask | never. Unknown/empty
		// falls back to "always" — the value that never skips a receipt —
		// same "unknown → safe default" shape as charset above. Replaces
		// the old autoPrint checkbox; the legacy key is no longer written
		// (it stays readable for shops that never revisit this form).
		receiptPolicy := strings.ToLower(strings.TrimSpace(r.Form.Get("receiptPolicy")))
		switch receiptPolicy {
		case receiptPolicyAsk, receiptPolicyNever:
		default:
			receiptPolicy = receiptPolicyAlways
		}
		// ADR-0089 Decision 2: a choice the installed country plugin forbids
		// is rejected here, not stored-then-clamped — the merchant should
		// see the refusal, not a silently different effective setting.
		if allowed, ok := receiptPolicyAskerFor(d.Db).AskReceiptPolicy(r.Context()); !receiptPolicyPermitted(receiptPolicy, allowed, ok) {
			http.Error(w, "receiptPolicy is not permitted by the installed country plugin (allowed: "+strings.Join(allowed, ", ")+")", http.StatusBadRequest)
			return
		}
		// drawerPin: empty (a client that predates this field) silently
		// keeps today's behaviour rather than rejecting the whole form;
		// anything present must be one of the two real values.
		drawerPin := strings.TrimSpace(r.Form.Get("drawerPin"))
		if drawerPin == "" {
			drawerPin = "2"
		}
		if drawerPin != "2" && drawerPin != "5" {
			http.Error(w, "drawerPin must be 2 or 5", http.StatusBadRequest)
			return
		}
		// voucherSlip (ut-docs#4247): a checkbox, value "true". Absent
		// (unticked, or an older client) or any other value = off, never an
		// error.
		voucherSlip := "false"
		if strings.TrimSpace(r.Form.Get("voucherSlip")) == "true" {
			voucherSlip = "true"
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			locale := httpx.ResolveLocale(w, r)
			renderElevationPrompt(w, r, "/api/settings/printer", "#printer-settings-msg",
				httpx.T(locale, "elevation.summary.printer_settings"),
				[]elevationHiddenField{
					{Name: "mode", Value: mode},
					{Name: "charset", Value: charset},
					{Name: "address", Value: address},
					{Name: "device", Value: device},
					{Name: "kitchenAddr", Value: kitchenAddr},
					{Name: "receiptPolicy", Value: receiptPolicy},
					{Name: "drawerPin", Value: drawerPin},
					{Name: "voucherSlip", Value: voucherSlip},
				}, elev)
			return
		}
		// ut-docs#2979: printer.* is per-till, so this is a local write on
		// every till today; routed through saveShopSettings as one batch so
		// a shop-wide key added to this card later is written through too.
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{
			keyPrinterMode:          mode,
			keyPrinterAddress:       address,
			keyPrinterDevice:        device,
			keyPrinterCharset:       charset,
			keyPrinterKitchen:       kitchenAddr,
			keyPrinterReceiptPolicy: receiptPolicy,
			keyPrinterDrawerPin:     drawerPin,
			keyPrinterVoucherSlip:   voucherSlip,
		}); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "printer_settings", err)
			return
		}
		// ut-docs#866 review (N4): payload is deliberately partial — mode/
		// charset/receipt_policy only, not address/device/kitchenAddr. Those
		// are LAN network/device identifiers, not shop-config content worth
		// journaling into the audit log's long-lived history. drawer_pin and
		// voucher_slip are shop-config content the same way mode/charset are,
		// so they're included.
		settingsAudit(r, posRepo, elev, "settings", "printer", "printer_settings_changed",
			map[string]any{"mode": mode, "charset": charset, "receipt_policy": receiptPolicy, "drawer_pin": drawerPin, "voucher_slip": voucherSlip == "true"})
		settingsRespondSaved(w, r, elev)
	})

	// Test print — the moment of truth for printer setup.
	mux.HandleFunc("POST /api/print/test", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		err := printTestPage(r.Context(), d)
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err != nil {
			msg := httpx.T(locale, "settings.printer.test_failed") + ": " + err.Error()
			if errors.Is(err, errPrinterOff) {
				msg = httpx.T(locale, "settings.printer.test_off")
			}
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, html.EscapeString(msg))
			return
		}
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "settings.printer.test_ok"))
	})

	// Product/shelf labels (docs: receipt-printing.md § G9). Any operator —
	// labelling shelves is normal staff work.
	mux.HandleFunc("POST /api/print/labels", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		itemID := strings.TrimSpace(r.Form.Get("item_id"))
		raw, _ := strconv.Atoi(strings.TrimSpace(r.Form.Get("copies")))
		copies := clampCopies(raw)
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fail := func(status int, key string) {
			w.WriteHeader(status)
			httpx.RenderNotice(w, locale, "error", key)
		}
		// A variant label carries the VARIANT's price + barcode — a shelf
		// label for "Apples Large" must scan as the large apples.
		var label data.ItemLabel
		var found bool
		var err error
		if variantID := strings.TrimSpace(r.Form.Get("variant_id")); variantID != "" {
			var vl data.VariantLabel
			vl, found, err = data.NewCatalogRepo(d.Db).GetVariantLabel(r.Context(), variantID)
			label = data.ItemLabel{Name: vl.Name, PriceMinor: vl.PriceMinor, Code: vl.Code, IsWeighed: vl.IsWeighed}
		} else {
			label, found, err = data.NewCatalogRepo(d.Db).GetItemLabel(r.Context(), itemID)
		}
		if err != nil || !found {
			fail(http.StatusNotFound, "catalog.labels.no_item")
			return
		}
		if strings.TrimSpace(label.Code) == "" {
			fail(http.StatusBadRequest, "catalog.labels.no_code")
			return
		}
		cfg := printerConfig(r.Context(), d)
		// A label's whole content is a scannable barcode (RenderLabel below
		// draws it via ESC/POS raster/barcode commands) — a "system" (CUPS
		// `lp`, plain-text-only) printer can never render that, the same
		// structural constraint RenderText already accepts for TSEQR on
		// receipts (see its own comment, ut-docs#1245): there is no honest
		// degraded rendering, so this is permanent, not a missing transport
		// case. Check it explicitly, ahead of print.NewTransport (which has
		// no "system" case at all and would otherwise surface this as an
		// opaque "unknown printer mode" — ut-docs#2062), so the operator
		// gets a message naming the actual constraint instead of a bare
		// "Print failed".
		if cfg.Mode == "system" {
			fail(http.StatusBadRequest, "catalog.labels.system_unsupported")
			return
		}
		tr, terr := print.NewTransport(cfg)
		if terr != nil || tr == nil {
			fail(http.StatusBadGateway, "settings.printer.test_failed")
			return
		}
		// Same Latin-digit ESC/POS constraint as buildReceiptDoc/buildEODDoc
		// above, but the store's own separator/decimal convention rather
		// than a hardcoded "en" (ut-docs#1130 review finding).
		priceText := httpx.FormatMoneyPrint(label.PriceMinor, httpx.DefaultLocale(), cfg.Charset)
		// Price Marking Order 2004 (as amended, commencing 6 Apr 2026):
		// a weighed item's shelf label must show its unit price, not just
		// the bare price — ut-docs#3343. The suffix is always the fixed
		// word "kg", never the item's own free-text `unit` field: review
		// found that field is "each" on every catalog-imported weighed
		// item and every hand-entered one too (the catalog form's unit
		// input has no link to the Sold-by-weight checkbox) — a weighed
		// item's quantity is kilograms regardless of what `unit` says
		// (the same convention internal/ui/buttons.go's embedded-weight
		// decode relies on), so "kg" is the only value that is ever
		// actually true. Same store-locale choice as priceText above
		// (not the operator's own browser-cookie `locale`): this prints
		// on a shop's physical shelf label, not the staff UI.
		if label.IsWeighed {
			priceText = fmt.Sprintf(httpx.T(httpx.DefaultLocale(), "catalog.labels.price_per_unit"), priceText, "kg")
		}
		// A pre-packed item's unit price (ut-docs#3391) prints as its own
		// normal-size line below the (possibly already-suffixed) price line
		// above. prePackUnitPriceText returns "" for a weighed item, so the
		// two mechanisms never both fire for the same label.
		one := print.RenderLabelWithUnitPrice(label.Name, priceText,
			prePackUnitPriceText(r.Context(), d, label, cfg.Charset), label.Code, cfg.Charset)
		job := make([]byte, 0, len(one)*copies)
		for range copies {
			job = append(job, one...)
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		if err := tr.Print(ctx, job); err != nil {
			fail(http.StatusBadGateway, "settings.printer.test_failed")
			return
		}
		_ = posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "item", itemID, "labels_printed",
			map[string]any{"copies": copies, "code": label.Code}, time.Now().UTC().Format(time.RFC3339), "")
		httpx.RenderNotice(w, locale, "success", "catalog.labels.done", fmt.Sprintf("(%d)", copies))
	})

	// Reprint a receipt from the journal.
	mux.HandleFunc("POST /api/print/receipt/{receiptNo}", func(w http.ResponseWriter, r *http.Request) {
		receiptNo := r.PathValue("receiptNo")
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		// ut-docs#4714: the receipt screen's Print button sends the
		// self-order customer's language pick so a manual print matches
		// the auto-print (ut-docs#4705); the journal sends none, so its
		// reprint stays the shop's copy. External input: an uninstalled
		// value falls back to the shop's language, never an error.
		_ = r.ParseForm()
		loc := strings.TrimSpace(r.PostForm.Get("customer_locale"))
		if !httpx.InstalledLocale(loc) {
			loc = ""
		}
		// ut-docs#5838: "1" exactly leaves the voucher slips out; any other
		// value is a plain reprint.
		skip := r.PostForm.Get("no_slips") == "1"
		slips, err := printReceiptWith(ctx, d, receiptNo, loc, receiptPrintOpts{skipSlips: skip})
		now := time.Now().UTC().Format(time.RFC3339)
		if errors.Is(err, errCustomerDocumentsSuppressed) {
			// ADR-0124 §3: refused, with a distinct status the receipt
			// partial never answers with window.print(). Audited as a
			// refusal; the print-failed flag is left alone (not a fault).
			_ = posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "sale", receiptNo, "receipt_reprint",
				map[string]any{"ok": false, "refused": "shadow_customer_documents"}, now, "")
			writeCustomerDocumentsRefused(w, r)
			return
		}
		audit := map[string]any{"ok": err == nil}
		if loc != "" {
			audit["customer_locale"] = loc
		}
		if skip {
			audit["slips_skipped"] = true
		}
		if slips > 0 {
			// ut-docs#5783: redeemable voucher codes were printed again.
			audit["voucher_slips"] = slips
		}
		_ = posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "sale", receiptNo, "receipt_reprint",
			audit, now, "")
		// Keep the /orders warning honest (ut-docs#517a), same as the manual
		// kitchen reprint. Without this the receipt warning would be
		// UNCLEARABLE: a receipt only auto-prints once, at tender, so the
		// reprint here is the only later attempt a shop can make — and the
		// manual tells them to make it ("Fix the printer and print that
		// order again — a successful print clears the warning").
		if err != nil {
			_ = posRepo.SetReceiptPrintFailed(r.Context(), receiptNo, now)
		} else {
			_ = posRepo.SetReceiptPrintFailed(r.Context(), receiptNo, "")
		}
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, httpx.T(locale, "settings.printer.test_failed"))
			return
		}
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "journal.reprinted"))
	})
}

// headerHasLine reports whether the receipt header already prints line
// (trimmed, case-insensitive), so a seller address configured both as a
// receipt header line and for invoicing is not printed twice (ut-docs#3337).
func headerHasLine(header []string, line string) bool {
	line = strings.TrimSpace(line)
	for _, h := range header {
		if strings.EqualFold(strings.TrimSpace(h), line) {
			return true
		}
	}
	return false
}

// headerContains reports whether any receipt header line already contains
// substr (trimmed, case-insensitive substring — not a whole-line match like
// headerHasLine, since a shop's own header line is free text, e.g.
// "VAT No: GB123456789" or "VAT GB123456789"): a VAT-registered shop that
// already typed its VAT number into a header line (the only way to print it
// before ut-docs#3337) must not get it twice.
func headerContains(header []string, substr string) bool {
	substr = strings.TrimSpace(substr)
	if substr == "" {
		return false
	}
	substr = strings.ToLower(substr)
	for _, h := range header {
		if strings.Contains(strings.ToLower(h), substr) {
			return true
		}
	}
	return false
}

// prePackUnitPriceText is a pre-packed item's shelf-label unit price
// (ut-docs#3391, Price Marking Order 2004 as amended from 6 April 2026),
// e.g. "£6.67 per kg", or "" when none should print. It prints only when
// all hold: the item is NOT weighed (a weighed item's per-kg line,
// ut-docs#3343, is a separate path this setting never touches), the shop
// has opted in (data.CatalogPrePackUnitPriceEnabledKey = "1"; off by
// default — shops of 280 m² or less are exempt), and the item has a valid
// net quantity. g → per kg and ml → per litre (price × 1000 / quantity);
// ea → per item (price / count). Integer minor units throughout via
// money.MulDiv, half-up. Store locale for the wording and the money, same
// as the label's own price line: a shelf label is a shop artifact, not
// operator chrome. A variant label never carries a net quantity (variants
// have no column of their own, and inheriting the parent's would print a
// wrong unit price for a different pack size), so this returns "" there.
func prePackUnitPriceText(ctx context.Context, d *common.Deps, label data.ItemLabel, charset string) string {
	if label.IsWeighed || !label.NetQuantityValue.Valid || !label.NetQuantityUnit.Valid || label.NetQuantityValue.Int64 <= 0 {
		return ""
	}
	if v, ok, err := d.Settings.Get(ctx, data.CatalogPrePackUnitPriceEnabledKey); err != nil || !ok || v != "1" {
		return ""
	}
	price := money.FromMinor(label.PriceMinor)
	qty := label.NetQuantityValue.Int64
	var unit money.Money
	var unitKey string
	switch label.NetQuantityUnit.String {
	case catalogtypes.NetQuantityGrams:
		unit, unitKey = price.MulDiv(1000, qty), "catalog.labels.unit.kg"
	case catalogtypes.NetQuantityMillilitres:
		unit, unitKey = price.MulDiv(1000, qty), "catalog.labels.unit.litre"
	case catalogtypes.NetQuantityEach:
		unit, unitKey = price.MulDiv(1, qty), "catalog.labels.unit.item"
	default:
		return ""
	}
	loc := httpx.DefaultLocale()
	return fmt.Sprintf(httpx.T(loc, "catalog.labels.price_per_unit"), httpx.FormatMoneyPrint(unit.Minor(), loc, charset), httpx.T(loc, unitKey))
}

// receiptLogoURL is the on-screen receipt's logo image URL: set only when
// the design shows the logo and an uploaded file exists; the modification
// time busts the browser cache after a new upload.
func receiptLogoURL(rd receiptDesign) string {
	if !rd.ShowLogo {
		return ""
	}
	st, err := os.Stat(receiptLogoPath())
	if err != nil || st.IsDir() || st.Size() == 0 {
		return ""
	}
	return fmt.Sprintf("/api/receipt-logo?v=%d", st.ModTime().Unix())
}

// normaliseLogoAlign maps any stored/posted value to left, center or right;
// anything else is center, the position receipts always had.
func normaliseLogoAlign(v string) string {
	switch strings.TrimSpace(v) {
	case "left", "right":
		return strings.TrimSpace(v)
	}
	return "center"
}

// receiptVATLine is "VAT Number: X" for the bottom of the receipt, or "" when
// the box is off or the shop has no VAT number (ut-docs#7941).
func receiptVATLine(rd receiptDesign, locale string) string {
	v := strings.TrimSpace(rd.VATNumber)
	if !rd.ShowVAT || v == "" {
		return ""
	}
	return fmt.Sprintf(httpx.T(locale, "receipt.paper.vat_number"), v)
}

// shopVATNumber is the shop's VAT number as entered under Settings > Invoices.
func shopVATNumber(ctx context.Context, d *common.Deps) string {
	v, _, _ := d.Settings.Get(ctx, keyInvoiceSellerVATNo)
	return strings.TrimSpace(v)
}
