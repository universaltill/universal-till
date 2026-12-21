package cloudsync

import "strings"

// save_promotion / delete_promotion (ADR-0276, ADR-0255 class 3b): an edit
// made on my. is a CHANGE REQUEST the main till applies through its own
// promotions repo (validation, code uniqueness, the customer binding rule),
// then re-uploads with the next rev. Main till only (mainTillOnlyTypes).
// delete_promotion deactivates: a promotion is never hard-deleted (its
// redemption history stays). Not personal data, so the payload is plain and
// signed like every directive. The hook (pages.cloudSavePromotion) owns the
// value rules; this file only decodes the shape.

// PromotionDirective is a decoded save_promotion. Customer is nil when the
// payload leaves the binding alone (an absent key), a pointer to "" when it
// clears it.
type PromotionDirective struct {
	DirectiveID string
	Code        string
	Type        string // "amount" or "percent"
	// Value is minor units for "amount", basis points for "percent".
	Value       int64
	Description string
	// StartsAt and EndsAt are the shop's calendar days (YYYY-MM-DD) or "".
	StartsAt string
	EndsAt   string
	Customer *string
	IsActive bool
}

const maxPromotionCodeLen = 64

func decodeSavePromotion(d directive) (PromotionDirective, string) {
	p := payload(d.Payload)
	out := PromotionDirective{DirectiveID: d.ID, IsActive: true}
	code, ok := p.optStr("code")
	if !ok || code == nil || strings.TrimSpace(*code) == "" || len(*code) > maxPromotionCodeLen {
		return out, "missing or invalid code"
	}
	out.Code = strings.TrimSpace(*code)
	typ, ok := p.optStr("type")
	if !ok || typ == nil || (*typ != "amount" && *typ != "percent") {
		return out, "type must be amount or percent"
	}
	out.Type = *typ
	v, ok := p.optInt("value")
	if !ok || v == nil || *v <= 0 {
		return out, "missing or invalid value"
	}
	if out.Type == "percent" && *v > 10000 {
		return out, "a percent value is basis points, at most 10000"
	}
	out.Value = *v
	for _, f := range []struct {
		key string
		dst *string
	}{{"description", &out.Description}, {"starts_at", &out.StartsAt}, {"ends_at", &out.EndsAt}} {
		s, ok := p.optStr(f.key)
		if !ok {
			return out, "bad " + f.key
		}
		if s != nil {
			*f.dst = *s
		}
	}
	if len(out.Description) > 500 {
		return out, "description is too long"
	}
	if c, ok := p.optStr("customer_id"); !ok {
		return out, "bad customer_id"
	} else if c != nil {
		out.Customer = c
	}
	if a, ok := p.optBool("is_active"); !ok {
		return out, "bad is_active"
	} else if a != nil {
		out.IsActive = *a
	}
	return out, ""
}

func decodeDeletePromotion(d directive) (string, string) {
	code, ok := payload(d.Payload).optStr("code")
	if !ok || code == nil || strings.TrimSpace(*code) == "" {
		return "", "missing code"
	}
	return *code, ""
}
