// Package noticeread holds the pure parts of the "notice read" screen
// (ut-docs#7716, epic #7714, ADR-0238 amendment 2026-12-04): the settings
// keys, the notice versions, the reminder cadence and the check-in block.
//
// It imports nothing from the rest of the till so internal/data can register
// the keys and internal/cloudsync can build the block without a cycle; a
// test pins the version ids to enroll.NoticeVersion and
// shopdetails.NoticeVersion.
//
// The screen never blocks: nothing here decides whether a sale may happen.
package noticeread

// Notice versions a receipt is for. CheckinVersion = enroll.NoticeVersion,
// DetailsVersion = shopdetails.NoticeVersion (pinned by a test).
const (
	CheckinVersion = "checkin-notice-v4"
	DetailsVersion = "shop-details-notice-v1"
	ScreenVersion  = "notice-read-v1"
)

// Surfaces a receipt can be pressed on.
const (
	SurfaceWizard       = "wizard"
	SurfaceUpdatePrompt = "update_prompt"
	SurfaceSettings     = "settings"
)

// ActorSetup is the actor role of a receipt made in the setup wizard, where
// nobody is signed in yet (also stored as read_by); ActorManager otherwise.
const (
	ActorSetup   = "setup"
	ActorManager = "manager"
)

// Routes, audit actions and the check-in field.
const (
	PathPage       = "/notice-read"
	PathConfirm    = "/api/notice-read/confirm"
	PathLater      = "/api/notice-read/later"
	PathSharing    = "/api/notice-read/sharing"
	PathBanner     = "/ui/notice-read-banner"
	AuditRead      = "notice_read"
	AuditPostponed = "notice_read_postponed"
	CheckinField   = "notice_read"
)

// Settings keys. All are shop-wide (shop. family) and tier "never": they
// never ride the full report's till_settings block and no cloud directive
// writes them. read_by is local only.
const (
	KeyReadCheckinVersion = "shop.notice.read_checkin_version"
	KeyReadDetailsVersion = "shop.notice.read_details_version"
	KeyReadScreenVersion  = "shop.notice.read_screen_version"
	KeyReadLocale         = "shop.notice.read_locale"
	KeyReadAt             = "shop.notice.read_at"
	KeyReadSurface        = "shop.notice.read_surface"
	KeyReadBy             = "shop.notice.read_by"
	KeyReadAppVersion     = "shop.notice.read_app_version"
	KeyReadDeviceID       = "shop.notice.read_device_id"
	KeyPromptFor          = "shop.notice.prompt_for"
	KeyFirstShownAt       = "shop.notice.first_shown_at"
	KeyShownCount         = "shop.notice.shown_count"
	KeyPostponedCount     = "shop.notice.postponed_count"
	KeyLastPostponedAt    = "shop.notice.last_postponed_at"
	KeyLastPromptAt       = "shop.notice.last_prompt_at"
	KeyPostponedUntil     = "shop.notice.postponed_until"
)

// AllKeys lists every key, in a stable order.
func AllKeys() []string {
	return []string{
		KeyReadCheckinVersion, KeyReadDetailsVersion, KeyReadScreenVersion, KeyReadLocale,
		KeyReadAt, KeyReadSurface, KeyReadBy, KeyReadAppVersion, KeyReadDeviceID,
		KeyPromptFor, KeyFirstShownAt, KeyShownCount, KeyPostponedCount,
		KeyLastPostponedAt, KeyLastPromptAt, KeyPostponedUntil,
	}
}

// Pair is the notice-version pair a receipt and the counters belong to.
func Pair() string { return CheckinVersion + "|" + DetailsVersion }
