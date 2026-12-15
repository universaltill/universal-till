package uislot

// Row kinds a class is declared for. The strings match the shop-template
// schema's section names (ADR-0190).
const (
	KindSettings = "settings"
	KindMenu     = "menu"
	KindItems    = "items"
	KindRail     = "rail"
)

// FixedMenu, FixedRail, FixedItems and FixedSettings are the rows whose class
// a shop-type template can never change (ADR-0190 decision 3): statutory and
// protected pages, the restore surface for hidden tiles, payments, backup and
// the shop identity cards. They are literals on purpose: a loader test fails
// when a template names one, and TestFixedClassTablesCoverProtectedKeys fails
// if a Protected* key ever drops out of them.
var FixedMenu = []string{
	"/admin", "/fiscal-register", "/fiscal-device", "/journal",
	"/settings", "/plugins", "/help", "/report-issue",
}

// FixedRail: the two protected rail rows (Sell and Menu). A template may demote
// the others to advanced, which hides the icon; the shop restores it under
// Settings > Hidden menu tiles (ADR-0088 amendment, ut-docs#7941, owner 2026-12-06).
var FixedRail = []string{"/", "/menu"}

// FixedItems: the Items rows a template can never class. The two rows not
// listed (/modifiers, /catalog/option-sets) may be classed advanced by a
// template (ADR-0190 amendment 6, ut-docs#7429): the Items page then lists
// them under its "More item tools" fold-out, never while they are in use.
var FixedItems = []string{"/catalog", "/categories", "/inventory"}

// FixedSettings: the protected data cards plus the cards that must stay
// reachable for every shop type.
var FixedSettings = []string{
	"settings-data", "settings-retention", "settings-all",
	"settings-issuereport", "settings-menulayout", "settings-payments",
	"settings-backup", "settings-store-name", "settings-shop-details", "settings-currency",
	"settings-language", "settings-shop-type",
}

// FixedClassFor reports whether (kind, key) has a fixed class. An unknown
// kind is never fixed.
func FixedClassFor(kind, key string) bool {
	var list []string
	switch kind {
	case KindSettings:
		list = FixedSettings
	case KindMenu:
		list = FixedMenu
	case KindItems:
		list = FixedItems
	case KindRail:
		list = FixedRail
	default:
		return false
	}
	return IsProtectedKey(list, key)
}
