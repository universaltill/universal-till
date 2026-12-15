package enroll

import (
	"context"
	"testing"
	"time"
)

// checkin-notice-v4 (ut-docs#7716, ADR-0238 amendment 2026-12-04): the v3
// fallback is a release blocker. A till that showed v3 keeps sending the v3
// facts, nobody goes silent on update.

func shownKV(version string) *fakeKV {
	kv := newFakeKV()
	_ = kv.Set(context.Background(), keySetupCompleted, "true")
	_ = kv.Set(context.Background(), KeyNoticeShownAt, "2025-01-01T00:00:00Z") // fixed-date:ok stored string, never compared with the clock
	_ = kv.Set(context.Background(), KeyNoticeVersion, version)
	return kv
}

func TestNoticeV4_VersionIds(t *testing.T) {
	if NoticeVersion != "checkin-notice-v4" || NoticeVersionV3 != "checkin-notice-v3" {
		t.Fatalf("NoticeVersion=%q NoticeVersionV3=%q", NoticeVersion, NoticeVersionV3)
	}
}

// T1: v3 shown -> NoticeShown true (names still allowed), not current.
func TestNoticeV4_V3Fallback(t *testing.T) {
	ctx := t.Context()
	kv := shownKV(NoticeVersionV3)
	if !NoticeShown(ctx, kv) {
		t.Error("v3 till: NoticeShown = false, want true (fallback)")
	}
	if NoticeShownCurrent(ctx, kv) {
		t.Error("v3 till: NoticeShownCurrent = true, want false")
	}
	v4 := shownKV(NoticeVersion)
	if !NoticeShown(ctx, v4) || !NoticeShownCurrent(ctx, v4) {
		t.Error("v4 till: want both true")
	}
	v2 := shownKV(NoticeVersionV2)
	if NoticeShown(ctx, v2) || NoticeShownCurrent(ctx, v2) {
		t.Error("v2 till: want both false (v2 keeps sending only the v2 facts)")
	}
	if NoticeShown(ctx, newFakeKV()) || NoticeShownCurrent(ctx, newFakeKV()) {
		t.Error("empty till: want both false")
	}
}

// Reporting guard accepts v4, v3 and v2.
func TestNoticeV4_ReportingGuardAcceptsV2V3V4(t *testing.T) {
	for _, v := range []string{NoticeVersion, NoticeVersionV3, NoticeVersionV2} {
		if !noticeVersionReports(v) {
			t.Errorf("noticeVersionReports(%q) = false", v)
		}
	}
	if noticeVersionReports("checkin-notice-v1") {
		t.Error("v1 reports")
	}
}

// T4: marking moves v3 -> v4, keeps the v3 time, kicks the loop once.
func TestNoticeV4_MarkMovesV3ToV4(t *testing.T) {
	ctx := t.Context()
	kv := shownKV(NoticeVersionV3)
	select { // drain
	case <-autoKick:
	default:
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := MarkNoticeShown(ctx, kv, now); err != nil {
		t.Fatal(err)
	}
	if kv.get(KeyNoticeVersion) != "checkin-notice-v4" {
		t.Errorf("version = %q, want checkin-notice-v4", kv.get(KeyNoticeVersion))
	}
	if kv.get(KeyNoticeShownAt) != now.Format(time.RFC3339) {
		t.Errorf("shown_at = %q, want the v4 time", kv.get(KeyNoticeShownAt))
	}
	if kv.get(KeyNoticeShownV3At) != "2025-01-01T00:00:00Z" { // fixed-date:ok stored string
		t.Errorf("v3 time = %q, want kept", kv.get(KeyNoticeShownV3At))
	}
	if len(autoKick) != 1 {
		t.Errorf("kicks pending = %d, want 1", len(autoKick))
	}
	// idempotent on v4: the first v4 time is kept
	if err := MarkNoticeShown(ctx, kv, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if kv.get(KeyNoticeShownAt) != now.Format(time.RFC3339) {
		t.Error("second mark moved the v4 time")
	}
	if kv.get(KeyNoticeShownV3At) != "2025-01-01T00:00:00Z" { // fixed-date:ok stored string
		t.Error("v3 time overwritten")
	}
}

// v2 -> v4 keeps the v2 time (existing evidence).
func TestNoticeV4_V2KeepsV2Time(t *testing.T) {
	kv := shownKV(NoticeVersionV2)
	if err := MarkNoticeShown(t.Context(), kv, time.Now()); err != nil {
		t.Fatal(err)
	}
	if kv.get(KeyNoticeShownV2At) != "2025-01-01T00:00:00Z" || kv.get(KeyNoticeShownV3At) != "" { // fixed-date:ok stored string
		t.Errorf("v2=%q v3=%q", kv.get(KeyNoticeShownV2At), kv.get(KeyNoticeShownV3At))
	}
}
