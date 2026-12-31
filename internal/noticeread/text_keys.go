package noticeread

// NoticeTextKeys is every line of the privacy and registration notices, on any
// surface (ut-docs#9045). A notice shows wholly in one language: when any of
// these has no text in it, all of them show in English, and the read record
// says so (httpx.NoticeLocale). A new notice line belongs here; reminders,
// buttons after the fact and the choice block do not.
var NoticeTextKeys = []string{
	"notice.read.title",
	"notice.read.lead",
	"notice.read.sent_heading",
	"notice.read.sent",
	"notice.read.sent_wizard",
	"notice.read.why_heading",
	"notice.read.why",
	"notice.read.never_heading",
	"notice.read.never",
	"notice.read.stop_heading",
	"notice.read.stop_v2",
	"notice.read.stop_wizard_v2",
	"notice.read.full_heading",
	"notice.read.effect",
	"notice.read.receipt",
	"notice.read.receipt_setup",
	"notice.read.confirm",
	"registration.notice.v3.title",
	"registration.notice.v3.body",
	"registration.notice.v4.receipt",
	"registration.notice.v3.fields",
	"registration.notice.v3.required",
	"registration.notice.v3.purpose",
	"registration.notice.v3.retention",
	"registration.notice.v3.availability",
	"registration.notice.v4.stop_hint",
	"registration.notice.v3.controller",
}

// ShareNoticeTextKeys is every line of the notice beside the shop's contact
// details: what sharing them means and how to stop (wizard, Settings > Shop
// details, the notice-read choice block). It is its own group with the same
// rule: a gap here does not turn the privacy notice English, nor the reverse.
// A new line of that notice belongs here.
var ShareNoticeTextKeys = []string{
	"setup.details.share_heading",
	"setup.details.share_label",
	"setup.details.share_notice",
	"setup.details.share_stop",
	"setup.details.share_more",
	"setup.details.kept_local",
	"setup.details.contact_name_hint",
	"settings.shop_details.unshare_confirm",
	"settings.shop_details.paid_statement",
	"settings.shop_details.paid_notice",
	"settings.shop_details.status_off",
	"settings.shop_details.remove_hint",
}
