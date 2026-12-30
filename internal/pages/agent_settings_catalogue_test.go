package pages

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/noticeread"
)

// ut-docs#4129 guard: the assistant knows ALL settings. A Settings region
// without an agent description (a data.AgentSettings entry), a description
// whose words are missing in a locale, or a link target that is not in the
// template fails here, so coverage cannot drift.
func TestAgentSettingsCatalogue_CoversEverySettingsRegion_4129(t *testing.T) {
	chdirRoot(t)
	covered := map[string]bool{}
	for region, key := range shopWideLockRegions {
		s, ok := data.LookupAgentSetting(key)
		if !ok {
			t.Errorf("Settings region %s (key %s) has no agent description: add it to data.AgentSettings (writable only if ADR-0153 Decision 3 allows)", region, key)
			continue
		}
		covered[s.Key] = true
	}
	// Registry entries (ut-docs#5349) beyond the lock regions: keys the
	// cloud may write whose cards are not shop-wide-lock fieldsets.
	registryOnly := map[string]bool{
		"customers.cashier_quick_add": true, // ut-docs#8120: owned by the Customers page, shown read-only
		"sell.ask_staff":              true, // ut-docs#7941: owned by Settings > Staff, shown read-only; the sell-screen card has another lock key
		// Shop-type template keys (owner 2026-12-13): shop-wide, owned by the
		// receipt designer and the Reports end-of-day tab, shown read-only.
		"receipt.show_sku": true, "receipt.show_staff": true, "receipt.show_customer": true, "receipt.show_barcode": true, "receipt.show_logo": true,
		"receipt.logo_align": true, "reports.business_day_start": true, "receipt.show_tracking_qr": true,
		// ut-docs#8963: the rest of the receipt designer and the end-of-day time.
		"receipt.show_tax": true, "receipt.show_vat": true, "reports.eod_time": true,
		"reports.week_start": true, // ut-docs#8933: the Reports Day-end form, beside the business-day start
		// Per-till shop preferences the shop type template starts (owner 2026-12-13).
		"theme": true, "notifications.enabled": true, "reports.eod_enabled": true, "reports.eod_article_print_mode": true,
		"reports.eod_article_print_cap": true, "backup.retention_days": true, "delivery.sound": true, "delivery.unmapped_policy": true,
		"registers.auto_retire_enabled": true, "registers.auto_retire_days": true, "printer.voucher_slip": true,
		"printer.receipt_policy": true, "receipt.header1": true, "receipt.header2": true, "receipt.header3": true,
		"receipt.footer": true, "notices.enabled": true, "sync.user_change_nudge": true, "invoice.seller_address": true, "invoice.seller_vat_no": true, "registration.stopped": true,
		"registration.stopped_at":   true, // ut-docs#7740: stamp written with registration.stopped, tier never
		"security.power_pin":        true, // local security choice, shown in Settings > Staff & security
		"locations.address_enabled": true, // ut-docs#7639: second key of the stock-tracking card; common.KeyAllowNegativeInventory is its lock key, tier never
		"payments.tip_presets":      true, // the second key of the payments-tips card; payments.tips_enabled is its lock key
		// ADR-0238 (ut-docs#7720): the Shop details card's lock key is store.city;
		// these are its sharing decision and bookkeeping, tier never.
		"shop.details.sharing": true, "shop.details.notice_version": true, "shop.details.changed_at": true,
		"shop.details.withdraw_pending": true, "shop.details.reminder_dismissed_at": true,
	}
	// ut-docs#7716: the notice-read screen's receipt and cadence keys (all
	// tier never, shown on /notice-read and the Privacy card, no lock key).
	for _, k := range noticeread.AllKeys() {
		registryOnly[k] = true
	}
	for _, s := range data.AgentSettings {
		if !covered[s.Key] && !registryOnly[s.Key] {
			t.Errorf("catalogue entry %s matches no shopWideLockRegions key and is not a listed registry-only key", s.Key)
		}
	}
}

// settingsCardsWithoutRegistryKey is the shrink-only baseline of Settings
// cards that carry no registry entry yet (ut-docs#5349 slice 1): action or
// status cards with no settings key, and settings (appearance, backup
// schedule, till roles) that slice 2 ("remaining entries by region") adds.
// A NEW card must get a registry entry, not an entry here.
var settingsCardsWithoutRegistryKey = map[string]string{
	"settings-receipt-designer": "link card to the Receipt designer page (ut-docs#7941); the designer's keys live on its own region",
	// ut-docs#7173: the old registration / subscription / settings-tills
	// cards became the Tills & devices tree sections below.
	"settings-tills-shop":    "action/status card (pairing, claim code, plan), no key; its one key (registration.stopped) moved to the Privacy card; billing tier never",
	"settings-tills-others":  "status card (live roster, account list), no key",
	"settings-tills-old":     "action card (remove an old entry), no key",
	"settings-tills-add":     "action card (pair a new till), no key",
	"settings-tills-readers": "status card (card readers), no key",
	"settings-kiosk":         "container of the kiosk idle reset and payment mode, registered under their own regions (settings-kiosk-idle-reset, settings-kiosk-payment-mode)",
	"settings-issuereport":   "action card (bug report), no key",
	"settings-diagnostics":   "slice 2: diagnostics consent",
	"settings-menulayout":    "slice 2: menu layout",
	"settings-about":         "read-only version info",
	"settings-display":       "slice 2: appearance",
	"settings-data":          "action card (import/export), no key",
	"settings-staff-links":   "navigation card, no key",
	"settings-all":           "raw key/value editor; every key it can write is gated by the registry elsewhere",
}

// ut-docs#5349: every Settings card (class "card" with an id) has a registry
// entry, or is in the shrink-only baseline above with a reason.
func TestSettingsCards_EachHasARegistryEntry_5349(t *testing.T) {
	chdirRoot(t)
	tpl, err := os.ReadFile("web/ui/pages/settings.html")
	if err != nil {
		t.Fatal(err)
	}
	regions := map[string]bool{}
	for _, s := range data.AgentSettings {
		regions[s.Region] = true
	}
	cards := map[string]bool{}
	for _, m := range regexp.MustCompile(`<div class="card[^"]*" id="([a-z0-9-]+)"`).FindAllStringSubmatch(string(tpl), -1) {
		cards[m[1]] = true
		if !regions[m[1]] && settingsCardsWithoutRegistryKey[m[1]] == "" {
			t.Errorf("Settings card %s has no registry entry: add one to data.AgentSettings with a tier", m[1])
		}
		if regions[m[1]] && settingsCardsWithoutRegistryKey[m[1]] != "" {
			t.Errorf("card %s now has a registry entry: delete it from settingsCardsWithoutRegistryKey", m[1])
		}
	}
	for id := range settingsCardsWithoutRegistryKey {
		if !cards[id] {
			t.Errorf("baseline names card %s, which is not in settings.html any more", id)
		}
	}
	if len(cards) < 25 {
		t.Fatalf("found only %d cards: the card regexp drifted", len(cards))
	}
}

func TestAgentSettingsCatalogue_LinksAndWordsExist_4129(t *testing.T) {
	chdirRoot(t)
	tpl, err := os.ReadFile("web/ui/pages/settings.html")
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob("web/locales/*.json")
	if len(files) < 4 {
		t.Fatalf("found %d locale files", len(files))
	}
	locales := map[string]map[string]string{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		locales[filepath.Base(f)] = m
	}
	for _, s := range data.AgentSettings {
		if s.Page != "" {
			// Not on /settings: the deep link is the page itself.
			if s.Region == "" || s.Page[0] != '/' {
				t.Errorf("%s: Page %q needs a leading slash and a Region", s.Key, s.Page)
			}
		} else if !strings.Contains(string(tpl), `id="`+s.Region+`"`) {
			t.Errorf("%s: deep-link target id=%q is not in settings.html", s.Key, s.Region)
		}
		if s.LabelKey == "" {
			t.Errorf("%s: no label key", s.Key)
		}
		for _, k := range []string{s.LabelKey, s.HintKey} {
			if k == "" {
				continue
			}
			// English is the only required locale (ADR-0160 section 2).
			if strings.TrimSpace(locales["en.json"][k]) == "" {
				t.Errorf("%s: key %s missing in en.json", s.Key, k)
			}
		}
		if s.Writable {
			// The audit event must be the one the manual screen writes.
			src, err := os.ReadFile("internal/pages/settings_page.go")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(src), `"`+s.Audit+`"`) {
				t.Errorf("%s: audit action %q is not written by settings_page.go", s.Key, s.Audit)
			}
		}
	}
}
