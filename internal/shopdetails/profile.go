package shopdetails

// Two-way sync of the shop details with the cloud profile (my.universaltill.com),
// till side (ut-docs#7725, contract temp/contract-shop-details-sync.md).
//
//   - The check-in answer's cloud_profile is stored verbatim (values,
//     updated_at, rev) under KeyCloudProfile (ParseAnswerProfile, Encode).
//   - Rule everywhere: the till's own value wins per field; the cloud fills a
//     field only where the till has none (FillEmpty). No clock is compared.
//   - A my. edit arrives as the save_shop_details directive; ApplyRequest
//     applies a requested field only if the till has not changed it since it
//     last saw the cloud copy (mine == known, or mine is empty).

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
)

// KeyShopType is the shop type setting (a template id such as "barber"); it
// rides the report only when set.
const KeyShopType = "shop.type"

// ProfileFields are the fields the cloud profile holds that the till stores as
// shop details: the wire fields (the standard address included) and the city.
// The country is never filled or changed from the cloud copy (it selects tiers
// and templates).
func ProfileFields() []string { return append(append([]string{}, Fields...), "city") }

// ParseAnswerProfile reads cloud_profile out of the answer's raw
// data.shop_details. ok is false when it is absent, empty (rev 0) or malformed.
func ParseAnswerProfile(raw json.RawMessage) (CloudCopy, bool) {
	var a struct {
		Profile *struct {
			Rev       int64             `json:"rev"`
			UpdatedAt string            `json:"updated_at"`
			Values    map[string]string `json:"values"`
		} `json:"cloud_profile"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &a) != nil || a.Profile == nil || a.Profile.Rev <= 0 {
		return CloudCopy{}, false
	}
	c := CloudCopy{Rev: a.Profile.Rev, Values: map[string]string{}}
	c.UpdatedAt, _ = time.Parse(time.RFC3339, a.Profile.UpdatedAt)
	for k, v := range a.Profile.Values {
		if len(k) <= 40 && len(v) <= 2048 {
			c.Values[k] = v
		}
	}
	return c, true
}

// Encode is the stored form of KeyCloudProfile.
func (c CloudCopy) Encode() string {
	out := struct {
		Values    map[string]string `json:"values"`
		UpdatedAt string            `json:"updated_at,omitempty"`
		Rev       int64             `json:"rev"`
	}{Values: c.Values, Rev: c.Rev}
	if !c.UpdatedAt.IsZero() {
		out.UpdatedAt = c.UpdatedAt.UTC().Format(time.RFC3339)
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// tillValue reads one profile field from the till's settings.
func tillValue(get func(string) string, field string) string {
	if field == "city" {
		return strings.TrimSpace(get(KeyCity))
	}
	return strings.TrimSpace(Value(get, field))
}

func settingKeyFor(field string) string {
	if field == "city" {
		return KeyCity
	}
	return SettingKey(field)
}

func validProfileValue(field, v string) (string, bool) {
	if field == "city" {
		s := strings.TrimSpace(v)
		if s == "" || len([]rune(s)) > 80 || strings.ContainsAny(s, "\r\n\x00") {
			return "", false
		}
		return s, true
	}
	n, err := normalizeField(field, v)
	return n, err == nil && n != ""
}

// FillEmpty returns the settings to write so the cloud's values fill the
// till's EMPTY fields (till wins where it has a value; a cloud value that does
// not validate is skipped).
func FillEmpty(get func(string) string, cloud CloudCopy) map[string]string {
	kv := map[string]string{}
	for _, f := range ProfileFields() {
		if tillValue(get, f) != "" {
			continue
		}
		if v, ok := validProfileValue(f, cloud.Values[f]); ok {
			kv[settingKeyFor(f)] = v
		}
	}
	return kv
}

// Errors of ApplyRequest.
var (
	ErrStale = errors.New("shopdetails: the request was made from an older version")
)

// RequestAllowed are the keys a save_shop_details request may carry.
var RequestAllowed = map[string]bool{"company": true, "line1": true, "line2": true, "line3": true, "line4": true, "region": true,
	"postcode": true, "city": true, "country": true, "contact_name": true, "phone": true, "email": true, "website": true, "shop_type": true}

// ApplyRequest decides a my. edit. known is the stored cloud copy (what the
// till last saw). For each requested field: apply it when the till's value
// equals known or is empty, otherwise keep the till's value. A value that
// fails validation fails the whole request (nothing is applied). country and
// shop_type are never changed here (they change tiers and templates) and are
// reported as kept. baseRev older than the stored rev is ErrStale.
func ApplyRequest(get func(string) string, known CloudCopy, baseRev int64, requested map[string]string) (kv map[string]string, applied, kept []string, field string, err error) {
	if known.Rev > 0 && baseRev < known.Rev {
		return nil, nil, nil, "", ErrStale
	}
	kv = map[string]string{}
	keys := make([]string, 0, len(requested))
	for k := range requested {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, f := range keys {
		if !RequestAllowed[f] {
			return nil, nil, nil, f, errors.New("shopdetails: unknown field")
		}
		if f == "country" || f == "shop_type" {
			kept = append(kept, f)
			continue
		}
		want := strings.TrimSpace(requested[f])
		if want != "" {
			v, ok := validProfileValue(f, want)
			if !ok {
				return nil, nil, nil, f, errors.New("shopdetails: invalid value")
			}
			want = v
		}
		mine := tillValue(get, f)
		switch {
		case mine == want:
			// nothing to change, and not a conflict
		case mine == "" || mine == strings.TrimSpace(known.Values[f]):
			kv[settingKeyFor(f)] = want
			applied = append(applied, f)
		default:
			kept = append(kept, f)
		}
	}
	return kv, applied, kept, "", nil
}

// PaidDefaultSharing is get with an undecided sharing choice read as "on" for
// a paid shop (ADR-0255: a paid shop's details are held in the cloud). An
// explicit "off" is always honoured.
func PaidDefaultSharing(get func(string) string, paid bool) func(string) string {
	if !paid {
		return get
	}
	return func(k string) string {
		v := get(k)
		if k == KeySharing && strings.TrimSpace(v) == "" {
			return SharingOn
		}
		return v
	}
}
