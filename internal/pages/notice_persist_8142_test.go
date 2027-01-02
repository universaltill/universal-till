package pages

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// ut-docs#8142: app.js scheduleToastDismiss() removes every non-error,
// non-[data-reusable], .pos-notice after ~2.5 s. A notice that is
// page state (the page's current condition, which the operator must be able to
// read) must opt out with data-persist. This test classifies every
// server-rendered notice under web/ui (TestGoRenderedNotices_Classified_8142 does the same for Go-rendered ones in internal/): a new one fails until someone decides
// "toast" or "page state", so page state cannot silently become a toast.

var (
	reNoticeTag = regexp.MustCompile(`(?s)<div[^>]*class="pos-notice[^>]*>`)
	reNoticeID  = regexp.MustCompile(`data-testid="([^"{]+)"`)
	reNoticeID2 = regexp.MustCompile(`\sid="([^"{]+)"`)
)

var (
	reNoticeClass   = regexp.MustCompile(`class="([^"]*)"`)
	reNoticeErrCls  = regexp.MustCompile(`\b(error|critical)\b`)
	reNoticeReusbl  = regexp.MustCompile(`\sdata-reusable[\s>=]`)
	reNoticePersist = regexp.MustCompile(`\sdata-persist[\s>=]`)
	reNoticeHidden  = regexp.MustCompile(`\shidden[\s>]`)
)

// noticeTags returns the server-rendered notice tags of one template that are
// not exempt, keyed "<rel path>#<id|testid>". Errors/criticals and visible
// [data-reusable] slots never auto-dismiss, so are skipped. A hidden notice
// is skipped only when it is data-reusable or data-persist (a hidden toast
// would be removed by the next htmx swap, so it must be classified). A notice
// with neither an id nor a data-testid is reported under an "unnamed" key so
// the test fails until it gets one.
func noticeTags(rel, src string) map[string]string {
	out := map[string]string{}
	src = blankSpans(blankSpans(src, reTplComment), reHTMLComment)
	for i, tag := range reNoticeTag.FindAllString(src, -1) {
		if cls := reNoticeClass.FindStringSubmatch(tag); cls != nil && reNoticeErrCls.MatchString(cls[1]) {
			continue
		}
		reusable := reNoticeReusbl.MatchString(tag)
		if reusable || (reNoticeHidden.MatchString(tag) && reNoticePersist.MatchString(tag)) {
			continue
		}
		key := rel + "#unnamed-" + strconv.Itoa(i)
		if m := reNoticeID.FindStringSubmatch(tag); m != nil {
			key = rel + "#" + m[1]
		} else if m := reNoticeID2.FindStringSubmatch(tag); m != nil {
			key = rel + "#" + m[1]
		}
		out[key] = tag
	}
	return out
}

// goNoticeLiterals returns, per non-test internal/**/*.go file, the 800-byte
// windows around each `class="pos-notice` literal (Go-rendered notices).
func goNoticeLiterals(root string) map[string][]string {
	out := map[string][]string{}
	_ = filepath.WalkDir(filepath.Join(root, "internal"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		src := string(b)
		rel, _ := filepath.Rel(root, p)
		for off := 0; ; {
			i := strings.Index(src[off:], `class="pos-notice`)
			if i < 0 {
				break
			}
			i += off
			off = i + 1
			ls := strings.LastIndex(src[:i], "\n") + 1
			if strings.HasPrefix(strings.TrimSpace(src[ls:i]), "//") {
				continue // doc comment, not a literal
			}
			lo, hi := i-400, i+400
			if lo < 0 {
				lo = 0
			}
			if hi > len(src) {
				hi = len(src)
			}
			k := filepath.ToSlash(rel)
			out[k] = append(out[k], src[lo:hi])
		}
		return nil
	})
	return out
}

// ut-docs#8142: Go-rendered notices, classified by file. Persist files must
// have data-persist next to every literal; toast files must not.
func TestGoRenderedNotices_Classified_8142(t *testing.T) {
	persist := map[string]int{
		"internal/pages/import_photos.go":        1, // preview awaiting confirmation (done summary is a toast)
		"internal/pages/import_vouchers_page.go": 1, // summary heading the rejected-rows table
	}
	toast := map[string]int{
		"internal/httpx/notice.go":     1, // generic toast helper
		"internal/pages/shifts_api.go": 1, // pfand notice, own data-dismiss-ms
		"internal/pages/hold_api.go":   1, // basket toast-message
	}
	root := "../.."
	if _, err := os.Stat("web/ui"); err == nil {
		root = "."
	}
	seen := goNoticeLiterals(root)
	for f, wins := range seen {
		n, isP := persist[f]
		m, isT := toast[f]
		switch {
		case !isP && !isT:
			t.Errorf("%s renders %d .pos-notice literal(s): decide toast or page state (data-persist) and list it (ut-docs#8142)", f, len(wins))
			continue
		case isP && len(wins) != n, isT && len(wins) != m:
			t.Errorf("%s has %d .pos-notice literals, classification expects %d", f, len(wins), n+m)
		}
		for _, w := range wins {
			has := strings.Contains(w, "data-persist")
			if isP && !has {
				t.Errorf("%s: page-state notice lacks data-persist near: %s", f, w)
			}
			if isT && has {
				t.Errorf("%s: toast carries data-persist near: %s", f, w)
			}
		}
	}
	for _, list := range []map[string]int{persist, toast} {
		for f := range list {
			if _, ok := seen[f]; !ok {
				t.Errorf("listed %s has no .pos-notice literal any more; update the list", f)
			}
		}
	}
}

func TestPageStateNotices_CarryDataPersist_8142(t *testing.T) {
	// Page state: must carry data-persist.
	persist := map[string]bool{
		"web/ui/pages/index.html#shadow-documents-banner":                        true,
		"web/ui/pages/index.html#fiscal-from-my":                                 true, // connected from my., until somebody has seen it (ADR-0298)
		"web/ui/pages/index.html#terms-manager-line":                             true,
		"web/ui/pages/refund.html#refund-already-refunded":                       true,
		"web/ui/pages/refund.html#refund-open-prefilled":                         true,
		"web/ui/pages/refund.html#refund-open-unmatched":                         true,
		"web/ui/pages/refund.html#refund-record-only-warning":                    true, // shown while a record-only method is picked
		"web/ui/pages/import.html#import-replica-notice":                         true, // sample data unavailable on a replica
		"web/ui/pages/fiscal_register.html#fiscal-due-soon":                      true, // TSE due soon
		"web/ui/pages/fiscal_register.html#fiscal-decommission-due-soon":         true, // TSE decommission due soon
		"web/ui/partials/fiscal_register_reminder.html#fiscal-register-reminder": true, // register-without-entry reminder (ut-docs#8212)
		"web/ui/partials/self_order_payment_picker.html#kiosk-busy":              true, // kiosk: another screen is checking out (ut-docs#8740)
		"web/ui/partials/self_order_counter_confirm.html#kiosk-busy":             true,
		"web/ui/partials/fiscal_closing_wait.html#fiscal-closing-wait":           true, // a payment waits behind a day closing (ut-docs#9002)
	}
	// Toasts: one-shot feedback for an action; auto-dismiss is intended.
	toast := map[string]bool{
		"web/ui/pages/index.html#resume-notice-banner":           true, // one-shot ?msg= after a redirect
		"web/ui/pages/open_orders.html#open-orders-notice":       true, // one-shot ?msg= after an action
		"web/ui/partials/parked_orders.html#parked-orders-toast": true,
		"web/ui/pages/notices.html#notices-toast":                true, // ADR-0176 toast, own data-dismiss-ms
		"web/ui/pages/notifications.html#notifications-toast":    true, // ADR-0176 toast, own data-dismiss-ms
		"web/ui/partials/basket.html#toast-message":              true,
	}
	root := "../.."
	if _, err := os.Stat("web/ui"); err == nil {
		root = "."
	}
	seen := map[string]string{}
	_ = filepath.WalkDir(filepath.Join(root, "web/ui"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".html") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		for k, v := range noticeTags(filepath.ToSlash(rel), string(b)) {
			seen[k] = v
		}
		return nil
	})
	if len(seen) < 8 {
		t.Fatalf("found only %d notices; the scan is broken: %v", len(seen), seen)
	}
	var keys []string
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		tag := seen[k]
		hasPersist := reNoticePersist.MatchString(tag)
		if strings.Contains(k, "#unnamed-") {
			t.Errorf("%s has no id or data-testid: give it one so it can be classified (ut-docs#8142): %s", k, tag)
			continue
		}
		switch {
		case persist[k] && !hasPersist:
			t.Errorf("%s is page state but lacks data-persist, so app.js removes it after 2.5 s: %s", k, tag)
		case toast[k] && hasPersist:
			t.Errorf("%s is a toast but carries data-persist: %s", k, tag)
		case !persist[k] && !toast[k]:
			t.Errorf("%s is a new auto-dismissing .pos-notice: decide toast or page state (add data-persist and list it in persist), then classify it here (ut-docs#8142): %s", k, tag)
		}
	}
	for k := range persist {
		if _, ok := seen[k]; !ok {
			t.Errorf("listed page-state notice %s no longer exists in web/ui; update the list", k)
		}
	}
	for k := range toast {
		if _, ok := seen[k]; !ok {
			t.Errorf("listed toast %s no longer exists in web/ui; update the list", k)
		}
	}
}

func TestScheduleToastDismiss_SkipsDataPersist_8142(t *testing.T) {
	root := "../.."
	if _, err := os.Stat("web/public/app.js"); err == nil {
		root = "."
	}
	b, err := os.ReadFile(filepath.Join(root, "web/public/app.js"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	i := strings.Index(src, "function scheduleToastDismiss(")
	if i < 0 {
		t.Fatal("scheduleToastDismiss not found")
	}
	body := src[i:]
	if j := strings.Index(body, "function utPausableDismiss"); j > 0 {
		body = body[:j]
	}
	if !regexp.MustCompile(`hasAttribute\('data-persist'\)\)\s*return`).MatchString(body) {
		t.Error("scheduleToastDismiss must return early for [data-persist] notices")
	}
}
