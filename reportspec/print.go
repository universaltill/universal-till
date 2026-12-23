package reportspec

// How a report may be printed (ut-docs#7947). It is part of the definition's
// header, not of the spec: the same spec can be offered for the receipt
// printer by one source and not by another. Absent or empty = not printable.
const (
	// PrintReceipt: the till's own receipt printer (a narrow roll).
	PrintReceipt = "receipt"
	// PrintA4: a print-friendly page on an ordinary printer.
	PrintA4 = "a4"
)

// ReceiptMaxMeasures is the most figures a grouped report may show per row on
// a receipt: each row is the group's name, then one line per figure.
const ReceiptMaxMeasures = 4

// ReceiptMaxRows is the most rows a receipt print may hold. It is a bound of
// the run, not of the definition: the till refuses a longer print whole and
// offers A4 or a shorter period, never a slip cut short.
const ReceiptMaxRows = 100

// FitsReceipt says whether a report on s can be laid out on a receipt: it
// groups by at most one dimension and, when grouped, shows at most
// ReceiptMaxMeasures figures. The error is a plain sentence.
func FitsReceipt(s Spec) error {
	if len(s.GroupBy) > 1 {
		return bad("print: a receipt is too narrow for a report grouped by more than one thing; group by one, or print on A4 only")
	}
	if len(s.GroupBy) == 1 && len(s.Measures) > ReceiptMaxMeasures {
		return bad("print: a receipt is too narrow for more than %d measures per row; use fewer, or print on A4 only", ReceiptMaxMeasures)
	}
	return nil
}

// ValidPrint checks a definition's print list against its spec: known values,
// each once, and "receipt" only for a report that fits one.
func ValidPrint(print []string, s Spec) error {
	seen := map[string]bool{}
	for _, p := range print {
		if (p != PrintReceipt && p != PrintA4) || seen[p] {
			return bad("print: \"receipt\" and/or \"a4\", each once")
		}
		seen[p] = true
	}
	if seen[PrintReceipt] {
		return FitsReceipt(s)
	}
	return nil
}

// PrintStylesFor is every way a report on s can be printed: A4 always, and
// the receipt when it fits. A source whose reports carry no stated choice
// (the shop's own saved reports) offers these.
func PrintStylesFor(s Spec) []string {
	if FitsReceipt(s) == nil {
		return []string{PrintReceipt, PrintA4}
	}
	return []string{PrintA4}
}

// Prints reports whether d may be printed as style.
func (d Definition) Prints(style string) bool { return contains(d.Print, style) }
