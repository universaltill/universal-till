package httpx

import (
	"strings"
	"sync/atomic"
)

// PartnerNoticeInBuild says whether this till release tells a reporter that the
// shop's support partner can read the report (ut-docs#8757). It is the one
// place that decides it: off, the report panel shows no notice and a report
// carries no marker, so the cloud keeps it staff-only whatever its own switch
// (partner_bug_reports_enabled) says. A partner reads a report only with both.
//
// Turn it on only with the wording Legal approved, in a till release, together
// with the help topic bug-reporting and its screenshots. If the approved text
// tells the reporter something else, give it a new key (_v2) and add that
// version in ut-cloud (bugreports.partnerNoticeVersions).
//
// It moves to the check-in's feature_flags once a till receives those
// (ut-docs#7385).
const PartnerNoticeInBuild = false

// partnerNoticeTextID is the text and names its version: a new wording gets a new
// key, so an old translation is never sent as the new version.
const partnerNoticeTextID = "issuereport.partner_notice_v1"

// partnerConfirmTextID is the box a person ticks under that text (ut-docs#8773).
// It goes with the same version.
const partnerConfirmTextID = "issuereport.partner_confirm_v1"

// partnerRefusedTextID says why a tick was taken back.
const partnerRefusedTextID = "issuereport.partner_confirm_refused"

var partnerNoticeVersion = strings.TrimPrefix(partnerNoticeTextID, "issuereport.partner_notice_v")

// PartnerNoticeOn starts as the constant. Only tests, and the browser tests'
// own till (e2e/partner_notice_till), store another value: shipped code never
// does (TestPartnerNoticeIsSetOnlyByTests).
var PartnerNoticeOn atomic.Bool

func init() { PartnerNoticeOn.Store(PartnerNoticeInBuild) }

// PartnerNotice is the text the report panel shows, the label of the box that
// confirms it, the reason shown for a refused tick, and the version a ticked
// box sends.
type PartnerNotice struct{ Text, Confirm, Refused, Version string }

// PartnerNoticeFor returns the notice in exactly this language, or nil when the
// build does not carry it or the language lacks one of its three texts: an English
// text on a Persian till tells nobody anything.
func PartnerNoticeFor(locale string) *PartnerNotice {
	if !PartnerNoticeOn.Load() {
		return nil
	}
	text, ok := TExact(locale, partnerNoticeTextID)
	if !ok || text == "" {
		return nil
	}
	confirm, ok := TExact(locale, partnerConfirmTextID)
	if !ok || confirm == "" {
		return nil
	}
	refused, ok := TExact(locale, partnerRefusedTextID)
	if !ok || refused == "" {
		return nil
	}
	return &PartnerNotice{Text: text, Confirm: confirm, Refused: refused, Version: partnerNoticeVersion}
}
