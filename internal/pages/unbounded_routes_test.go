package pages

import (
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// ut-docs#5456: web/public/app.js bounds every user-initiated htmx request
// with a 30 s client timeout (ut-docs#5404) except the paths listed in
// UT_UNBOUNDED_PATHS (+ the /pairing-restart suffix). A long-running Go
// route missing from that list shows "may not have been done" while the
// server is still working. The Go tables below are the authoritative
// declaration; TestUnboundedRoutesMatchAppJS reads the JS list at test time
// (never duplicated here) and keeps the two paired.

// unboundedRoutes: handlers that legitimately run past the client timeout.
// pattern is the exact mux pattern string. Each needs a matching prefix in
// UT_UNBOUNDED_PATHS (web/public/app.js) and vice versa.
var unboundedRoutes = []struct{ pattern, why string }{
	{"POST /api/backup/now", "writes a full database backup copy"},
	{"POST /api/backup/save-copy/{name}", "copies a backup to the chosen location"},
	{"POST /api/backup/restore", "replaces the live database from a backup"},
	{"POST /api/backup/upload", "uploads and validates a backup file"},
	{"POST /api/backup/restart-now", "the till restarts itself"},
	{"POST /api/import", "catalogue import of an arbitrary size"},
	{"POST /api/import/sample-data", "seeds a whole sample catalogue"},
	{"POST /api/import/from-file", "catalogue import of an arbitrary size"},
	{"POST /api/import/from-system", "catalogue import from another POS, arbitrary size"},
	{"POST /api/import/photos", "bulk photo import: hundreds of images read or downloaded one by one (ut-docs#6527)"},
	{"POST /api/catalog/export-save", "writes the whole catalogue to disk"},
	{"POST /api/update/apply", "downloads, verifies and applies a self-update, then restarts"},
	{"POST /api/setup/update-apply", "same as /api/update/apply, from the setup wizard"},
	{"POST /api/fiscal/device/export", "reads the whole signature log off the card and verifies it, held in maintenance until done; a full card can take minutes (ut-docs#7349)"},
	{"POST /api/pay/legs/resolve", "a tap row asks the payment broker (status, cancel, status: up to about 45 s) before it settles (ut-docs#7025)"},
	{"POST /api/pay/legs/check", "asks the payment provider (up to 10 s) and may send the payment back (30 s) (ut-docs#6577)"},
	{"POST /manager/pay/tap/resolve", "the sale screen's tap resolve asks the payment broker (status, cancel, status: up to about 45 s) then the native release (15 s), and returns earlier split-tender legs, before it settles (ut-docs#7029)"},
	{"POST /pay/tap/check", "the sale screen's Check / Cancel this payment asks the payment broker (status, cancel, status, cancel, status: up to about 75 s) before it settles (ut-docs#7029 review)"},
	{"POST /api/pay/attempts/attention/resolve", "same broker ask as the tap resolve (status, cancel, status, native release) before it settles (ut-docs#7029)"},
	{"/api/pos/tender", "payment gate waits on a card terminal; plugins.paymentGateTimeout is 30 s (wasm_runtime.go)"},
	{"POST /api/refund", "payment gate waits on a card terminal / fiscal device"},
	{"POST /api/refund/by-hand", "records the return, which waits on the fiscal device (ut-docs#8978)"},
	{"POST /api/shifts/open", "tells the signing service about the drawer, up to 30 s behind a day closing (ut-docs#9002)"},
	{"POST /api/shifts/close", "as above, for the difference and then the skim: up to 60 s"},
	{"POST /api/shifts/adjustment", "as above; the cash is booked already, so a client abort would have it entered twice"},
	{"POST /api/shifts/pfandrueckgabe", "as above"},
	{"POST /api/self-order/checkout", "payment gate waits on a card terminal / fiscal device"},
	{"POST /api/sync/join", "backs up and replaces this till's data behind a 60 s LAN client"},
	{"POST /api/setup/join", "same as /api/sync/join, from the setup wizard"},
	{"POST /api/sync/pairing-restart", "the till restarts itself"},
	{"POST /api/setup/pairing-restart", "the till restarts itself"},
}

// timedOnPurpose: routes the keyword scan (check d) flags that were reviewed
// and are fine to time out client-side. Reason each.
var timedOnPurpose = map[string]string{
	"POST /api/catalog/tax-codes/apply-starter-rates":   "one small transaction over at most 3 tax codes and the sample items (ADR-0275)",
	"POST /api/data/import":                             "multipart upload: already never timed by the multipart rule",
	"POST /api/vouchers/import":                         "multipart upload: already never timed by the multipart rule",
	"POST /api/plugins/import-from-file":                "sent with fetch(), not htmx",
	"POST /api/power/restart":                           "sent with fetch(), not htmx; answers before the restart starts (power_api.go)",
	"POST /api/power/update":                            "sent with fetch(), not htmx; answers at once, the download runs in the background (power_update.go, powerUpdateStart) and the panel polls its state",
	"POST /api/data/reset-archives/{id}/restore":        "goes through utPostWithElevation; tracked on ut-docs#5445/#5454",
	"POST /api/settings/menu/restore":                   "plain form post, fast",
	"POST /api/settings/menu/tile-hide":                 "plain form post, fast",
	"POST /api/settings/menu/tile-show":                 "plain form post, fast",
	"POST /api/sync/catalog/apply":                      "till-to-till sync, not a browser request",
	"POST /api/sync/settings/apply":                     "till-to-till sync, not a browser request",
	"POST /api/sync/users/apply":                        "till-to-till sync, not a browser request",
	"POST /ui/join-notice/dismiss":                      "dismisses a banner, fast",
	"POST /plugins/restored-secrets/dismiss":            "dismisses a banner, fast",
	"POST /plugins/change-notices/dismiss":              "dismisses a banner, fast",
	"POST /api/settings/catalog-import-barcode-default": "stores a setting, fast",
	"/v1/install/bundles/import":                        "local marketplace stub for the plugin store, called with fetch()",
	// Review of ut-docs#5456 (F1): export|upload|restart|install|update keywords.
	"POST /api/data/export":                      "sent with fetch(), not htmx",
	"POST /api/reports/archive/export":           "goes through utPostWithElevation; tracked on ut-docs#5445/#5454",
	"POST /api/plugins/install-from-marketplace": "no browser caller (my./smoke tooling); not sent by htmx",
	"POST /api/plugins/store/download":           "sent with fetch() (plugins_store_detail.html), not htmx",
	"POST /api/plugins/store/install":            "sent with fetch() (plugins_store_detail.html), not htmx",
	"POST /api/plugins/{id}/update":              "sent with fetch() via act() (plugins.html), not htmx",
	"POST /api/update/android-install":           "sent with fetch() (android-update.js), not htmx",
	"POST /api/update/stop":                      "waits at most updateStopWait (5 s)",
	"POST /api/setup/update-stop":                "waits at most updateStopWait (5 s)",
	"POST /api/update/check":                     "server bounds the release check at 10 s (updates.CheckNow)",
	"POST /api/update/skip-window":               "one settings write",
	"POST /api/setup/update-check":               "hx-trigger=load, not a user event: never timed",
	"POST /api/tills/{id}/update-now":            "only queues the request on the fleet link, fast",
	"POST /api/settings/update-schedule":         "stores a setting, fast",
	"POST /api/catalog/tax-codes/update":         "saves one row, fast",
	"POST /api/catalog/option-set-value/update":  "saves one row, fast",
	"/api/catalog/item/update":                   "saves one item via htmx.ajax (not a user event), fast",
	"/v1/install/bundles/export":                 "local marketplace stub for the plugin store, called with fetch()",
	"/v1/install/intents":                        "local marketplace stub for the plugin store, called with fetch()",
	"/v1/install/status":                         "local marketplace stub for the plugin store, called with fetch()",
}

// alsoExempted: non-GET routes a UT_UNBOUNDED_PATHS prefix exempts as a side
// effect although they are not long-running (check c2). Keep it tiny; a new
// entry means the JS prefix is broader than it should be.
var alsoExempted = map[string]string{
	"POST /api/refund/preview":       "read-only total recompute on qty input; harmless untimed (BA, ut-docs#5456)",
	"POST /api/backup/delete":        "removes one file; instant, harmless untimed (ut-docs#3092)",
	"POST /api/backup/retention":     "saves one setting and deletes old files; instant, harmless untimed (ut-docs#3092)",
	"POST /api/backup/copied/{name}": "records that a backup was copied out to the device; one small write, instant, harmless untimed (ut-docs#5619)",
}

var (
	unboundedListRe  = regexp.MustCompile(`(?s)var UT_UNBOUNDED_PATHS\s*=\s*\[(.*?)\];`)
	singleQuotedRe   = regexp.MustCompile(`'([^']*)'`)
	registeredRe     = regexp.MustCompile(`Handle(?:Func)?\("([^"]+)"`)
	longRunningKeyRe = regexp.MustCompile(`(?i)/(backup|restore|import|export|upload|join|apply|update|install|restart|tender|refund|checkout)`)
)

const pairingRestartMarker = `/\/pairing-restart$/.test(path)`

// unboundedPrefixes returns the single-quoted entries of
// `var UT_UNBOUNDED_PATHS = [...];` in js (already comment-stripped);
// found is false when the list itself is missing.
func unboundedPrefixes(js string) (prefixes []string, found bool) {
	m := unboundedListRe.FindStringSubmatch(js)
	if m == nil {
		return nil, false
	}
	for _, q := range singleQuotedRe.FindAllStringSubmatch(m[1], -1) {
		prefixes = append(prefixes, q[1])
	}
	return prefixes, true
}

// registeredPatterns returns the Handle/HandleFunc pattern strings in one Go
// source file, ignoring any that sit in a comment (ut-docs#5465).
func registeredPatterns(src []byte) []string {
	var out []string
	for _, r := range registeredRe.FindAllSubmatch(stripGoComments(src), -1) {
		out = append(out, string(r[1]))
	}
	return out
}

// blankRange overwrites b[i:j] with spaces, keeping newlines so offsets and
// line numbers stay put.
func blankRange(b []byte, i, j int) {
	for k := i; k < j && k < len(b); k++ {
		if b[k] != '\n' {
			b[k] = ' '
		}
	}
}

// commentEnd returns the offset just past the comment starting at src[i]
// ("//" up to the newline, "/*" through "*/", or EOF if unterminated).
func commentEnd(src []byte, i int) int {
	if src[i+1] == '/' {
		for j := i; j < len(src); j++ {
			if src[j] == '\n' {
				return j
			}
		}
		return len(src)
	}
	for j := i + 2; j+1 < len(src); j++ {
		if src[j] == '*' && src[j+1] == '/' {
			return j + 2
		}
	}
	return len(src)
}

// stripGoComments blanks every Go comment, using go/scanner so "//" inside
// a string literal is left alone.
func stripGoComments(src []byte) []byte {
	out := append([]byte(nil), src...)
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, src, nil, scanner.ScanComments)
	for {
		pos, tok, _ := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok == token.COMMENT {
			off := file.Offset(pos)
			blankRange(out, off, commentEnd(src, off))
		}
	}
}

// jsRegexKeywords: after these words a "/" opens a regex literal, not a
// division.
var jsRegexKeywords = map[string]bool{
	"return": true, "typeof": true, "case": true, "do": true, "else": true,
	"in": true, "of": true, "new": true, "delete": true, "void": true,
	"throw": true, "instanceof": true, "yield": true, "await": true,
}

func isJSIdent(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// stripJSComments blanks // and /* */ comments in JavaScript source. It
// skips string, template and regex literals so their "//" survives. It is
// a small lexer, enough for app.js, not a full parser: a "/" opens a regex
// when the previous token cannot end an expression. A misread fails open:
// a comment stays visible (the pre-#5465 behaviour), code is never blanked.
func stripJSComments(src string) string {
	b := []byte(src)
	out := append([]byte(nil), b...)
	var prev byte  // last significant character outside comments
	prevWord := "" // identifier ending at prev, if any
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c == '/' && i+1 < len(b) && (b[i+1] == '/' || b[i+1] == '*'):
			j := commentEnd(b, i)
			blankRange(out, i, j)
			i = j
			continue
		case c == '\'' || c == '"' || c == '`':
			j := i + 1
			// a quote string ends at a newline even unterminated; only a
			// template spans lines (review of ut-docs#5465).
			for j < len(b) && b[j] != c && (c == '`' || b[j] != '\n') {
				if b[j] == '\\' {
					j++
				}
				j++
			}
			i, prev, prevWord = j+1, c, ""
			continue
		case c == '/' && (prev == 0 || strings.IndexByte("(,=:[!&|?{};+-*%<>~^", prev) >= 0 || jsRegexKeywords[prevWord]):
			j, inClass := i+1, false
			for j < len(b) && b[j] != '\n' {
				if b[j] == '\\' {
					j += 2
					continue
				}
				if b[j] == '[' {
					inClass = true
				} else if b[j] == ']' {
					inClass = false
				} else if b[j] == '/' && !inClass {
					break
				}
				j++
			}
			i, prev, prevWord = j+1, '/', ""
			continue
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
			continue
		case isJSIdent(c):
			j := i
			for j < len(b) && isJSIdent(b[j]) {
				j++
			}
			prevWord, prev, i = src[i:j], b[j-1], j
			continue
		}
		prev, prevWord = c, ""
		i++
	}
	return string(out)
}

func routePath(pattern string) string {
	if i := strings.Index(pattern, " "); i >= 0 {
		return pattern[i+1:]
	}
	return pattern
}

func routeMethod(pattern string) string {
	if i := strings.Index(pattern, " "); i >= 0 {
		return pattern[:i]
	}
	return ""
}

// mutating: anything but GET/HEAD; a method-less pattern serves every method.
func mutating(pattern string) bool {
	m := routeMethod(pattern)
	return m != "GET" && m != "HEAD"
}

func TestUnboundedRoutesMatchAppJS(t *testing.T) {
	root := "." // TestMain chdirs to the repo root
	const jsFile = "web/public/app.js"

	src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(jsFile)))
	if err != nil {
		t.Fatalf("read %s: %v", jsFile, err)
	}
	// ut-docs#5465: match code only, so a copy of the list or the marker in
	// a comment cannot stand in for the real check.
	js := stripJSComments(string(src))
	prefixes, found := unboundedPrefixes(js)
	if !found {
		t.Fatalf("`var UT_UNBOUNDED_PATHS = [...];` not found in %s: keep this test pointed at the list (internal/pages/unbounded_routes_test.go)", jsFile)
	}
	if len(prefixes) == 0 {
		t.Fatalf("UT_UNBOUNDED_PATHS in %s has no single-quoted entries: keep this test pointed at the list", jsFile)
	}
	if !strings.Contains(js, pairingRestartMarker) {
		t.Fatalf("%s no longer contains %s in utIsUnboundedPath: keep this test pointed at the pairing-restart rule (internal/pages/unbounded_routes_test.go)", jsFile, pairingRestartMarker)
	}

	covered := func(path string) bool {
		for _, p := range prefixes {
			if strings.HasPrefix(path, p) {
				return true
			}
		}
		return strings.HasSuffix(path, "/pairing-restart")
	}

	// Registered mux patterns, from non-test Go files under internal/.
	registered := map[string]bool{}
	internal := filepath.Join(root, "internal")
	err = filepath.WalkDir(internal, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".claude" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		for _, r := range registeredPatterns(b) {
			registered[r] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan internal/: %v", err)
	}

	// e. the scanner itself works.
	for _, must := range []string{"/api/pos/tender", "POST /api/backup/now"} {
		if !registered[must] {
			t.Fatalf("route scanner did not find %q under internal/: the Handle/HandleFunc regexp in unbounded_routes_test.go is broken", must)
		}
	}

	declared := map[string]bool{}
	for _, r := range unboundedRoutes {
		declared[r.pattern] = true
		// a. still registered.
		if !registered[r.pattern] {
			t.Errorf("stale Go entry %q in unboundedRoutes: no such route is registered under internal/ (removed or renamed?); update or delete the entry in internal/pages/unbounded_routes_test.go, and the matching prefix in UT_UNBOUNDED_PATHS (%s)", r.pattern, jsFile)
		}
		// b. client side knows it.
		if !covered(routePath(r.pattern)) {
			t.Errorf("%s is declared long-running (%s) but %s does not exempt it: add a prefix for %s to UT_UNBOUNDED_PATHS in %s, or mark the trigger data-ut-no-timeout and drop it from unboundedRoutes", r.pattern, r.why, jsFile, routePath(r.pattern), jsFile)
		}
	}

	// c. every JS prefix covers a declared route.
	for _, p := range prefixes {
		hit := false
		for _, r := range unboundedRoutes {
			if strings.HasPrefix(routePath(r.pattern), p) {
				hit = true
				break
			}
		}
		if !hit {
			t.Errorf("UT_UNBOUNDED_PATHS entry %q in %s matches no declared long-running route: declare the route in unboundedRoutes (with why) in internal/pages/unbounded_routes_test.go, or remove the entry", p, jsFile)
		}
	}

	// c2. no JS prefix is broader than the declared routes (an entry like
	// '/api/' would un-time every action under it).
	var regSorted []string
	for p := range registered {
		regSorted = append(regSorted, p)
	}
	sort.Strings(regSorted)
	for _, p := range prefixes {
		var extra []string
		for _, pat := range regSorted {
			if !mutating(pat) || !strings.HasPrefix(routePath(pat), p) || declared[pat] {
				continue
			}
			if _, ok := alsoExempted[pat]; ok {
				continue
			}
			extra = append(extra, pat)
		}
		if len(extra) > 0 {
			shown := extra
			if len(shown) > 5 {
				shown = shown[:5]
			}
			t.Errorf("UT_UNBOUNDED_PATHS entry %q in %s also exempts %d route(s) not declared long-running (%s): narrow the prefix, declare each route in unboundedRoutes, or (if harmless) list it in alsoExempted with a reason (internal/pages/unbounded_routes_test.go)", p, jsFile, len(extra), strings.Join(shown, ", "))
		}
	}

	// d. keyword net for new slow-looking routes.
	for _, pat := range regSorted {
		if !mutating(pat) {
			continue
		}
		path := routePath(pat)
		if !longRunningKeyRe.MatchString(path) || declared[pat] || covered(path) {
			continue
		}
		if _, ok := timedOnPurpose[pat]; ok {
			continue
		}
		t.Errorf("new long-running-looking route %q: if it can outlast 30 s, add it to unboundedRoutes and its prefix to UT_UNBOUNDED_PATHS in %s; if timing it is fine, add it to timedOnPurpose with a reason (both in internal/pages/unbounded_routes_test.go)", pat, jsFile)
	}
	for pat := range timedOnPurpose {
		if !registered[pat] {
			t.Errorf("stale timedOnPurpose entry %q: no such route is registered; delete it from internal/pages/unbounded_routes_test.go", pat)
		}
	}
	for pat := range alsoExempted {
		if !registered[pat] {
			t.Errorf("stale alsoExempted entry %q: no such route is registered; delete it from internal/pages/unbounded_routes_test.go", pat)
		}
	}
}

// ut-docs#5465: the checks above match code only. A copy of the
// pairing-restart rule, a list entry or a route in a comment must not count.
func TestUnboundedRoutesIgnoreComments(t *testing.T) {
	t.Run("pairing-restart marker only in a comment", func(t *testing.T) {
		for _, js := range []string{
			"function f(path) {\n  // if (" + pairingRestartMarker + ") return true;\n  return false;\n}\n",
			"function f(path) {\n  /* if (" + pairingRestartMarker + ") return true; */\n  return false;\n}\n",
			"function f(path) {\n  /*\n   * if (" + pairingRestartMarker + ") return true;\n   */\n  return false;\n}\n",
		} {
			if strings.Contains(stripJSComments(js), pairingRestartMarker) {
				t.Errorf("marker in a comment still counted:\n%s", js)
			}
		}
	})
	t.Run("pairing-restart marker in code", func(t *testing.T) {
		js := "function f(path) {\n  if (" + pairingRestartMarker + ") return true; // till restarts\n  return false;\n}\n"
		if !strings.Contains(stripJSComments(js), pairingRestartMarker) {
			t.Errorf("real marker lost by stripJSComments:\n%s", stripJSComments(js))
		}
	})
	t.Run("commented-out list entry", func(t *testing.T) {
		js := "var UT_UNBOUNDED_PATHS = ['/api/a', // '/api/old',\n  /* '/api/older', */ '/api/b'];\n"
		got, found := unboundedPrefixes(stripJSComments(js))
		if !found || strings.Join(got, ",") != "/api/a,/api/b" {
			t.Errorf("prefixes = %q (found %v), want [/api/a /api/b]", got, found)
		}
	})
	t.Run("list only in a comment", func(t *testing.T) {
		js := "// var UT_UNBOUNDED_PATHS = ['/api/a'];\nvar other = 1;\n"
		if _, found := unboundedPrefixes(stripJSComments(js)); found {
			t.Errorf("a commented-out UT_UNBOUNDED_PATHS was found")
		}
	})
	t.Run("JS literals keep their slashes", func(t *testing.T) {
		js := "var u = 'http://x/y'; var v = \"a//b\"; var w = `c//d`;\n" +
			"if (/\\/\\//.test(p)) x = a / b / c; var r = /[/]/; // gone\n" +
			"function g() { return /\\/pairing-restart$/.test(p); }\n"
		got := stripJSComments(js)
		for _, keep := range []string{"'http://x/y'", "\"a//b\"", "`c//d`", "/\\/\\//.test(p)", "a / b / c", "/[/]/", "return /\\/pairing-restart$/"} {
			if !strings.Contains(got, keep) {
				t.Errorf("stripJSComments dropped %s:\n%s", keep, got)
			}
		}
		if strings.Contains(got, "gone") {
			t.Errorf("trailing comment survived:\n%s", got)
		}
		if strings.Count(got, "\n") != strings.Count(js, "\n") {
			t.Errorf("line count changed")
		}
	})
	t.Run("stray quote does not hide a later comment", func(t *testing.T) {
		js := "var s = 'unterminated;\n// if (" + pairingRestartMarker + ") return true;\n"
		if strings.Contains(stripJSComments(js), pairingRestartMarker) {
			t.Errorf("comment after an unterminated string still counted")
		}
	})
	t.Run("Go routes in comments", func(t *testing.T) {
		src := []byte("package x\n\n" +
			"// mux.HandleFunc(\"POST /api/commented\", h)\n" +
			"/* mux.Handle(\"POST /api/block\", h) */\n" +
			"func reg() {\n\tmux.HandleFunc(\"POST /api/real\", h) // mux.Handle(\"/api/trailing\", h)\n" +
			"\tmux.Handle(\"/api/url//path\", h)\n}\n")
		got := strings.Join(registeredPatterns(src), ",")
		if got != "POST /api/real,/api/url//path" {
			t.Errorf("registeredPatterns = %q, want only the two live routes", got)
		}
	})
}
