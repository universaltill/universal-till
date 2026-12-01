package pages

// ut-docs#2944 / ADR-0122 §5, §6, §8: every popup -- each <dialog>, sheet
// and picker -- grows from the tapped element and shrinks back into it on
// close through ONE shared mechanism in web/public/ut-motion.js (ut-docs#2972). These are
// static guards over the shipped source (the same pattern as
// transitions_test.go); e2e/tests/popup-zoom-2944.spec.ts proves the
// behaviour in a real Chromium.

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// popupBlock returns ut-motion.js's shared popup-motion code: from the
// HTMLDialogElement wrapper to the end of the popup section marker.
func popupBlock(t *testing.T, html string) string {
	t.Helper()
	i := strings.Index(html, "// ADR-0122 §5 (ut-docs#2944): the ONE popup motion")
	if i < 0 {
		t.Fatalf("ut-motion.js has no shared popup-motion section (ADR-0122 §5)")
	}
	j := strings.Index(html[i:], "// end ADR-0122 §5 popup motion")
	if j < 0 {
		t.Fatalf("ut-motion.js's popup-motion section has no end marker")
	}
	return html[i : i+j]
}

// webFiles walks web/ui and web/public (never vendor/) and returns every
// .html/.js/.css file's text keyed by its repo-relative path.
func webFiles(t *testing.T) map[string]string {
	t.Helper()
	chdirRoot(t)
	out := map[string]string{}
	for _, root := range []string{"web/ui", "web/public"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "vendor" {
					return filepath.SkipDir
				}
				return nil
			}
			switch filepath.Ext(p) {
			case ".html", ".js", ".css":
			default:
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[filepath.ToSlash(p)] = string(b)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	return out
}

// Consequences: wrapping HTMLDialogElement.prototype is a global patch, so
// it is installed exactly once, in base.html, and nowhere else in web/.
func TestDialogPrototypeIsWrappedOnceOnlyInMotionJS(t *testing.T) {
	files := webFiles(t)
	for p, src := range files {
		n := strings.Count(src, "HTMLDialogElement.prototype[m] = ")
		switch p {
		case "web/public/ut-motion.js":
			if n != 1 {
				t.Errorf("ut-motion.js must assign the showModal/show wrapper exactly once, found %d", n)
			}
		default:
			if strings.Contains(src, "HTMLDialogElement.prototype") {
				t.Errorf("%s patches HTMLDialogElement.prototype -- the ONE wrapper lives in web/public/ut-motion.js (ADR-0122 §5, ut-docs#2972)", p)
			}
		}
	}
}

// ADR-0122 §5/§8: no partial or script animates a dialog itself -- the only
// Element.animate() callers are base.html's shared popup code and app.js's
// tree-pane zoom (ADR-0122 §4). A new .animate( anywhere else must justify
// itself here.
func TestOnlyTheSharedZoomsCallAnimate(t *testing.T) {
	allowed := map[string]int{
		"web/public/ut-motion.js": 3, // popup open, its ::backdrop, the closing shrink
		"web/public/app.js":       1, // zoomPane (tree panes, #2943)
	}
	re := regexp.MustCompile(`\.animate\(`)
	for p, src := range webFiles(t) {
		n := len(re.FindAllStringIndex(stripCodeComments(src), -1))
		if n != allowed[p] {
			t.Errorf("%s calls .animate( %d times, want %d -- per-popup motion must go through ut-motion.js's shared zoom (ADR-0122 §5)", p, n, allowed[p])
		}
	}
	// ut-motion.js's three are all inside the shared popup section.
	if n := strings.Count(stripCodeComments(popupBlock(t, readMotionJS(t))), ".animate("); n != 3 {
		t.Errorf("ut-motion.js's .animate( calls must all live in the shared popup section, found %d there", n)
	}
}

// ADR-0122 §5: record-dialog.js's own open ease (#2010/#2338) is replaced by
// the shared zoom, not layered on it.
func TestPerDialogOpenEaseIsGone(t *testing.T) {
	for p, src := range webFiles(t) {
		for _, gone := range []string{"ut-dialog-fx", "ut-dialog-in"} {
			if strings.Contains(src, gone) {
				t.Errorf("%s still references %s -- ADR-0122 §5 replaces it with the shared popup zoom", p, gone)
			}
		}
	}
}

func TestMotionJSSharedPopupZoom(t *testing.T) {
	b := popupBlock(t, readMotionJS(t))

	// Opening: the wrapper runs the native method FIRST and returns its
	// value, then starts the motion inside a try (never throws into the
	// caller), and finishes a running pane zoom before native.
	w := b[strings.Index(b, "['showModal', 'show'].forEach"):]
	if e := strings.Index(w, "HTMLDialogElement.prototype[m] = wrapped;"); e > 0 {
		w = w[:e]
	} else {
		t.Fatalf("popup wrapper not found in the shared section")
	}
	nat := strings.Index(w, "var ret = native.apply(this, arguments);")
	fin := strings.Index(w, "UT.finishZooms()")
	open := strings.Index(w, "popupOpen(this")
	if nat < 0 || fin < 0 || open < 0 {
		t.Fatalf("wrapper must finish zooms, run native, then open the motion; got: %s", w)
	}
	if fin > nat || open < nat {
		t.Errorf("wrapper order must be finishZooms -> native -> motion (native runs first and unchanged)")
	}
	if !strings.Contains(w, "return ret;") || strings.Count(w, "try {") < 2 {
		t.Errorf("wrapper must return native's value and guard the motion with try/catch, got: %s", w)
	}

	for _, want := range []string{
		"UT.popupOpened = function",
		"UT.popupClosed = function",
		// Closing: the dialog close EVENT (covers close(), Escape, form
		// method=dialog, requestClose), capture phase on document.
		"document.addEventListener('close', function",
		"UT.takeOrigin()",
		"UT.trackZoom(",
		"UT.motionOff()",
		"ResizeObserver",
		"'data-ut-closing'",
		"'inert'",
		"'aria-hidden'",
		"fill: 'none'",
		"cubic-bezier(.32, .72, 0, 1)",
		"--ut-zoom-small-ms",
		"opacity: 0.4",
		"Math.min(1, Math.max(0.1,",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("shared popup section must contain %q", want)
		}
	}
	if !regexp.MustCompile(`document\.addEventListener\('close', function \(e\) \{[\s\S]*?\}, true\);`).MatchString(b) {
		t.Errorf("the close listener must be capture phase on document (close does not bubble)")
	}
	if strings.Contains(b, "scaleX") || strings.Contains(b, "scaleY") || strings.Contains(b, "clip-path") || strings.Contains(b, "cloneNode") {
		t.Errorf("popup zoom must be one uniform scale on the SAME element: no scaleX/scaleY/clip-path/clone (ADR-0122 §1, §5)")
	}
	// Never a wrapper of .close(): ADR-0097's rule, never delay close().
	if strings.Contains(b, "prototype.close") || strings.Contains(b, "'close'].forEach") {
		t.Errorf("the close path must be the close EVENT, never a wrapper of .close() (ADR-0122 §5)")
	}
	// ADR-0122 §6: both motion entry points bail under Light/reduced motion
	// before any animate() or re-show.
	for _, fn := range []string{"function popupOpen(", "function popupClose("} {
		i := strings.Index(b, fn)
		if i < 0 {
			t.Fatalf("shared popup section has no %s", fn)
		}
		head := b[i:]
		if len(head) > 400 {
			head = head[:400]
		}
		if !strings.Contains(head, "if (UT.motionOff()) return;") {
			t.Errorf("%s must bail on UT.motionOff() first (ADR-0122 §6), got: %s", fn, head)
		}
	}
}

func TestAppCSSClosingPopupRule(t *testing.T) {
	css := readAppCSS(t)
	rule := extractBlock(t, css, "html [data-ut-closing] {")
	for _, want := range []string{
		"display: var(--ut-closing-display, block) !important",
		"position: fixed !important",
		"pointer-events: none !important",
		"margin: 0 !important",
		"var(--ut-closing-t)",
		"var(--ut-closing-is)",
		"var(--ut-closing-w)",
		"var(--ut-closing-h)",
	} {
		if !strings.Contains(rule, want) {
			t.Errorf("[data-ut-closing] rule must contain %q, got: %s", want, rule)
		}
	}
	// Above the rail (100) and the on-screen keyboard (1000).
	m := regexp.MustCompile(`z-index: (\d+) !important`).FindStringSubmatch(rule)
	if z, _ := strconv.Atoi(firstSub(m)); z <= 1000 {
		t.Errorf("[data-ut-closing] must sit above #osk (z-index 1000), got: %v", m)
	}
	// Logical properties only (RTL), never left/right.
	if regexp.MustCompile(`(^|[^-])(left|right)\s*:`).MatchString(rule) {
		t.Errorf("[data-ut-closing] must use logical properties, not left/right: %s", rule)
	}
	// ADR-0122 §6 CSS backstop: Light and reduced motion never paint a
	// closing popup.
	if !strings.Contains(css, "html.fx-light [data-ut-closing] { display: none !important; }") {
		t.Errorf("html.fx-light must hide [data-ut-closing] (ADR-0122 §6 backstop)")
	}
	rm := extractBlock(t, css, "@media (prefers-reduced-motion: reduce) {")
	if !strings.Contains(rm, "[data-ut-closing] { display: none !important; }") {
		t.Errorf("the reduced-motion block must hide [data-ut-closing] (ADR-0122 §6 backstop)")
	}
}

// ADR-0122 §5: a popup that is not a <dialog> calls the same two functions.
// The bug-report panel is the product's one non-dialog popup.
func TestBugreportPanelUsesSharedPopupMotion(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile("web/ui/partials/bugreport_panel.html")
	if err != nil {
		t.Fatalf("read bugreport_panel.html: %v", err)
	}
	src := string(b)
	for _, want := range []string{"UT.popupOpened(panel)", "UT.popupClosed(panel)"} {
		if !strings.Contains(src, want) {
			t.Errorf("bugreport_panel.html must call %s (ADR-0122 §5)", want)
		}
	}
}

var (
	blockCommentRE = regexp.MustCompile(`(?s)/\*.*?\*/`)
	// A // comment starts a line or follows whitespace or punctuation --
	// never a URL's "https://" (preceded by ':').
	lineCommentRE = regexp.MustCompile(`(?m)(^|[\s;{}(),])//.*$`)
)

// stripCodeComments drops /* */ (also {{/* */}}) and // comment text from
// JS/HTML/CSS source, so a guard counts code only.
func stripCodeComments(src string) string {
	src = blockCommentRE.ReplaceAllString(src, "")
	return lineCommentRE.ReplaceAllString(src, "$1")
}

func firstSub(m []string) string {
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// ut-docs#2944 review (major): the dialog `close` event is a queued task, so
// a close site that empties the dialog right after .close() hands the shared
// shrink an already-empty element -- a blank card shrinks into the tile. No
// close site may mutate a dialog (ut-docs#2972 extends this to the kiosk and
// to inline-actions' close-clear: the kiosk's clearing is the dialog's
// data-ut-clear-on-close, done by ut-motion.js after the shrink).
var closeThenEmptyRE = regexp.MustCompile(`(\.close\(\)|closeDialog\([^)]*\))[;,]?\s*[A-Za-z_.$()']*\.(innerHTML\s*=|textContent\s*=|innerText\s*=|replaceChildren\()`)

// The close-then-empty pattern catches every way of blanking the dialog.
func TestCloseThenEmptyPatternCoversAllForms(t *testing.T) {
	for _, bad := range []string{
		"dlg.close(); dlg.innerHTML = '';",
		"dlg.close(); dlg.textContent = '';",
		"dlg.close(); dlg.innerText = '';",
		"dlg.close(); dlg.replaceChildren();",
		"closeDialog(dlg); dlg.textContent = '';",
	} {
		if !closeThenEmptyRE.MatchString(bad) {
			t.Errorf("pattern must flag %q", bad)
		}
	}
	if closeThenEmptyRE.MatchString("dlg.close(); other.focus();") {
		t.Errorf("pattern must not flag an unrelated statement")
	}
}

func TestNoDialogIsEmptiedAtItsCloseSite(t *testing.T) {
	re := closeThenEmptyRE
	for p, src := range webFiles(t) {
		if loc := re.FindStringIndex(src); loc != nil {
			t.Errorf("%s empties a dialog right after .close() (%q) -- the close event is queued, so the shared shrink would show a blank frame (ADR-0122 §5)", p, src[loc[0]:loc[1]])
		}
	}
}

// ut-docs#2944 review: popupClose's backstops and the closing target rule.
func TestPopupCloseGuardsAndCloseTarget(t *testing.T) {
	b := popupBlock(t, readMotionJS(t))
	i := strings.Index(b, "function popupClose(")
	if i < 0 {
		t.Fatalf("no popupClose in the shared section")
	}
	pc := b[i:]
	if e := strings.Index(pc, "UT.popupOpened = function"); e > 0 {
		pc = pc[:e]
	}
	guard := strings.Index(pc, "if (!box || !el.isConnected || el.open === true) return;")
	empty := strings.Index(pc, "if (!el.childElementCount) return;")
	show := strings.Index(pc, "el.setAttribute('data-ut-closing', '')")
	if guard < 0 || empty < 0 || show < 0 || !(guard < empty && empty < show) {
		t.Errorf("popupClose must return on an empty element (no blank frame) right after its early-return guard, before re-showing it")
	}
	// A tap during a closing shrink hit-tests nothing moving (the element is
	// inert, pointer-events:none), so it must not arm the §7 re-dispatch.
	if !strings.Contains(pc, "UT.trackZoom(c.anim, { passive: true });") {
		t.Errorf("the closing shrink must be tracked as passive (no §7 click re-dispatch)")
	}
	// closeTarget: the live rect only when the source is connected,
	// rendered and on screen; otherwise the bottom centre -- never the
	// stale rect recorded at the tap (ADR-0122 §2/§5).
	j := strings.Index(b, "function closeTarget(")
	if j < 0 {
		t.Fatalf("no closeTarget in the shared section")
	}
	ct := b[j:]
	if e := strings.Index(ct, "function popupOpen("); e > 0 {
		ct = ct[:e]
	}
	if !strings.Contains(ct, "getClientRects().length") || strings.Contains(ct, "o.rect") {
		t.Errorf("closeTarget must use the live rect only when rendered and on screen, never the stale o.rect: %s", ct)
	}
}

// ut-docs#2987 / ADR-0123: the close shrink keeps popupOpen's easing and
// duration for the OPEN, but uses its own, slower duration and an
// ease-in-out curve for the CLOSE, and holds opacity at 1 for the first
// part of that motion so the owner sees the shrink before it fades (the
// popup was 2/3 shrunk and 2/3 transparent after 60ms under the old,
// shared open curve/duration).
func TestPopupCloseUsesCloseMsAndEase(t *testing.T) {
	b := popupBlock(t, readMotionJS(t))
	if !strings.Contains(b, "var POPUP_CLOSE_EASE = 'cubic-bezier(.4, 0, .6, 1)';") {
		t.Errorf("shared popup section must define POPUP_CLOSE_EASE next to POPUP_EASE (ADR-0123)")
	}
	if !strings.Contains(b, "function closeMs()") {
		t.Fatalf("shared popup section must define closeMs() next to smallMs() (ADR-0123)")
	}
	cm := b[strings.Index(b, "function closeMs()"):]
	if e := strings.Index(cm, "\n        }\n"); e > 0 {
		cm = cm[:e]
	}
	if !strings.Contains(cm, "--ut-zoom-close-ms") {
		t.Errorf("closeMs() must read --ut-zoom-close-ms, got: %s", cm)
	}
	if !strings.Contains(cm, "smallMs()") {
		t.Errorf("closeMs() must fall back to smallMs() when --ut-zoom-close-ms is unset/invalid, got: %s", cm)
	}

	i := strings.Index(b, "function popupClose(")
	if i < 0 {
		t.Fatalf("no popupClose in the shared section")
	}
	pc := b[i:]
	if e := strings.Index(pc, "UT.popupOpened = function"); e > 0 {
		pc = pc[:e]
	}
	if strings.Contains(pc, "smallMs()") {
		t.Errorf("popupClose must use closeMs(), not smallMs() (ADR-0123) -- got: %s", pc)
	}
	if !strings.Contains(pc, "var ms = closeMs();") {
		t.Errorf("popupClose must set ms from closeMs(), got: %s", pc)
	}
	if strings.Contains(pc, "easing: POPUP_EASE") {
		t.Errorf("popupClose must not animate with the open's POPUP_EASE (ADR-0123) -- got: %s", pc)
	}
	if !strings.Contains(pc, "easing: POPUP_CLOSE_EASE") {
		t.Errorf("popupClose must animate with POPUP_CLOSE_EASE, got: %s", pc)
	}
	if !strings.Contains(pc, "ms + 250") {
		t.Errorf("popupClose's backstop timer must stay ms + 250 (now closeMs()'s ms), got: %s", pc)
	}
	// Opacity holds at 1 for the first 55% of the eased motion (the middle
	// keyframe has no transform: WAAPI interpolates it between the ends),
	// then fades to 0 alongside the shrink's last part.
	if !regexp.MustCompile(`\{\s*transform:\s*'none',\s*opacity:\s*1\s*\}\s*,\s*\{\s*opacity:\s*1,\s*offset:\s*0\.55\s*\}\s*,\s*\{\s*transform:\s*zoomFrom\(`).MatchString(pc) {
		t.Errorf("popupClose's keyframes must hold opacity 1 to offset 0.55 before fading with the shrink (ADR-0123), got: %s", pc)
	}
	if !strings.Contains(pc, "fill: 'none'") {
		t.Errorf("popupClose's animate() must keep fill: 'none', got: %s", pc)
	}
}

// ADR-0122 §7: UT.finishZooms() reports only NON-passive zooms, so a
// passive one (the closing shrink) never arms the click re-dispatch.
func TestFinishZoomsIgnoresPassiveForReDispatch(t *testing.T) {
	html := readMotionJS(t)
	i := strings.Index(html, "UT.trackZoom = function (anim, opts)")
	if i < 0 {
		t.Fatalf("UT.trackZoom must take (anim, opts) with opts.passive")
	}
	j := strings.Index(html[i:], "var activeVT")
	if j < 0 {
		t.Fatalf("trackZoom/finishZooms block not found")
	}
	blk := html[i : i+j]
	for _, want := range []string{"opts.passive", "passive"} {
		if !strings.Contains(blk, want) {
			t.Errorf("trackZoom/finishZooms must handle %q", want)
		}
	}
}

// The .animate( counter must not be fooled by comment text (a comment that
// mentions .animate( must not fail CI), while code stays counted exactly.
func TestStripCodeComments(t *testing.T) {
	src := "a.animate(x); // was b.animate(y)\n" +
		"/* old: c.animate(z) */ d.animate(w);\n" +
		"{{/* e.animate( */}}\n" +
		"<a href=\"https://x.test/\">f</a> g.animate(v);\n" +
		"    // h.animate(\n"
	if n := strings.Count(stripCodeComments(src), ".animate("); n != 3 {
		t.Errorf("want 3 code .animate( calls after stripping comments, got %d: %q", n, stripCodeComments(src))
	}
}

// ut-docs#2972: the standalone kiosk page hosts a <dialog> too, so it loads
// the SAME motion file, synchronously, first in <head> (the wrapper must be
// installed before htmx or inline-actions.js can open anything).
func TestStandaloneDialogPagesLoadSharedMotion(t *testing.T) {
	files := webFiles(t)
	tag := regexp.MustCompile(`<script src="/public/ut-motion\.js\?v=\{\{ assetv "public/ut-motion\.js" \}\}"></script>`)
	checked := 0
	for p, src := range files {
		base := p == "web/ui/layouts/base.html"
		page := strings.HasPrefix(p, "web/ui/pages/") && strings.Contains(src, "<!DOCTYPE") && strings.Contains(src, "<dialog")
		if !base && !page {
			continue
		}
		checked++
		if n := len(tag.FindAllString(src, -1)); n != 1 {
			t.Errorf("%s must load /public/ut-motion.js exactly once (sync, no defer/async), found %d", p, n)
			continue
		}
		head := src
		if e := strings.Index(head, "</head>"); e > 0 {
			head = head[:e]
		}
		at := tag.FindStringIndex(head)
		if at == nil {
			t.Errorf("%s: ut-motion.js must be in <head>", p)
			continue
		}
		if i := strings.Index(src, "<script"); i != at[0] && !base {
			t.Errorf("%s: ut-motion.js must be the first <script> in the document", p)
		}
		if base && strings.Index(src, "<script") != at[0] {
			t.Errorf("base.html: ut-motion.js must be the first <script> in the document")
		}
	}
	if checked < 2 {
		t.Errorf("expected base.html and at least one standalone dialog page, checked %d", checked)
	}
	if !strings.Contains(files["web/ui/pages/self_order_shop.html"], "<dialog") {
		t.Errorf("self_order_shop.html no longer hosts the kiosk dialog? update this guard")
	}
}

// ut-docs#2972: the kiosk clears its dialog's markup AFTER the closing
// shrink, declaratively (data-ut-clear-on-close), never at the close site.
func TestClearOnCloseRunsAfterShrink(t *testing.T) {
	files := webFiles(t)
	js := files["web/public/ut-motion.js"]
	if js == "" {
		t.Fatalf("web/public/ut-motion.js is missing")
	}
	if !strings.Contains(files["web/ui/pages/self_order_shop.html"], `<dialog id="selforder-modal" class="modifier-modal" data-ut-clear-on-close>`) {
		t.Errorf("#selforder-modal must carry data-ut-clear-on-close")
	}
	ia := files["web/public/inline-actions.js"]
	i := strings.Index(ia, "'close-clear'")
	if i < 0 {
		t.Fatalf("inline-actions.js lost the close-clear action")
	}
	ca := ia[i:]
	if e := strings.Index(ca, "\n    },"); e > 0 {
		ca = ca[:e]
	}
	if strings.Contains(stripCodeComments(ca), "innerHTML") {
		t.Errorf("close-clear must not empty the dialog itself (the shared motion does, after the shrink): %s", ca)
	}
	if strings.Count(js, "data-ut-clear-on-close") < 1 {
		t.Fatalf("ut-motion.js must honour data-ut-clear-on-close")
	}
	b := popupBlock(t, js)
	pc := b[strings.Index(b, "function popupClose("):]
	if e := strings.Index(pc, "UT.popupOpened = function"); e > 0 {
		pc = pc[:e]
	}
	di := strings.Index(pc, "var done = function () {")
	if di < 0 {
		t.Fatalf("popupClose has no done callback")
	}
	done := pc[di:]
	if e := strings.Index(done, "};"); e > 0 {
		done = done[:e]
	}
	end := strings.Index(done, "endClosing(el);")
	clr := strings.Index(done, "clearKids")
	if end < 0 || clr < 0 || clr < end || !strings.Contains(done, "!el.open") {
		t.Errorf("popupClose's done must clear the recorded clearKids only AFTER endClosing(el) and only while !el.open, got: %s", done)
	}
	pcl := b[strings.Index(b, "UT.popupClosed = function"):]
	if e := strings.Index(pcl, "};"); e > 0 {
		pcl = pcl[:e]
	}
	if !strings.Contains(pcl, "data-ut-clear-on-close") || !strings.Contains(pcl, "clearKids") {
		t.Errorf("UT.popupClosed must record clearKids for a data-ut-clear-on-close dialog, got: %s", pcl)
	}
	w := b[strings.Index(b, "['showModal', 'show'].forEach"):]
	if strings.Contains(w, "clearKids") || strings.Contains(w, "data-ut-clear-on-close") {
		t.Errorf("the open wrapper must never clear content")
	}
}

// startTagRE matches every HTML start tag (attribute text included, across
// lines); Go-template actions inside a tag are kept as written.
var startTagRE = regexp.MustCompile(`(?s)<([a-zA-Z][a-zA-Z0-9-]*)\b((?:[^>{]|\{\{.*?\}\})*)>`)

// nonDialogOverlays lists the start tags under web/ui that are a popup but not
// a <dialog>: role="dialog", or the camera overlay class. Fixtures may be fed
// in by the guard's own test.
func nonDialogOverlays(files map[string]string) []string {
	var bad []string
	for p, src := range files {
		if !strings.HasPrefix(p, "web/ui/") {
			continue
		}
		for _, m := range startTagRE.FindAllStringSubmatch(src, -1) {
			tag, attrs := strings.ToLower(m[1]), m[2]
			if tag == "dialog" {
				continue
			}
			isOverlay := strings.Contains(attrs, `role="dialog"`) || strings.Contains(attrs, "ai-identify-overlay")
			if isOverlay && !regexp.MustCompile(`\sdata-ut-overlay(\s|=|$)`).MatchString(" "+attrs+" ") {
				id := regexp.MustCompile(`id="([^"]*)"`).FindStringSubmatch(attrs)
				name := tag
				if id != nil {
					name += "#" + id[1]
				}
				bad = append(bad, p+": <"+name+">")
			}
		}
	}
	return bad
}

// ut-docs#7449 (ADR-0122 §5): every popup that is not a <dialog> (the five
// camera/secret scanners and #plugin-overlay) carries data-ut-overlay, the
// hook ut-motion.js's one observer keys off while the extended zoom is on --
// a new overlay that forgets it would silently ship without motion.
func TestNonDialogOverlaysCarryZoomHook(t *testing.T) {
	files := webFiles(t)
	if bad := nonDialogOverlays(files); len(bad) > 0 {
		t.Errorf("non-<dialog> popups without data-ut-overlay: %v", bad)
	}
	// With a planted fixture the guard fails (it can fail).
	planted := map[string]string{"web/ui/pages/x.html": `<div id="boom" class="ai-identify-overlay" hidden>`}
	if bad := nonDialogOverlays(planted); len(bad) != 1 {
		t.Errorf("guard missed a planted overlay without data-ut-overlay: %v", bad)
	}
	planted = map[string]string{"web/ui/pages/x.html": `<section id="ok" role="dialog" data-ut-overlay hidden>`}
	if bad := nonDialogOverlays(planted); len(bad) != 0 {
		t.Errorf("guard flagged an overlay that carries the hook: %v", bad)
	}
}

// Every page that carries a data-ut-overlay loads ut-motion.js (base.html's
// head asset list covers base pages; a standalone page such as setup.html
// must load it itself, inside {{ if zoomext }} so it stays byte-identical
// while the switch is off), and ut-motion.js installs the observer once.
func TestOverlayPagesLoadMotionJS(t *testing.T) {
	files := webFiles(t)
	if n := strings.Count(files["web/public/ut-motion.js"], "attributeFilter: ['hidden'], attributeOldValue: true"); n != 1 {
		t.Errorf("ut-motion.js must install the data-ut-overlay observer exactly once, found %d", n)
	}
	if !strings.Contains(files["web/public/ut-motion.js"], "UT.zoomExtOn()") {
		t.Errorf("ut-motion.js observer is not gated by UT.zoomExtOn()")
	}
	for p, src := range files {
		if !strings.HasPrefix(p, "web/ui/pages/") || !strings.Contains(src, "data-ut-overlay") {
			continue
		}
		if strings.Contains(src, `{{ define "`) && !strings.Contains(src, "<html") {
			continue // a fragment rendered inside base.html
		}
		if strings.Contains(src, "<html") && !strings.Contains(src, "ut-motion.js") {
			t.Errorf("%s is a standalone page with a data-ut-overlay but does not load ut-motion.js", p)
		}
		if strings.Contains(src, "<html") && !strings.Contains(src, `{{ if zoomext }} data-zoom-ext="on"{{ end }}`) {
			t.Errorf("%s is a standalone page with a data-ut-overlay but does not render data-zoom-ext", p)
		}
	}
}
