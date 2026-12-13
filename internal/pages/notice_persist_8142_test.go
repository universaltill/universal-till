package pages

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// ut-docs#8142: app.js scheduleToastDismiss() removes every non-error,
// non-[data-reusable], non-hidden .pos-notice after ~2.5 s. A notice that is
// page state (the page's current condition, which the operator must be able to
// read) must opt out with data-persist. This test classifies every
// server-rendered notice under web/ui: a new one fails until someone decides
// "toast" or "page state", so page state cannot silently become a toast.

var (
	reNoticeTag = regexp.MustCompile(`(?s)<div[^>]*class="pos-notice[^>]*>`)
	reNoticeID  = regexp.MustCompile(`data-testid="([^"{]+)"`)
	reNoticeID2 = regexp.MustCompile(`\sid="([^"{]+)"`)
)

// noticeTags returns the auto-dismissable server-rendered notice tags of one
// template, keyed "<rel path>#<id|testid|anon-N>". Errors/criticals,
// [data-reusable] slots and hidden ones never auto-dismiss, so are skipped.
func noticeTags(rel, src string) map[string]string {
	out := map[string]string{}
	src = blankSpans(blankSpans(src, reTplComment), reHTMLComment)
	for i, tag := range reNoticeTag.FindAllString(src, -1) {
		cls := regexp.MustCompile(`class="([^"]*)"`).FindStringSubmatch(tag)
		if cls != nil && regexp.MustCompile(`\b(error|critical)\b`).MatchString(cls[1]) {
			continue
		}
		if strings.Contains(tag, "data-reusable") || regexp.MustCompile(`\shidden[\s>]`).MatchString(tag) {
			continue
		}
		key := rel + "#anon-" + string(rune('0'+i))
		if m := reNoticeID.FindStringSubmatch(tag); m != nil {
			key = rel + "#" + m[1]
		} else if m := reNoticeID2.FindStringSubmatch(tag); m != nil {
			key = rel + "#" + m[1]
		}
		out[key] = tag
	}
	return out
}

func TestPageStateNotices_CarryDataPersist_8142(t *testing.T) {
	// Page state: must carry data-persist.
	persist := map[string]bool{
		"web/ui/pages/index.html#shadow-documents-banner":  true,
		"web/ui/pages/refund.html#refund-already-refunded": true,
		"web/ui/pages/refund.html#refund-open-prefilled":   true,
		"web/ui/pages/refund.html#refund-open-unmatched":   true,
		"web/ui/pages/import.html#anon-0":                  true, // sample data unavailable on a replica
		"web/ui/pages/fiscal_register.html#anon-0":         true, // TSE due soon
		"web/ui/pages/fiscal_register.html#anon-1":         true, // TSE decommission due soon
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
		hasPersist := strings.Contains(tag, "data-persist")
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
