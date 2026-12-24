package httpx

import "sync/atomic"

// PartnerNoticeInBuild says whether this till release tells a reporter that the
// shop's support partner can read the report (ut-docs#8757). It is the one
// place that decides it: off, the report panel shows no notice and a report
// carries no marker, so the cloud keeps it staff-only whatever its own switch
// (partner_bug_reports_enabled) says. A partner reads a report only with both.
//
// Turn it on only with the wording Legal approved, in a till release, together
// with the help topic bug-reporting and its screenshots. If the approved text
// tells the reporter something else, raise partnerNoticeVersion here and in
// ut-cloud (bugreports.partnerNoticeVersions).
//
// It moves to the check-in's feature_flags once a till receives those
// (ut-docs#7385).
const PartnerNoticeInBuild = false

const partnerNoticeVersion = "1"

var partnerNoticeOn atomic.Bool

func init() { partnerNoticeOn.Store(PartnerNoticeInBuild) }

// PartnerNotice is the text the report panel shows and the version it sends.
type PartnerNotice struct{ Text, Version string }

// PartnerNoticeFor returns the notice in exactly this language, or nil when the
// build does not carry it or the language has no text of its own: an English
// text on a Persian till tells nobody anything.
func PartnerNoticeFor(locale string) *PartnerNotice {
	if !partnerNoticeOn.Load() {
		return nil
	}
	text, ok := TExact(locale, "issuereport.partner_notice")
	if !ok || text == "" {
		return nil
	}
	return &PartnerNotice{Text: text, Version: partnerNoticeVersion}
}

// SetPartnerNoticeForTest turns the notice on or off for a test, or for the
// browser tests' own till (e2e/partner_notice_till). Shipped code never calls
// it (TestPartnerNoticeIsSetOnlyByTests).
func SetPartnerNoticeForTest(on bool) (restore func()) {
	was := partnerNoticeOn.Swap(on)
	return func() { partnerNoticeOn.Store(was) }
}
