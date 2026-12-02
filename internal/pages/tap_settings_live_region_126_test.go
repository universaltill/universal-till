package pages

import (
	"net/url"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// ut-docs#126 line 2 (L2/L3): the action button lives outside the polite live
// region, the notices get their own region, and only the grant answer marks
// the title for focus.

func parseTapBody(t *testing.T, body string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func attrOf(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func findAll(n *html.Node, pred func(*html.Node) bool) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.ElementNode && pred(x) {
			out = append(out, x)
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return out
}

func byID(n *html.Node, id string) []*html.Node {
	return findAll(n, func(x *html.Node) bool { return attrOf(x, "id") == id })
}

func tapHasClass(n *html.Node, c string) bool {
	for _, f := range strings.Fields(attrOf(n, "class")) {
		if f == c {
			return true
		}
	}
	return false
}

// liveAncestors counts ancestors of n that are live regions.
func liveAncestors(n *html.Node) int {
	c := 0
	for p := n.Parent; p != nil; p = p.Parent {
		if p.Type == html.ElementNode && (attrOf(p, "role") == "status" || attrOf(p, "aria-live") != "") {
			c++
		}
	}
	return c
}

func isInside(n, anc *html.Node) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if p == anc {
			return true
		}
	}
	return false
}

func TestTapSettings_ActionsOutsideLiveRegion_AncestorCount0(t *testing.T) {
	e := tapSettingsRig(t)
	cases := []struct{ name, caps, btn string }{
		{"needs_setup/grant", capsNeedsSetupNoReason, "tap-grant"},
		{"needs_setup/setup", capsNeedsSetupNoReason, "tap-setup"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e.bridge.setCaps(c.caps)
			if c.btn == "tap-setup" {
				if rec := e.do("manager", "POST", "/settings/tap-to-pay/grant", url.Values{}); rec.Code != 200 {
					t.Fatalf("grant = %d", rec.Code)
				}
			}
			doc := parseTapBody(t, e.do("manager", "GET", "/settings/tap-to-pay", nil).Body.String())
			acts := findAll(doc, func(x *html.Node) bool { return tapHasClass(x, "tap-actions") })
			if len(acts) != 1 {
				t.Fatalf(".tap-actions count = %d, want 1", len(acts))
			}
			if n := liveAncestors(acts[0]); n != 0 {
				t.Fatalf(".tap-actions live-region ancestors = %d, want 0", n)
			}
			btns := byID(doc, c.btn)
			if len(btns) != 1 || !isInside(btns[0], acts[0]) {
				t.Fatalf("#%s count = %d (inside .tap-actions: want 1 and true)", c.btn, len(btns))
			}
			st := byID(doc, "tap-status")
			if len(st) != 1 || len(byID(st[0], "tap-settings-title")) != 1 || len(byID(st[0], "tap-reason")) != 1 {
				t.Fatal("#tap-status must hold exactly the title and the reason")
			}
			if len(byID(doc, "tap-settings-title")) != 1 || !isInside(byID(doc, "tap-settings-title")[0], st[0]) {
				t.Fatal("title is not inside #tap-status")
			}
		})
	}
}

func TestTapSettings_ActionHintResolves_1Match(t *testing.T) {
	e := tapSettingsRig(t)
	doc := parseTapBody(t, e.do("manager", "GET", "/settings/tap-to-pay", nil).Body.String())
	btns := findAll(doc, func(x *html.Node) bool { return attrOf(x, "aria-describedby") != "" })
	if len(btns) == 0 {
		t.Fatal("no element carries aria-describedby")
	}
	for _, b := range btns {
		id := attrOf(b, "aria-describedby")
		if n := len(byID(doc, id)); n != 1 {
			t.Fatalf("aria-describedby=%q matches %d elements, want 1", id, n)
		}
	}
}

func TestTapSettings_SetupFailedNoticeInNoticesRegion(t *testing.T) {
	e := tapSettingsRig(t)
	e.bridge.setupReply = `{"ok":false,"reason":"other","detail":"stripe 2900"}`
	e.do("manager", "POST", "/settings/tap-to-pay/setup", url.Values{})
	doc := parseTapBody(t, waitSetupFailed(e).Body.String())
	nt := byID(doc, "tap-notices")
	if len(nt) != 1 || attrOf(nt[0], "role") != "status" || attrOf(nt[0], "aria-live") != "polite" {
		t.Fatal("#tap-notices must be one polite status region")
	}
	failed := findAll(doc, func(x *html.Node) bool { return attrOf(x, "data-testid") == "tap-setup-failed" })
	if len(failed) != 1 || !isInside(failed[0], nt[0]) {
		t.Fatalf("failed notice count = %d, want 1 inside #tap-notices", len(failed))
	}
	for _, a := range findAll(doc, func(x *html.Node) bool { return tapHasClass(x, "tap-actions") }) {
		if isInside(failed[0], a) {
			t.Fatal("notice is inside .tap-actions")
		}
	}
}

func markedTitles(t *testing.T, body string) int {
	t.Helper()
	doc := parseTapBody(t, body)
	return len(findAll(doc, func(x *html.Node) bool {
		if attrOf(x, "id") != "tap-settings-title" {
			return false
		}
		for _, a := range x.Attr {
			if a.Key == "data-focus-after-action" {
				return true
			}
		}
		return false
	}))
}

func TestTapSettings_GrantOKMarksTitleForFocus(t *testing.T) {
	e := tapSettingsRig(t)
	rec := e.do("manager", "POST", "/settings/tap-to-pay/grant", url.Values{})
	want(t, rec, 200)
	if n := markedTitles(t, rec.Body.String()); n != 1 {
		t.Fatalf("marked titles = %d, want 1", n)
	}
}

func TestTapSettings_GrantConflictAndPollDoNotMarkTitle(t *testing.T) {
	e := tapSettingsRig(t)
	if _, err := e.dp.Db.Exec(`UPDATE plugin_entries SET config_json = '{}' WHERE plugin_id = ?`, e.plugin); err != nil {
		t.Fatal(err)
	}
	rec := e.do("manager", "POST", "/settings/tap-to-pay/grant", url.Values{})
	want(t, rec, 409)
	if n := markedTitles(t, rec.Body.String()); n != 0 {
		t.Fatalf("409 marked titles = %d, want 0", n)
	}
	for _, p := range []string{"/settings/tap-to-pay", "/settings/tap-to-pay/status", "/settings/tap-to-pay/status?check=1"} {
		r := e.do("manager", "GET", p, nil)
		want(t, r, 200)
		if n := markedTitles(t, r.Body.String()); n != 0 {
			t.Fatalf("GET %s marked titles = %d, want 0", p, n)
		}
	}
}
