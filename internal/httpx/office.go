package httpx

import (
	"net/http"
	"sync"
	"sync/atomic"
)

// OfficeItem is one page row of the back office tree.
type OfficeItem struct {
	Href, Label, Icon string
	Current           bool
}

// OfficeGroup is one branch of the back office tree. A branch without Items
// is a single row that opens Href.
type OfficeGroup struct {
	Key, Href, Label, Icon string
	Items                  []OfficeItem
	Current, Open          bool
}

// OfficeNav replaces the icon rail on a till whose device profile is "Back
// office": a named tree on the start side and one bar across the top, the
// frame my.universaltill.com uses. Selling is true on the sale screen itself,
// which keeps the normal rail (the basket needs the width) plus a way back.
type OfficeNav struct {
	Selling bool
	// Home is true on the overview itself: nothing to go back to.
	Home   bool
	Groups []OfficeGroup
}

var officeNavSource atomic.Value // func(*http.Request) *OfficeNav

// InitOfficeNav wires the builder of the back office tree. It answers nil
// for every request that keeps the normal rail. nil resets (tests).
func InitOfficeNav(build func(r *http.Request) *OfficeNav) { officeNavSource.Store(build) }

// officeNavFor builds the tree at most once per render: base.html and
// nav.html both ask.
func officeNavFor(r *http.Request) func() *OfficeNav {
	return sync.OnceValue(func() *OfficeNav {
		build, _ := officeNavSource.Load().(func(*http.Request) *OfficeNav)
		if build == nil || r == nil {
			return nil
		}
		return build(r)
	})
}

// DisplayMode is the device profile in force ("", "register", "backoffice",
// "self_order").
func DisplayMode() string {
	mode, _ := displayMode.Load().(string)
	return mode
}
