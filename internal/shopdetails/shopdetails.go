// Package shopdetails holds the shop's optional contact details (tier 2 of
// ADR-0238, ut-docs#7720): the settings keys, the validation the cloud
// mirrors (ut-cloud claims.NormalizeShopProfile bounds plus the till's
// bidi/invisible-character refusal) and the shop_details block of the
// check-in. Pure: no database, no network. Settings are read through a
// getter and written by the caller through SettingsRepo.
package shopdetails

import (
	"errors"
	"net/mail"
	"net/url"
	"strings"
	"unicode"

	"github.com/universaltill/universal-till/internal/config"
)

// NoticeVersion is the tier-2 notice text shown beside the share tick
// (legal-reviews/2026-12-02-shop-names-location-contact-7716.md s.6a). A
// material change of the text bumps it; the sharing record stores it.
const NoticeVersion = "shop-details-notice-v1"

// Sharing states stored under KeySharing. "" means never decided (the tick is
// shown ticked, nothing is sent).
const (
	SharingOn  = "on"
	SharingOff = "off"
)

// Settings keys. All are shop-wide ("store." and "shop." families,
// data.ShopWideSettingPrefixes): a joined till writes them through to its
// main till, and only the main till reports them.
const (
	// KeyCity is the shop's town or city: tier 1, sent by every till.
	KeyCity = "store.city"

	// Legacy street + number (kept readable until fiscal/receipt code moves to
	// the standard address, ut-docs standard-address contract 2026-12-12).
	KeyStreet = "shop.details.street"
	KeyNumber = "shop.details.number"
	// The standard address: company, line1..line4, postcode, city (KeyCity),
	// region, country (store.country).
	KeyCompany     = "shop.details.company"
	KeyLine1       = "shop.details.line1"
	KeyLine2       = "shop.details.line2"
	KeyLine3       = "shop.details.line3"
	KeyLine4       = "shop.details.line4"
	KeyRegion      = "shop.details.region"
	KeyPostcode    = "shop.details.postcode"
	KeyContactName = "shop.details.contact_name"
	KeyPhone       = "shop.details.phone"
	KeyEmail       = "shop.details.email"
	KeyWebsite     = "shop.details.website"

	// KeySharing is SharingOn, SharingOff or "".
	KeySharing = "shop.details.sharing"
	// KeyNoticeVersion is the notice text the sharing decision was made under.
	KeyNoticeVersion = "shop.details.notice_version"
	// KeyChangedAt (RFC 3339, the till's clock) is when sharing last changed.
	KeyChangedAt = "shop.details.changed_at"
	// KeyWithdrawPending is "true" from an untick until the cloud acked a
	// check-in that carried the withdrawal (a 2xx or 402 answer).
	KeyWithdrawPending = "shop.details.withdraw_pending"
	// KeyReminderDismissedAt is set once the one reminder banner was
	// dismissed; it never comes back.
	KeyReminderDismissedAt = "shop.details.reminder_dismissed_at"
)

// Fields are the tier-2 wire keys, in display order.
var Fields = []string{"company", "line1", "line2", "line3", "line4", "postcode", "region", "contact_name", "phone", "email", "website"}

// AddressFields are the standard address's wire keys held as shop details
// (city and country live in store.city and store.country).
var AddressFields = []string{"company", "line1", "line2", "line3", "line4", "postcode", "region"}

// SettingKey is the settings key of one wire field.
func SettingKey(field string) string { return "shop.details." + field }

// Bounds, the same as ut-cloud's ShopProfile validation.
const (
	MaxAddressRunes     = 200
	MaxContactNameRunes = config.MaxStoreNameRunes // 80, the place-name rule
	MaxPhoneLen         = 32
	MaxEmailLen         = 254
	MaxWebsiteLen       = 2048
)

// Why a value is refused (errors.Is).
var (
	ErrTooLong    = errors.New("too long")
	ErrCharacters = errors.New("hidden formatting or control characters")
	ErrPhone      = errors.New("not a phone number")
	ErrEmail      = errors.New("not an email address")
	ErrWebsite    = errors.New("not a web address")
)

// Details are the tier-2 values.
type Details struct {
	Company, Line1, Line2, Line3, Line4, Region, Postcode, ContactName, Phone, Email, Website string
}

func (d *Details) ptr(field string) *string {
	switch field {
	case "company":
		return &d.Company
	case "line1":
		return &d.Line1
	case "line2":
		return &d.Line2
	case "line3":
		return &d.Line3
	case "line4":
		return &d.Line4
	case "region":
		return &d.Region
	case "postcode":
		return &d.Postcode
	case "contact_name":
		return &d.ContactName
	case "phone":
		return &d.Phone
	case "email":
		return &d.Email
	case "website":
		return &d.Website
	}
	return nil
}

// Set stores v under the wire field name; false for an unknown field.
func (d *Details) Set(field, v string) bool {
	p := d.ptr(field)
	if p == nil {
		return false
	}
	*p = v
	return true
}

// Get reads one wire field ("" for an unknown one).
func (d Details) Get(field string) string {
	if p := d.ptr(field); p != nil {
		return *p
	}
	return ""
}

// Empty reports whether every field is blank.
func (d Details) Empty() bool {
	for _, f := range Fields {
		if strings.TrimSpace(d.Get(f)) != "" {
			return false
		}
	}
	return true
}

// Filled lists the names of the non-blank fields, in Fields order (audit
// payloads carry names, never values).
func (d Details) Filled() []string {
	out := []string{}
	for _, f := range Fields {
		if strings.TrimSpace(d.Get(f)) != "" {
			out = append(out, f)
		}
	}
	return out
}

// WithdrawPending is true while a withdrawal of the shared details waits for
// the cloud's acknowledgement (KeyWithdrawPending).
func WithdrawPending(get func(string) string) bool {
	return strings.TrimSpace(get(KeyWithdrawPending)) == "true"
}

// Load reads the stored details through get.
func Load(get func(string) string) Details {
	var d Details
	for _, f := range Fields {
		d.Set(f, Value(get, f))
	}
	return d
}

// Value reads one field. Address line 1 falls back to the legacy street and
// house number (folded number first, the default; the stored legacy values are
// never changed), so a shop that typed them before the standard address still
// sees its address.
func Value(get func(string) string, field string) string {
	v := get(SettingKey(field))
	if field == "line1" && strings.TrimSpace(v) == "" {
		return FoldLegacyStreet(get(KeyStreet), get(KeyNumber))
	}
	return v
}

// FoldLegacyStreet joins the old street and number fields into address line 1,
// number first.
func FoldLegacyStreet(street, number string) string {
	return strings.TrimSpace(strings.TrimSpace(number) + " " + strings.TrimSpace(street))
}

// Normalize validates d and returns its stored form (every value trimmed, a
// website without a scheme given https://). On a refusal it returns the wire
// name of the first bad field, in Fields order, and an error wrapping one of
// ErrTooLong, ErrCharacters, ErrPhone, ErrEmail or ErrWebsite. A blank field
// is always fine.
func Normalize(d Details) (Details, string, error) {
	var out Details
	for _, f := range Fields {
		v, err := normalizeField(f, d.Get(f))
		if err != nil {
			return Details{}, f, err
		}
		out.Set(f, v)
	}
	return out, "", nil
}

func normalizeField(field, v string) (string, error) {
	if strings.TrimSpace(v) == "" {
		return "", nil
	}
	max := MaxAddressRunes
	switch field {
	case "contact_name":
		max = MaxContactNameRunes
	case "phone":
		max = MaxPhoneLen
	case "email":
		max = MaxEmailLen
	case "website":
		max = MaxWebsiteLen
	}
	s, err := config.NormalizeLine(v, max)
	switch {
	case errors.Is(err, config.ErrStoreNameTooLong):
		return "", ErrTooLong
	case err != nil:
		return "", ErrCharacters
	}
	switch field {
	case "phone":
		if len(s) > MaxPhoneLen || !validPhone(s) {
			return "", ErrPhone
		}
	case "email":
		if len(s) > MaxEmailLen {
			return "", ErrTooLong
		}
		addr, err := mail.ParseAddress(s)
		if err != nil || addr.Name != "" || addr.Address != s {
			return "", ErrEmail
		}
	case "website":
		if !strings.Contains(s, "://") {
			s = "https://" + s
		}
		if len(s) > MaxWebsiteLen {
			return "", ErrTooLong
		}
		u, err := url.Parse(s)
		if err != nil || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) ||
			u.Host == "" || u.User != nil || u.Opaque != "" {
			return "", ErrWebsite
		}
	}
	return s, nil
}

// validPhone: digits, spaces and + ( ) - . only, with at least one digit
// (ut-cloud's validProfilePhone).
func validPhone(s string) bool {
	return strings.ContainsFunc(s, unicode.IsDigit) && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < '0' || r > '9') && !strings.ContainsRune("+()-. ", r)
	})
}

// Report builds the check-in's shop_details block from the stored settings
// (architect §2.4, wire contract till-shop-details-v1):
//   - sharing on and at least one valid filled field:
//     {"sharing":"on","notice_version":..,"values":{field: value}};
//   - sharing off while a withdrawal is pending: {"sharing":"off",
//     "notice_version":..} and withdraw=true;
//   - anything else: nil (the key is omitted).
//
// A stored value that no longer validates is left out, never sent.
func Report(get func(string) string) (block map[string]any, withdraw bool) {
	nv := strings.TrimSpace(get(KeyNoticeVersion))
	if nv == "" {
		nv = NoticeVersion
	}
	switch strings.TrimSpace(get(KeySharing)) {
	case SharingOn:
		values := map[string]string{}
		for _, f := range Fields {
			if v, err := normalizeField(f, Value(get, f)); err == nil && v != "" {
				values[f] = v
			}
		}
		if len(values) == 0 {
			return nil, false
		}
		// The shop type rides along only when set (an older report is unchanged).
		if st := strings.TrimSpace(get(KeyShopType)); st != "" && validShopTypeKey(st) {
			values["shop_type"] = st
		}
		return map[string]any{"sharing": SharingOn, "notice_version": nv, "values": values}, false
	case SharingOff:
		if strings.TrimSpace(get(KeyWithdrawPending)) == "true" {
			return map[string]any{"sharing": SharingOff, "notice_version": nv}, true
		}
	}
	return nil, false
}

// StripValues is the stop switch's rule (ADR-0238 d5): no tier-2 value
// leaves the till, but a pending withdrawal still does. nil when nothing is
// left to send.
func StripValues(block map[string]any) map[string]any {
	if block == nil || block["sharing"] != SharingOff {
		return nil
	}
	out := map[string]any{"sharing": SharingOff}
	if nv, ok := block["notice_version"]; ok {
		out["notice_version"] = nv
	}
	return out
}

// IsWithdrawal reports whether a device-report value is a withdrawal block.
func IsWithdrawal(v any) bool {
	m, ok := v.(map[string]any)
	return ok && m["sharing"] == SharingOff
}

// RequiredFields are the tier-2 fields the Shop details form insists on
// (the website is optional). The country and the town or city are required
// too; they are not tier-2 wire fields, so Missing takes them separately.
var RequiredFields = []string{"postcode", "line1", "city", "contact_name", "phone", "email"}

// Missing lists, in form order, the required fields that are blank. country
// and city are the shop's country code and town or city. It is used by the
// Shop details form's Save only: nothing in selling depends on it.
func Missing(country, city string, d Details) []string {
	blank := func(s string) bool { return strings.TrimSpace(s) == "" }
	var out []string
	if blank(country) {
		out = append(out, "country")
	}
	for _, f := range []string{"postcode", "line1"} {
		if blank(d.Get(f)) {
			out = append(out, f)
		}
	}
	if blank(city) {
		out = append(out, "city")
	}
	for _, f := range []string{"contact_name", "phone", "email"} {
		if blank(d.Get(f)) {
			out = append(out, f)
		}
	}
	return out
}

// validShopTypeKey is the wire rule for values.shop_type: [a-z0-9][a-z0-9_-]{0,39}.
func validShopTypeKey(s string) bool {
	if s == "" || len(s) > 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || (i > 0 && (c == '_' || c == '-'))
		if !ok {
			return false
		}
	}
	return true
}
