package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Guard 4 of ut-docs#6386 (ADR-0193 decision 7): a notification button can
// open only a registered target, the target's route really exists on the till,
// a hostile or unavailable target renders as plain "not available" text and
// the template never builds a path itself.

// hrefBuiltInTemplate finds an href in a template that is not a literal
// own-page link and not the Go-built {{ .Href }}.
var hrefBuiltInTemplate = regexp.MustCompile(`href="([^"]*\{\{[^"]*)"`)

func templateHrefViolations(src string) []string {
	var out []string
	for _, m := range hrefBuiltInTemplate.FindAllStringSubmatch(src, -1) {
		v := m[1]
		if v == "{{ .Href }}" || strings.HasPrefix(v, "/notifications") {
			continue // the stored target (built by notify.Href) or this page's own links
		}
		out = append(out, v)
	}
	if strings.Contains(src, "printf \"/") || strings.Contains(src, "printf `/") {
		out = append(out, "printf building a path")
	}
	return out
}

func TestNotificationsTemplate_OnlyGoBuiltHrefs(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile("web/ui/pages/notifications.html")
	if err != nil {
		t.Fatal(err)
	}
	if v := templateHrefViolations(string(b)); len(v) != 0 {
		t.Fatalf("notifications.html builds hrefs itself: %v", v)
	}
}

// Negative self-test: the scan must catch a template that builds a path.
func TestNotificationsTemplate_ScanCatchesBuiltPaths(t *testing.T) {
	for _, bad := range []string{
		`<a href="/settings{{ .X }}">`,
		`<a href="{{ .X }}/settings">`,
		`<a href="{{ printf "%s" .X }}">`,
		`{{ printf "/settings#%s" .X }}`,
	} {
		if len(templateHrefViolations(bad)) == 0 {
			t.Errorf("the scan missed %q", bad)
		}
	}
	if v := templateHrefViolations(`<a href="{{ .Href }}"> <a href="/notifications?tab=inbox&amp;open={{ .N.ID }}">`); len(v) != 0 {
		t.Errorf("the scan flagged a legitimate href: %v", v)
	}
}

func TestNotifyHref_HostileTargetsAreRefused(t *testing.T) {
	notify.SetAvailable("settings.update", nil)
	for name, key := range map[string]string{
		"javascript":     "javascript:alert(1)",
		"data":           "data:text/html,x",
		"scheme-less":    "//evil.example",
		"backslash":      `/\evil.example`,
		"absolute":       "https://evil.example",
		"dotdot":         "/settings/../x",
		"crlf":           "/settings\r\nX: y",
		"unknown key":    "nope",
		"empty":          "",
		"path-as-key":    "/settings",
		"anchor-as-path": "settings.update#x",
	} {
		if href, ok := notify.Href(key, nil); ok {
			t.Errorf("%s: notify.Href(%q) = %q, want refused", name, key, href)
		}
	}
	if _, ok := notify.Href("settings.update", map[string]string{"x": "1"}); ok {
		t.Error("a target that takes no params must refuse them")
	}
	if href, ok := notify.Href("settings.update", nil); !ok || href != "/settings#settings-update" {
		t.Errorf("settings.update = %q %v, want /settings#settings-update", href, ok)
	}
}

func targetRouteMissing(status int) bool {
	return status == http.StatusNotFound || status == http.StatusMethodNotAllowed
}

// The scan must also catch a registry entry whose route does not exist.
func TestNotifyTargets_RouteCheckCatchesMissingRoute(t *testing.T) {
	if !targetRouteMissing(http.StatusNotFound) || !targetRouteMissing(http.StatusMethodNotAllowed) || targetRouteMissing(http.StatusOK) {
		t.Fatal("a 404/405 target route must fail the check and a 200 must pass")
	}
}

func TestNotifyTargets_EveryTargetRouteExists(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	chdirRoot(t)
	paths.Init(t.TempDir())
	d := &db.DB{DB: openPagesTestDB(t)}
	defer d.Close()
	cfg := &config.Config{Theme: "default"}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	pm, err := plugins.Init(ctx, cfg, d.DB)
	if err != nil {
		t.Fatalf("plugins.Init: %v", err)
	}
	t.Cleanup(func() { pm.Close(context.Background()) })
	var wg sync.WaitGroup
	h, _ := Init(ctx, ctx, cfg, pm, d.DB, nil, &wg)
	t.Cleanup(func() { httpx.InitRailVisibility(nil) })

	for key, tg := range notify.Targets() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, localRequest(http.MethodGet, tg.Path, nil))
		if targetRouteMissing(rec.Code) {
			t.Errorf("target %q: GET %s = %d, the registered route does not exist", key, tg.Path, rec.Code)
		}
		if tg.LabelKey == "" {
			t.Errorf("target %q has no button label key", key)
		}
	}
}

func TestNotifications_UnavailableTargetRendersNoAnchor(t *testing.T) {
	for _, key := range []string{"settings.update", "settings.about", "help.updates"} {
		t.Run(key, func(t *testing.T) {
			r := newNotifRig(t, true)
			testKind(t, "test.hostile", func(k *notify.Kind) { k.Targets = []string{key} })
			notify.SetAvailable(key, func() bool { return false })
			t.Cleanup(func() { notify.SetAvailable(key, nil) })
			r.raise(t, notify.Item{Kind: "test.hostile", Key: "h", Params: map[string]string{"version": "H"}})
			body := r.do("GET", "/notifications", nMgr, nil).Body.String()
			li := body[strings.Index(body, `data-testid="notification-row"`):]
			li = li[:strings.Index(li, "</li>")]
			if !strings.Contains(li, "Not available on this till") || strings.Contains(li, "<a ") {
				t.Fatalf("an unavailable target must render text and no anchor: %s", li)
			}
		})
	}
}
