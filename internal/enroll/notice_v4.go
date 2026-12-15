package enroll

import "context"

// checkin-notice-v4 (ut-docs#7716, ADR-0238 amendment 2026-12-04): v3's text
// unchanged plus one sentence about the "I have read this" receipt. Kept in
// its own file so the v4 step stays a small hunk in auto.go.

// NoticeVersionV3 is the previous notice. A till that showed it keeps sending
// exactly what v3 listed (names, city, shop details) until it shows v4: no
// shop goes silent on update (the v3 fallback, release blocker).
const NoticeVersionV3 = "checkin-notice-v3"

// KeyNoticeShownV3At keeps when this till showed v3 once it moved to v4
// (KeyNoticeShownAt then holds the v4 time).
const KeyNoticeShownV3At = "registration.notice_shown_v3_at"

// NoticeShownCurrent reports whether exactly the current notice (v4) was
// shown on this till. Only then may the read receipt leave the till.
func NoticeShownCurrent(ctx context.Context, kv Settings) bool {
	get := kvGetter(ctx, kv)
	return get(KeyNoticeShownAt) != "" && get(KeyNoticeVersion) == NoticeVersion
}
