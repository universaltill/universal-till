package enroll

import (
	"encoding/json"
	"os"
	"testing"
)

// ut-docs#6617: the notice a shop sees is the approved text, word for word
// (checkin-notice-v3: legal-reviews/2026-12-02-shop-names-location-contact-7716.md
// s.6b and s.6a; the owner's OK on #7716 is required before release), and
// the version id stored as evidence ("notice <id> shown at T") names exactly
// that text. If you change a string here you change the notice: Legal and
// the owner approve the new text. A material change (what is sent, why, how
// long it is kept, the rights) bumps NoticeVersion. A non-material wording
// correction recorded in a legal-review record keeps it: #6278 (regulator
// renamed) kept checkin-notice-v2, see ut-docs
// legal-reviews/2026-11-19-uk-regulator-name-6278.md.
var approvedNotice = []struct{ key, text string }{
	{"registration.notice.v3.title", "What this till tells us"},
	{"registration.notice.v3.body", "This till tells Universal Till (Task Runner Technology Ltd) your shop name, the till's name, your country and city, and whether it is your main till. It also sends its version, system type, release channel, language, how long it has been running, a random till code and the id of its approval key (the key holds no secret). It sends this when it starts on a new day or after an update, when you install a plugin or change these details, and more often while your shop uses cloud features. When the till updates itself, or you add, update or remove a plugin, it also tells us which version or plugin changed and when."},
	{"registration.notice.v3.fields", "Your shop's address and contact details are sent only while you share them (Settings > Shop details). We never send your sales, customers, staff or items, unless you use cloud features that need them."},
	{"registration.notice.v3.required", "You need a shop name, a till name, a country and a city to finish setting up the till."},
	{"registration.notice.v3.purpose", "We use this to run and support Universal Till, to recognise your shop when we help you, to see which versions are in use and fix problems, to keep the service secure, to count how many tills and shops use it, and to understand where it is used (for example, how many shops in each country and city) so we can keep improving it. We do this because we have a legitimate interest in running and improving our own service, and we have weighed it against your privacy. We never sell this data or use it for advertising."},
	{"registration.notice.v3.retention", "If your shop has no account with us, we delete a till's details within about 13 months after it last checked in. If it has one, we keep your shop's details for as long as the account lasts. We keep a till's change history for 12 months, a record of your shop's name and name changes for up to 12 months, and the address a till connects from for 90 days."},
	{"registration.notice.v3.availability", "Your till works whether or not it can reach us, and this never delays a sale."},
	{"registration.notice.v4.stop_hint", "You have the right to object. In Settings > Privacy, switch off \"Send usage facts\": the till then stops sending your shop name, till name and city, and stops its regular reports. To pass on your choice, it may still check in when it starts, until we have it (at most 30 days). That check-in, and any check-in you start yourself (for example by installing a plugin), still sends the till's version, country and till code, and if your shop has an account, cloud features still send its names. Switching off also asks us to delete your shop name, till name and city from our cloud. If your shop has no account with us, we usually do this when the till next reaches us, but we keep a record of name changes for up to 12 months. In any case, to have everything we hold deleted, email support@universaltill.com and we will delete it. You can also ask to see or correct what we hold. You can complain to your data protection authority; in the UK that is the Information Commission (ico.org.uk)."},
	{"registration.notice.v4.receipt", "If a manager presses \"I have read this\" on this notice, the till also tells us which version was read, when, and that a manager pressed it. It does not tell us who."},
	{"registration.notice.v3.controller", "Task Runner Technology Ltd, England and Wales, company number 11442274, is responsible for this data. More: universaltill.com/privacy"},
}

// The tier-2 notice beside the share tick (shop-details-notice-v1, s.6a).
var approvedShopDetailsNotice = []struct{ key, text string }{
	{"setup.details.share_heading", "Help us improve Universal Till"},
	{"setup.details.share_label", "Share these details with Universal Till"},
	{"setup.details.share_notice", "While ticked, we keep these details in our cloud. Your address and website help us see where Universal Till is used (how many shops in each country and city) and improve it for shops like yours. Your contact details are only for contacting you about your shop and service. Never sold or used for advertising."},
	{"setup.details.share_stop", "We rely on our legitimate interests for this. You have the right to object: untick the box to keep these details on this till only, now or later in Settings, and we delete them from our cloud when your main till next connects."},
	{"setup.details.share_more", "Task Runner Technology Ltd is responsible for this data. More: universaltill.com/privacy"},
	{"setup.details.contact_name_hint", "The person we should ask for. If it is not you, let them know we have it."},
	{"settings.shop_details.unshare_confirm", "We will delete these details from our cloud, and from my.universaltill.com, when your main till next connects. They stay on this till."},
}

const approvedNoticeVersion = "checkin-notice-v4"

func TestShippedNoticeEqualsApprovedText(t *testing.T) {
	raw, err := os.ReadFile("../../web/locales/en.json")
	if err != nil {
		t.Fatal(err)
	}
	var en map[string]string
	if err := json.Unmarshal(raw, &en); err != nil {
		t.Fatal(err)
	}
	for _, a := range append(approvedNotice, approvedShopDetailsNotice...) {
		if got := en[a.key]; got != a.text {
			t.Errorf("%s differs from the approved text:\n got: %q\nwant: %q", a.key, got, a.text)
		}
	}
	if NoticeVersion != approvedNoticeVersion {
		t.Errorf("NoticeVersion = %q, want %q (the id of the legal-reviewed text, ut-docs#7716 s.6b)", NoticeVersion, approvedNoticeVersion)
	}
}

// ADR-0238 (coordinator follow-up): checkin-notice-v3 lives under NEW keys
// (registration.notice.v3.*), so a till's built-in ar/fa/tr v2 translations
// of the old registration.notice.* keys can never show beside v3 behaviour:
// those languages fall back to English until Weblate translates the new
// keys. The old keys are gone from en.json, and no code-PR locale file may
// carry a v3 key (translations come only from Weblate, ADR-0160).
func TestNoticeV3KeysAreNewAndUntranslatedInRepo(t *testing.T) {
	read := func(name string) map[string]string {
		raw, err := os.ReadFile("../../web/locales/" + name)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	en := read("en.json")
	for _, old := range []string{"title", "body", "fields", "purpose", "retention", "availability", "stop_hint", "controller"} {
		if _, ok := en["registration.notice."+old]; ok {
			t.Errorf("en.json still has the v2 key registration.notice.%s", old)
		}
	}
	for _, loc := range []string{"ar.json", "fa.json", "tr.json"} {
		m := read(loc)
		for _, a := range approvedNotice {
			if _, ok := m[a.key]; ok {
				t.Errorf("%s carries %s: a v3 notice translation must come from Weblate, not a code PR", loc, a.key)
			}
		}
	}
}
