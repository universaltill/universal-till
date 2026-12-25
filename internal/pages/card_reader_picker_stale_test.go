package pages

import (
	"regexp"
	"strings"
	"testing"
)

// Tester finding 2026-12-16 (HIGH, payments): after a card sale on a reader,
// New Sale, a new basket and Pay, the "Which reader?" Confirm button still said
// the PREVIOUS sale's amount ("Pay £5.00 on ..." on a £0.02 basket). The
// server renders the right total every time; the stale label was client
// state: a successful tender closes #payment-overlay (a <dialog>) with
// close:payment-overlay, but the picker stayed mounted in #card-reader-mount
// with the pay grid hidden, so the next Pay reopened straight onto the old
// panel (and its ~10 s refresh timer kept polling). The picker must be torn
// down whenever the tender overlay closes, by any path (paid, New Sale,
// Escape, the close button), so the next opening starts from the pay grid
// and a fresh GET /api/pos/card-readers carries the current total.
func TestCardReaderPickerJS_ResetsWhenTenderOverlayCloses(t *testing.T) {
	root := repoRootForTest(t)
	js := readFileForTest(t, root+"/web/public/card-reader-picker.js")
	js = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(js, "")
	js = regexp.MustCompile(`(?m)//.*$`).ReplaceAllString(js, "")
	// A capture-phase listener for the dialog's own "close" event (close does
	// not bubble), scoped to #payment-overlay, that runs the reset.
	re := regexp.MustCompile(`(?s)document\.addEventListener\(\s*'close'\s*,\s*function\s*\(\s*(\w+)\s*\)\s*\{(.*?)\}\s*,\s*true\s*\)`)
	m := re.FindStringSubmatch(js)
	if m == nil {
		t.Fatal("card-reader-picker.js must reset the picker on the tender overlay's close event " +
			"(document.addEventListener('close', fn, true)): a picker left mounted shows the previous sale's amount")
	}
	body := m[2]
	if !strings.Contains(body, "payment-overlay") {
		t.Errorf("the close listener must be scoped to #payment-overlay, got %q", body)
	}
	if !strings.Contains(body, "resetPicker(") {
		t.Errorf("the close listener must call resetPicker() (empty the mount, show the pay grid, stop the refresh), got %q", body)
	}
	// resetPicker empties the mount, re-shows the grid and stops the timer.
	rm := regexp.MustCompile(`(?s)function resetPicker\(\)\s*\{(.*?)\n  \}`).FindStringSubmatch(js)
	if rm == nil {
		t.Fatal("card-reader-picker.js has no resetPicker()")
	}
	for _, want := range []string{"stopRefresh()", "setPicking(false)", "replaceChildren()", "grid.hidden = false"} {
		if !strings.Contains(rm[1], want) {
			t.Errorf("resetPicker() must do %q", want)
		}
	}
}

// Tester finding 2026-12-16 (MEDIUM): the "Card reader" tender button broke
// its label letter by letter ("Car / d / read / er") and the reader name under
// it was --muted grey on the green button. Cause: .btn is an inline-flex ROW,
// so the label text and the display:block .pay-btn-sub / .fee-hint became two
// side-by-side flex items; .pay-btn's overflow-wrap:anywhere (kept, ut-docs#8075:
// a long unbroken manager-set name must still wrap) then let the label shrink
// to its one-letter min-content width. Stacked (column), each line gets the
// full button width, so a word breaks only when it is wider than the button.
// The sub-line keeps the button's own text colour.
func TestPayButtonCSS_StacksLinesAndKeepsWordsWhole(t *testing.T) {
	root := repoRootForTest(t)
	css := readFileForTest(t, root+"/web/public/app.css")
	css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")
	rule := func(sel string) string {
		m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(sel) + `\s*\{([^}]*)\}`).FindStringSubmatch(css)
		if m == nil {
			t.Fatalf("app.css has no rule for %q", sel)
		}
		return strings.Join(strings.Fields(m[1]), " ")
	}
	btn := rule(".pay-btn")
	if !strings.Contains(btn, "flex-direction: column;") {
		t.Errorf(".pay-btn must stack its label and sub-lines (flex-direction: column), got %q", btn)
	}
	sub := rule(".pay-btn .pay-btn-sub")
	if !strings.Contains(sub, "color: inherit;") {
		t.Errorf(".pay-btn .pay-btn-sub must keep the button's text colour (grey on the accent fails WCAG 1.4.3), got %q", sub)
	}
	if !regexp.MustCompile(`\.pay-btn \.pay-btn-sub\.muted\s*\{[^}]*color:\s*inherit`).MatchString(css) {
		t.Error(".pay-btn .pay-btn-sub.muted must override .muted's grey with color: inherit")
	}
}

// ut-docs#8740: a payment on a card machine may take minutes (a tip screen, a
// PIN, finding the card) and no input reaches the till meanwhile. The idle
// auto-lock must not jump to the keypad while the tender is still open: the
// verdict of the payment would land on a page nobody sees.
func TestCardWaiting_SuspendsTheIdleLock(t *testing.T) {
	root := repoRootForTest(t)
	strip := func(js string) string {
		js = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(js, "")
		return regexp.MustCompile(`(?m)//.*$`).ReplaceAllString(js, "")
	}
	picker := strip(readFileForTest(t, root+"/web/public/card-reader-picker.js"))
	start := regexp.MustCompile(`(?s)function startWaiting\(\)\s*\{(.*?)\n  \}`).FindStringSubmatch(picker)
	stop := regexp.MustCompile(`(?s)function stopWaiting\(\)\s*\{(.*?)\n  \}`).FindStringSubmatch(picker)
	if start == nil || stop == nil {
		t.Fatal("startWaiting / stopWaiting not found in card-reader-picker.js")
	}
	if !strings.Contains(start[1], "window.__cardWaiting = true") {
		t.Error("startWaiting must set window.__cardWaiting = true")
	}
	if !strings.Contains(stop[1], "window.__cardWaiting = false") {
		t.Error("stopWaiting must set window.__cardWaiting = false, or the till would never lock again")
	}
	app := strip(readFileForTest(t, root+"/web/public/app.js"))
	if !regexp.MustCompile(`if \(window\.__readerPaying \|\| window\.__cardWaiting\) \{ last = Date\.now\(\); return; \}`).MatchString(app) {
		t.Error("the idle-lock timer in app.js must restart its count while window.__cardWaiting is set")
	}
}
