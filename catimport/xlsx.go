package catimport

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/universaltill/universal-till/catimport/catalogrules"
	"github.com/xuri/excelize/v2"
)

// ErrXLSXLegacyUnsupported/ErrXLSXMergedCells/ErrXLSXShopifyUnsupported are
// ParseXLSX's own whole-file reason codes (ut-docs#1837, #3381), same
// pattern as ErrNoNameColumn/ErrBkp*: a stable sentinel so the pages layer
// can show a specific, translated message instead of raw parser text on the
// operator's screen (ut-docs#303's rule).
var (
	// ErrXLSXLegacyUnsupported: AC6 — legacy binary .xls is explicitly not
	// supported (a different, much older container format entirely; a
	// real reader would be a second dependency for a format actively
	// being retired). Detected by LooksLikeLegacyXLS before either parser
	// even runs, so the operator gets "save as .xlsx or CSV" rather than
	// the generic invalid_file message.
	ErrXLSXLegacyUnsupported = errors.New("legacy .xls workbooks are not supported — save as .xlsx or CSV")
	// ErrXLSXMergedCells: AC4 — "reject or report, never guess". A merged
	// cell only carries its value in the merge's top-left cell; every
	// other cell in the range reads back empty from GetRows, which can
	// silently shift or blank out neighbouring columns depending on where
	// the merge sits. Rather than reason about which merges are safely
	// decorative and which aren't, any merge that overlaps the header row
	// or a recognised data column on a row that would otherwise import as
	// a real catalog item rejects the whole file with a specific message
	// telling the operator to remove merges or export CSV instead —
	// conservative, but never silently wrong. A merge entirely outside
	// that rectangle (ut-docs#1853) — a decorative banner sharing the
	// header row in an unrecognised column, or a trailing note whose row
	// never parses as real item data — does not block the import: see
	// rejectMergedCells' own doc comment for exactly where the line is
	// drawn and why.
	ErrXLSXMergedCells = errors.New("this workbook uses merged cells, which cannot be read reliably")
	// ErrXLSXShopifyUnsupported (ut-docs#3381): ParseXLSX shares
	// DetectFormat with Parse, so a Shopify products export re-saved as
	// .xlsx is correctly detected Format == "shopify" — but ParseXLSX's
	// own row loop below has none of Parse's Shopify-specific carry-
	// forward/image-row-skip/variant-naming logic (ut-docs#3284, CSV-only).
	// Running such a file through the generic loop anyway would silently
	// misparse every row (a variant continuation row reads as a bogus
	// item, Title/option values never get combined) while still reporting
	// success — the exact "guess instead of reject" shape
	// ErrXLSXMergedCells already refuses for a different unreadable
	// layout. Shopify only exports CSV natively (a merchant must manually
	// re-save as .xlsx to hit this at all), so porting the full row logic
	// isn't worth it yet; reject explicitly and point the operator at the
	// CSV export instead.
	ErrXLSXShopifyUnsupported = errors.New("shopify catalog exports as .xlsx are not supported — upload the .csv export instead") // core-neutral:allow grandfathered Shopify CSV dialect message (#2850 class a)
)

// xlsxMaxUnzipSize bounds the TOTAL uncompressed size of every member of
// an uploaded .xlsx before excelize buffers any of it (review finding,
// ut-docs#1837 — the same decompression-bomb class ParseBkp already guards
// with bkpMaxMetaSize/bkpMaxDBSize, which this path had no equivalent of).
// excelize's own default is 16GB (UnzipSizeLimit, templates.go), and
// ReadZipReader buffers every non-worksheet member whole in RAM: a ~200KB
// upload declaring a 200MB member is accepted and allocated today,
// measured, and the default lets that scale to 16GB — an OOM kill of the
// whole POS process (checkout included) from one manager-gated, or on a
// first-boot till anonymous, upload. 128MB is far above any real catalog
// workbook (a measured 8,000-row export with six columns is ~250KB on the
// wire and a couple of MB unzipped) and far below anything that can hurt
// the Pi-class hardware this runs on. Worksheet/sharedStrings members above
// excelize's derived UnzipXMLSizeLimit (min(this, 16MB)) still stream via a
// temp file that f.Close() removes, so RAM stays bounded well under this
// even at the cap.
const xlsxMaxUnzipSize = 128 << 20

// xlsxOpenOptions is the single place both excelize.OpenReader calls on
// this path (the sniff and the real parse) get their limits from, so the
// two can never drift apart.
func xlsxOpenOptions() excelize.Options {
	return excelize.Options{UnzipSizeLimit: xlsxMaxUnzipSize}
}

// xlsMagic is the OLE2/CFBF signature every legacy binary Office file
// (.xls, .doc, .ppt, ...) starts with — distinct from .xlsx's ZIP
// signature (import_page.go's zipMagic; .xlsx is a ZIP container, .xls is
// not). Sniffed by LooksLikeLegacyXLS.
var xlsMagic = []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}

// isBlankRow reports whether a worksheet row carries no non-whitespace
// value in any cell — GetRows's representation of a blank separator row,
// which encoding/csv drops silently on the CSV path (see ParseXLSX's loop).
func isBlankRow(rec []string) bool {
	for _, c := range rec {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}

// rejectMergedCells is ErrXLSXMergedCells' actual scoping rule
// (ut-docs#1853, narrowing #1837's original whole-sheet check). A merge
// only corrupts an import if it overlaps a cell ParseXLSX's own loop
// below actually reads: the header row (which headerIndex resolved idx
// from), or a recognised data column on a row that would otherwise
// import as a real catalog item. Two real merchant-export shapes
// motivated this:
//
//   - A decorative merge sharing the header row (or a data row) but
//     sitting in a column headerIndex didn't recognise — e.g. a
//     company-logo cell merged off to the side of the real "name"/"price"
//     columns. It can't shift a value ParseXLSX ever reads, because
//     nothing in idx points at that column.
//   - A merged note or trailing-totals annotation whose own row never
//     parses as a clean item (no name, or no readable price) — it
//     already gets the same "report, don't reject" treatment any
//     malformed trailing CSV row would (IssueMissingName/IssueBadPrice on
//     just that row — see the loop below and TestParseXLSX_TrailingTotalsRow),
//     so there is nothing left for a whole-file rejection to protect.
//
// A merge inside the rectangle — overlapping BOTH a real-item row AND a
// recognised column — still rejects: that is exactly the "silently
// shifts a real value" case #1837 built this guard for
// (TestParseXLSX_MergedCells).
//
// A first draft of this bounded the row range at the first wholly blank
// row after the header, treating everything past it as "not really
// data". That is wrong: the import loop below only `continue`s on a
// blank row, it does not stop — a blank separator row (see
// TestParseXLSX_BlankSeparatorRowSkipped) legitimately resumes with more
// real items afterwards, and a merge on one of those later rows escaped
// this check entirely, silently blanking fields (tax rate, category,
// barcode, stock — none of which raise an Issue the way a blanked
// name/price would) with the whole import still reporting success. See
// dataRectangleLastRow for the fix: the bound tracks the last row that
// actually parses as a clean item, wherever it falls, not the first gap.
//
// Not handled, and consistent with #1837: a title row that stands in for
// the header itself always fails via ErrNoNameColumn
// (TestParseXLSX_LeadingTitleRow), whether or not it happens to be
// merged (TestParseXLSX_MergedTitleRowAsHeaderStillReportsNoNameColumn)
// — this function only runs once idx already has a recognised "name"
// column, so that case never reaches it.
func rejectMergedCells(merged []excelize.MergeCell, rows [][]string, idx map[string]int, currencyDecimals int) error {
	if len(merged) == 0 {
		return nil
	}
	maxRow := dataRectangleLastRow(rows, idx, currencyDecimals)
	minCol, maxCol := dataRectangleColumns(idx)
	for _, m := range merged {
		overlaps, err := mergeOverlapsRectangle(m, maxRow, minCol, maxCol)
		if err != nil {
			return fmt.Errorf("read merged cells: %w", err)
		}
		if overlaps {
			return ErrXLSXMergedCells
		}
	}
	return nil
}

// dataRectangleLastRow returns the last 1-based Excel row number that
// would import as a clean catalog item — non-blank name AND a readable
// price — anywhere in the sheet, not just up to the first blank row.
// That is deliberate, not an approximation: the import loop below scans
// every row regardless of blank gaps in between (isBlankRow only
// `continue`s it, never stops the loop), so a real second block of items
// resuming after a blank separator row is still live data the merge
// check must protect. A trailing note or totals row past the real data
// is excluded because it does NOT parse as a clean item (a blank name,
// per TestParseXLSX_TrailingTotalsRow, or — for
// TestParseXLSX_MergedNoteFarBelowDataImportsSuccessfully's shape — a
// name with no price in the same row) — precisely the rows that already
// get their own reported Issue instead of a silent problem, so there is
// nothing left here for a whole-file rejection to protect.
//
// rows is 0-indexed (rows[0] is the header), so row i+1 in Excel terms
// is rows[i]. Uses the same formatted-text price parse the main loop's
// non-raw pass would; it only needs a yes/no signal for "does this row
// look like real item data", not the exact imported value, so it
// doesn't need the raw-cell pass getNum applies for the actual import.
func dataRectangleLastRow(rows [][]string, idx map[string]int, currencyDecimals int) int {
	nameCol, hasName := idx["name"]
	priceCol, hasPrice := idx["price"]
	last := 1 // the header row is always protected, even with zero clean data rows
	for i := 1; i < len(rows); i++ {
		rec := rows[i]
		if isBlankRow(rec) {
			continue // a gap does not end the block — see the doc comment above
		}
		if !hasName || nameCol >= len(rec) || strings.TrimSpace(rec[nameCol]) == "" {
			continue // not a clean item row (would surface as IssueMissingName)
		}
		if !hasPrice || priceCol >= len(rec) {
			continue // no price column at all to satisfy "readable price"
		}
		if _, perr := ParsePrice(strings.TrimSpace(rec[priceCol]), currencyDecimals); perr != nil {
			continue // not a clean item row (would surface as IssueBadPrice)
		}
		last = i + 1
	}
	return last
}

// dataRectangleColumns returns the 1-based [min,max] Excel column span
// headerIndex actually recognised — the columns get/getNum can read —
// not every column the sheet happens to use. Callers must only pass an
// idx that already resolved a "name" column, so the empty-idx branch
// below is a fail-closed belt-and-braces default (protect every column),
// never expected to actually trigger.
func dataRectangleColumns(idx map[string]int) (minCol, maxCol int) {
	if len(idx) == 0 {
		return 1, math.MaxInt
	}
	minCol, maxCol = math.MaxInt, 0
	for _, c := range idx {
		col := c + 1 // idx is 0-based; Excel columns are 1-based
		if col < minCol {
			minCol = col
		}
		if col > maxCol {
			maxCol = col
		}
	}
	return minCol, maxCol
}

// mergeOverlapsRectangle reports whether a merge cell range (as returned
// by GetMergeCells) overlaps the 1-based rectangle [row 1, maxRow] x
// [minCol, maxCol].
func mergeOverlapsRectangle(m excelize.MergeCell, maxRow, minCol, maxCol int) (bool, error) {
	c1, r1, err := excelize.CellNameToCoordinates(m.GetStartAxis())
	if err != nil {
		return false, err
	}
	c2, r2, err := excelize.CellNameToCoordinates(m.GetEndAxis())
	if err != nil {
		return false, err
	}
	if r2 < r1 {
		r1, r2 = r2, r1
	}
	if c2 < c1 {
		c1, c2 = c2, c1
	}
	rowsOverlap := r1 <= maxRow // the rectangle's row range always starts at 1
	colsOverlap := c1 <= maxCol && c2 >= minCol
	return rowsOverlap && colsOverlap, nil
}

// LooksLikeLegacyXLS reports whether the first bytes of an upload are a
// legacy binary .xls (or other OLE2-container Office file). The pages
// layer sniffs this alongside the existing ZIP sniff (sniffZipUpload)
// before choosing a parser, so a legacy .xls upload gets
// ErrXLSXLegacyUnsupported's specific message (ut-docs#1837 AC6) rather
// than falling through to the generic import.error.invalid_file.
func LooksLikeLegacyXLS(header []byte) bool {
	return bytes.HasPrefix(header, xlsMagic)
}

// LooksLikeXLSXZip reports whether a ZIP-magic upload is actually an
// Office Open XML workbook rather than a speedy kasse / pepperm cashbox
// .bkp backup — both are plain ZIP containers with the identical
// PK-magic sniffZipUpload already checks, so the pages layer needs a
// second, content-based check to route correctly. .bkp requires
// "backup.db" + "meta.inf" (ParseBkp's own requirement); an .xlsx opens
// cleanly as a workbook with at least one sheet — checked directly here
// (rather than re-deriving it from ParseXLSX's own excelize.OpenReader
// call) so a corrupt/unrecognised ZIP that is neither still falls through
// to ParseBkp's existing ErrBkpMissingFiles → "bkp_unrecognised" message
// rather than a new, third failure path.
func LooksLikeXLSXZip(r io.ReaderAt, size int64) bool {
	f, err := excelize.OpenReader(io.NewSectionReader(r, 0, size), xlsxOpenOptions())
	if err != nil {
		return false
	}
	defer f.Close()
	return len(f.GetSheetList()) > 0
}

// ParseXLSX reads an Excel workbook export into neutral items, reusing the
// exact same column-detection and field-parsing helpers Parse (CSV) uses —
// DetectFormat/headerIndex for Loyverse/Square/SumUp/generic recognition,
// ParsePrice/ParseTaxRateBP/normalizeBarcode for cell values — so a
// spreadsheet and a CSV of the same export behave identically (ut-docs#1837
// AC1). Deliberately a separate loop from Parse rather than a shared-record
// refactor of it: Parse's existing streaming CSV loop (and its tests) stay
// completely untouched, at the cost of duplicating the per-row field
// mapping once here.
//
// Only the first worksheet is read (AC2) — GetRows already returns each
// row trimmed to its own extent (ragged, like CSV's FieldsPerRecord=-1).
// A row with no non-empty cell at all is skipped outright, matching
// encoding/csv's own handling of a blank line so a blank separator row in
// a spreadsheet doesn't become a phantom "missing name and bad price"
// problem row the CSV of the same export would never produce (AC1).
//
// Cell values (AC3) come from GetRows, which APPLIES each cell's number
// format — that is what turns a percent-stored tax cell (0.19 under a "0%"
// format) into the "19%" ParseTaxRateBP expects, and it renders grouped or
// currency-suffixed money ("1,234.56", "1.234,56 €") into forms ParsePrice
// already normalises (ut-docs#586). It is NOT safe for money on its own,
// though: a display format that ROUNDS (e.g. "#,##0" or "0" on a stored
// 1.4) renders as "1", and importing that would silently price a €1.40
// item at €1.00 — so the price and stock columns are read from a second,
// RAW pass (getNum below) and only fall back to the formatted text when
// the raw cell isn't a plain number (a text-stored German price such as
// "1.234,56" comes back byte-identical from either pass and goes through
// ParsePrice exactly like a CSV cell would). Tax deliberately keeps the
// formatted value: its raw counterpart for a percent-formatted cell is
// 0.19, which parses "successfully" as 0.19% — silently wrong on a
// compliance-sensitive field. A leading title row or trailing
// totals row (AC4) is not specially detected: a title row fails the same
// "no name column recognised" check a malformed CSV header would
// (ErrNoNameColumn), and a totals row surfaces the same per-row
// IssueMissingName/IssueBadPrice warning any malformed CSV row would —
// reported on the preview grid, never silently imported. Merged cells
// (AC4) DO get an explicit rejection (ErrXLSXMergedCells) when they
// overlap the header row or a recognised data column — see
// rejectMergedCells' own doc comment for exactly where that line is
// drawn (ut-docs#1853 narrowed this from an original whole-sheet check)
// and why guessing isn't attempted there.
//
// Deliberately does NOT run cell values through StripCSVDefuse: that
// function reverses THIS app's own CSV-export formula-defusing (a leading
// "'" this app itself added, see csvSafe) so re-importing your own
// export doesn't show a literal "'=FOO" — a CSV-round-trip concern that
// doesn't apply to a third-party spreadsheet export.
func ParseXLSX(r io.ReaderAt, size int64, currencyDecimals int, enabledSymbologyIDs []string, useItemNumbersAsBarcodes bool) (Result, error) {
	return ParseXLSXMapped(r, size, nil, currencyDecimals, enabledSymbologyIDs, useItemNumbersAsBarcodes)
}

// ParseXLSXMapped is ParseXLSX with the shop's column Mapping applied to a
// generic workbook (ut-docs#4550), the same way ParseMapped applies it to
// a CSV. The merged-cell check guards the mapped columns.
func ParseXLSXMapped(r io.ReaderAt, size int64, m Mapping, currencyDecimals int, enabledSymbologyIDs []string, useItemNumbersAsBarcodes bool) (Result, error) {
	f, err := excelize.OpenReader(io.NewSectionReader(r, 0, size), xlsxOpenOptions())
	if err != nil {
		return Result{}, fmt.Errorf("open xlsx: %w", err)
	}
	defer f.Close()

	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return Result{}, fmt.Errorf("open xlsx: no worksheets")
	}
	sheetName := sheets[0]

	merged, merr := f.GetMergeCells(sheetName)
	if merr != nil {
		return Result{}, fmt.Errorf("read merged cells: %w", merr)
	}

	rows, rerr := f.GetRows(sheetName)
	if rerr != nil {
		return Result{}, fmt.Errorf("read rows: %w", rerr)
	}
	if len(rows) == 0 {
		return Result{}, fmt.Errorf("read header: %w", io.EOF)
	}

	headers := rows[0]
	if len(headers) > 0 {
		headers[0] = strings.TrimPrefix(headers[0], "\uFEFF") // parity with Parse's BOM strip
	}
	res := Result{Format: DetectFormat(headers), SheetName: sheetName}
	if res.Format == FormatShopify {
		return Result{}, ErrXLSXShopifyUnsupported
	}
	idx, err := mappedIndex(headers, res.Format, m)
	if err != nil {
		return Result{}, err
	}
	if _, ok := idx["name"]; !ok {
		return Result{}, ErrNoNameColumn
	}

	if err := rejectMergedCells(merged, rows, idx, currencyDecimals); err != nil {
		return Result{}, err
	}

	get := func(rec []string, field string) string {
		i, ok := idx[field]
		if !ok || i >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[i])
	}

	// Second, RAW pass for the numeric columns only — see the doc comment
	// above for why the formatted pass alone silently rounds money (a net
	// quantity too: 250.4 under a "0" format would otherwise be accepted
	// as a silent 250, and a valid 1000 under "#,##0" rejected as "1,000").
	// Skipped entirely when the file carries none of these columns, so a
	// workbook that needs it doesn't pay for one that doesn't.
	var rawRows [][]string
	_, hasPrice := idx["price"]
	_, hasStock := idx["stock"]
	_, hasNetQty := idx["net_quantity"]
	_, hasReorder := idx["reorder_level"]
	if hasPrice || hasStock || hasNetQty || hasReorder {
		rawRows, rerr = f.GetRows(sheetName, excelize.Options{RawCellValue: true})
		if rerr != nil {
			return Result{}, fmt.Errorf("read raw rows: %w", rerr)
		}
	}
	// getNum returns the value to parse for a numeric column: the raw,
	// unformatted cell when it is a plain number (no display rounding, no
	// grouping, no currency suffix), else the formatted text — which is
	// what a text-stored cell ("1.234,56") and an empty cell both land on.
	getNum := func(rowNo int, rec []string, field string) string {
		i, ok := idx[field]
		if ok && rowNo < len(rawRows) && i < len(rawRows[rowNo]) {
			if raw := strings.TrimSpace(rawRows[rowNo][i]); raw != "" {
				if _, err := strconv.ParseFloat(raw, 64); err == nil {
					return raw
				}
			}
		}
		return get(rec, field)
	}

	// Same "first occurrence wins" convention as Parse (ut-docs#1224/#1222).
	seenForBarcode := map[string]bool{}
	for rowNo, rec := range rows[1:] {
		rowNo++ // rows[0] is the header; rowNo now indexes rows/rawRows alike
		// A wholly-empty row is a blank line, not a row with problems:
		// encoding/csv skips those outright, so Parse never sees one, and a
		// spreadsheet's own blank separator row must behave the same (AC1)
		// instead of surfacing a phantom missing-name/bad-price row on the
		// preview grid for the operator to puzzle over.
		if isBlankRow(rec) {
			continue
		}
		rawBarcode := get(rec, "barcode")
		dec, barcodeMatched := normalizeBarcode(rawBarcode, enabledSymbologyIDs)
		item := ImportItem{
			Name:          get(rec, "name"),
			SKU:           get(rec, "sku"),
			Barcode:       dec.LookupKey,
			BarcodeType:   dec.SymbologyID,
			Category:      get(rec, "category"),
			Department:    get(rec, "department"),
			Description:   get(rec, "description"),
			IsWeighed:     isTruthy(get(rec, "weighed")),
			AgeRestricted: isTruthy(get(rec, "age_restricted")),
			ItemType:      ParseItemType(get(rec, "item_type")),
		}
		item.ExternalID = sourceExternalID(res.Format, func(field string) string { return get(rec, field) })
		if rawBarcode != "" && !barcodeMatched {
			item.BarcodeIssue = BarcodeIssueNoSymbologyMatch
			item.BarcodeIssueRaw = rawBarcode
		}
		if v := get(rec, "variation"); v != "" && !strings.EqualFold(v, "regular") && res.Format == FormatSquare {
			item.Name = strings.TrimSpace(item.Name + " " + v)
		}
		price, perr := ParsePrice(getNum(rowNo, rec, "price"), currencyDecimals)
		if item.ItemType == catalogrules.ItemTypeGiftVoucher && strings.TrimSpace(getNum(rowNo, rec, "price")) == "" {
			// ut-docs#4214: a gift voucher's value is asked at sale.
			price, perr = 0, nil
		}
		item.PriceMinor = price
		if raw := getNum(rowNo, rec, "stock"); raw != "" {
			if qty, err := strconv.ParseFloat(strings.ReplaceAll(raw, ",", ""), 64); err == nil {
				item.Stock, item.HasStock = qty, true
			}
		}
		applyTrackStock(&item, get(rec, "track_stock"))
		applyReorderLevel(&item, getNum(rowNo, rec, "reorder_level"), get(rec, "reorder_alert"))
		if raw := get(rec, "tax"); raw != "" {
			if bp, err := ParseTaxRateBP(raw); err == nil {
				item.TaxRateBP, item.HasTax = bp, true
			} else {
				item.TaxIssue, item.TaxIssueRaw = TaxIssueUnparseable, raw
			}
		}
		if raw := get(rec, "takeaway_tax"); raw != "" {
			if bp, err := ParseTaxRateBP(raw); err == nil {
				item.TakeawayRateBP, item.HasTakeaway = bp, true
			} else {
				item.TakeawayTaxIssue, item.TakeawayTaxIssueRaw = TaxIssueUnparseable, raw
			}
		}
		item.Tags, item.TagIssues = ParseTagsCell(get(rec, "tags"))
		// Net quantity (ut-docs#3473, same optional, non-blocking shape as
		// Parse's own handling in catimport.go — see parseNetQuantity):
		// both cells blank means "none", anything else must validate as a
		// pair or it is reported, never kept half-set. The value goes
		// through getNum (raw pass) like price/stock, so a display format
		// can never round or group it before validation.
		if rawValue, rawUnit := getNum(rowNo, rec, "net_quantity"), get(rec, "net_quantity_unit"); rawValue != "" || rawUnit != "" {
			if value, unit, ok := parseNetQuantity(rawValue, rawUnit); ok {
				item.NetQuantityValue, item.NetQuantityUnit = value, unit
			} else {
				item.NetQuantityIssue = NetQuantityIssueInvalid
				item.NetQuantityIssueRaw = strings.TrimSpace(rawValue + " " + rawUnit)
			}
		}
		switch {
		case item.Name == "" && perr != nil:
			item.Issue = IssueMissingNameAndBadPrice
			item.IssueDetail = get(rec, "price")
		case item.Name == "":
			item.Issue = IssueMissingName
		case perr != nil:
			item.Issue = IssueBadPrice
			item.IssueDetail = get(rec, "price")
		}
		if useItemNumbersAsBarcodes && item.Barcode == "" && item.Issue == "" && item.SKU != "" {
			if seenForBarcode[item.SKU] {
				item.BarcodeIssue = BarcodeIssueDuplicateItemNumber
				item.BarcodeIssueRaw = item.SKU
			} else {
				seenForBarcode[item.SKU] = true
				item.Barcode, item.BarcodeType, item.BarcodeIssue, item.BarcodeIssueRaw = DeriveNumberBarcode(item.SKU, enabledSymbologyIDs)
			}
		}
		res.Items = append(res.Items, item)
	}
	return res, nil
}
