package cloudsync

import (
	"context"

	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/noticeread"
)

// noticeLevel is the notice version a till's reports are built under.
type noticeLevel int

const (
	noticeV2 noticeLevel = iota // before v3: the v2 facts only
	noticeV3                    // v3 shown: + names, city, shop details (the fallback after an update)
	noticeV4                    // v4 shown: + the read receipt (ut-docs#7716)
)

// minimalKeysV4 is the allow-list under checkin-notice-v4: v3 plus the
// notice_read block. A golden test pins it.
var minimalKeysV4 = append(append([]string(nil), minimalKeysV3...), noticeread.CheckinField)

// noticeLevelOf maps the stored notice version to a level.
func noticeLevelOf(ctx context.Context, kv enroll.Settings) noticeLevel {
	switch {
	case enroll.NoticeShownCurrent(ctx, kv):
		return noticeV4
	case enroll.NoticeShown(ctx, kv):
		return noticeV3
	}
	return noticeV2
}

// addNoticeRead adds the receipt block to device when a manager pressed "I
// have read this" for the current notice pair. Only a till that showed v4 and
// whose shop has not stopped "Send usage facts" sends it; a replica never
// does (the receipt is shop-wide and the main till reports it). The block
// holds versions, locale, time, surface and the role; never who pressed.
func addNoticeRead(ctx context.Context, device map[string]any, settings enroll.Settings, level noticeLevel, stopped, isReplica bool) {
	if level != noticeV4 || stopped || isReplica {
		return
	}
	if b := noticeread.Load(ctx, settings).Block(); b != nil {
		device[noticeread.CheckinField] = b
	}
}
