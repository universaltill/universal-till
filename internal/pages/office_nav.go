package pages

import (
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/uislot"
)

// officeBranch says which menu entries hang under which branch of the back
// office tree, in order. The entries themselves (label, icon, who may see
// them, a layout plugin's changes) stay in uislot: this is only the grouping.
type officeBranch struct {
	key, labelKey, icon string
	pages               []string
}

var officeBranches = []officeBranch{
	{"catalog", "nav.items", "tag", []string{"/catalog", "/categories", "/modifiers", "/catalog/option-sets", "/inventory", "/designer"}},
	{"sales", "backoffice.nav.sales", "chart-column", []string{"/reports", "/journal", "/shifts", "/orders", "/open-orders", "/channel-orders", "/vouchers", "/promotions"}},
	{"people", "backoffice.nav.people", "users", []string{"/customers", "/users", "/settings/staff"}},
	{"shop", "backoffice.nav.shop", "store", []string{"/tables", "/kitchen-stations", "/bluetooth-devices", "/plugins", "/my-display"}},
}

// officeOutside are menu entries the frame shows somewhere else: the top bar
// (help, notices, report a problem), the Settings branch, or the
// Administration branch.
var officeOutside = map[string]bool{
	"/": true, "/menu": true, "/items": true, "/settings": true, "/admin": true,
	"/help": true, "/notifications": true, "/report-issue": true,
}

// officeNav builds the back office tree for one request, or nil when this
// page keeps the normal rail: another device profile, or somebody who may not
// open the back office (a cashier lands on the sale screen there too).
func officeNav(d *common.Deps, r *http.Request) *httpx.OfficeNav {
	if httpx.DisplayMode() != "backoffice" || !canPerform(d, r, "reports") {
		return nil
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	if path == "" {
		return &httpx.OfficeNav{Selling: true}
	}
	locale := httpx.RequestLocale(r)
	vis := &menuVisibility{d: d, r: r}
	hidden := common.UserHiddenMenuKeys(r.Context(), d.Settings)

	entries := map[string]uislot.Entry{}
	var loose, admin []uislot.Entry
	placed := map[string]bool{}
	for _, b := range officeBranches {
		for _, p := range b.pages {
			placed[p] = true
		}
	}
	add := func(e uislot.Entry) {
		switch {
		case !vis.visible(e.VisibleIf), hidden[e.Key] && !menuTileProtected(e.Key):
		case e.Group == "menu.group.administration" && e.Key != "/admin":
			admin = append(admin, e)
		case placed[e.Key]:
			entries[e.Key] = e
		case !officeOutside[e.Key]:
			loose = append(loose, e)
		}
	}
	if canPerform(d, r, "catalog_management") {
		for _, e := range uislot.CoreItems {
			if e.Icon == "" {
				e.Icon = officeItemIcons[e.Key]
			}
			add(e)
		}
	}
	for _, e := range uislot.Resolve(menuSlotEntries(d.MenuSnapshot()), d.MenuAmendmentsSnapshot()) {
		add(e)
	}
	if canPerform(d, r, "settings") {
		entries["/promotions"] = uislot.Entry{Key: "/promotions", Href: "/promotions", LabelKey: "promotions.title", Icon: "percent"}
	}
	if canPerform(d, r, personalDisplayAction) {
		entries["/my-display"] = uislot.Entry{Key: "/my-display", Href: "/my-display", LabelKey: "settings.my_display.nav", Icon: "contrast"}
	}

	nav := &httpx.OfficeNav{Home: path == "/backoffice", Groups: []httpx.OfficeGroup{{
		Key: "overview", Href: "/backoffice", Label: httpx.T(locale, "backoffice.nav.overview"), Icon: "monitor", Current: path == "/backoffice",
	}}}
	branch := func(key, labelKey, icon string, list []uislot.Entry) {
		g := httpx.OfficeGroup{Key: key, Label: httpx.T(locale, labelKey), Icon: icon}
		for _, e := range list {
			it := httpx.OfficeItem{Href: e.Href, Label: httpx.T(locale, menuLabel(locale, e)), Icon: e.Icon, Current: path == e.Href}
			if it.Icon == "" {
				it.Icon = "puzzle"
			}
			g.Open = g.Open || it.Current
			g.Items = append(g.Items, it)
		}
		if len(g.Items) > 0 {
			nav.Groups = append(nav.Groups, g)
		}
	}
	for _, b := range officeBranches {
		var list []uislot.Entry
		for _, p := range b.pages {
			if e, ok := entries[p]; ok {
				list = append(list, e)
			}
		}
		branch(b.key, b.labelKey, b.icon, list)
	}
	branch("more", "backoffice.nav.more", "puzzle", loose)
	if vis.visible("settings") {
		var list []uislot.Entry
		for _, c := range uislot.SettingsCategories {
			list = append(list, uislot.Entry{Href: "/settings#cat-" + c.Key, LabelKey: c.LabelKey, Icon: c.Icon})
		}
		branch("settings", "nav.settings", "settings", list)
		nav.Groups[len(nav.Groups)-1].Open = path == "/settings"
	}
	branch("admin", "menu.group.administration", "lock", admin)
	markOfficeParent(nav, path)
	return nav
}

// officeItemIcons: the Items slot declares no icons (its page shows a list).
var officeItemIcons = map[string]string{
	"/catalog": "tag", "/categories": "shapes", "/inventory": "package",
	"/modifiers": "plus", "/catalog/option-sets": "filter",
}

// markOfficeParent marks the closest row above a page that has no row of its
// own (/customers/42 -> Customers), so the tree always shows where you are.
func markOfficeParent(nav *httpx.OfficeNav, path string) {
	best, bi, bj := 0, -1, -1
	for i, g := range nav.Groups {
		if g.Current {
			return
		}
		for j, it := range g.Items {
			if it.Current {
				return
			}
			if strings.HasPrefix(path, it.Href+"/") && len(it.Href) > best {
				best, bi, bj = len(it.Href), i, j
			}
		}
	}
	if bi >= 0 {
		nav.Groups[bi].Items[bj].Current = true
		nav.Groups[bi].Open = true
	}
}
