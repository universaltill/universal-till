package termsnotice

// The ask to accept (ADR-0289 amendment 2026-12-31): the cloud has no
// acceptance on record for this shop and says so in the same pull, as an
// entry with accept_required. It uses the page, the cadence and the rules of a
// change notice, so it never blocks a sale. It is settled by an acceptance or by
// the answer "Use the till without the cloud" (choice.go), never by "I have
// read this", pressed before the till was updated.

import (
	"sort"
	"time"
)

// AcceptVersion is the Merchant Terms version this build can take an
// acceptance of. It equals enroll.TermsVersion (pinned by a test there).
const AcceptVersion = "merchant-terms-v1.0"

const AuditAccepted = "terms_accepted"

// cleanAsk keeps the ask only when this build can take the acceptance: the
// terms version it knows, and an agreement with its version and address.
// Otherwise the entry's own text is shown, which says where to accept.
func cleanAsk(n *Notice) {
	if n.AcceptRequired && n.Kind == KindAcceptance && n.Version == AcceptVersion && idRe.MatchString(n.DPAVersion) && checkURL(n.DPAURL) == nil {
		return
	}
	n.AcceptRequired, n.DPAVersion, n.DPAURL = false, "", ""
}

// Settled reports whether nothing more is asked of a manager for n.
func Settled(n Notice, e Entry) bool { return isRead(n, e) }

// AskedAgain voids the acceptances the cloud confirmed and yet asks for again
// in a later pull: it has no record of them, or the agreement moved on.
func AskedAgain(st State, items []Notice) (State, bool) {
	changed := false
	for _, n := range items {
		if e := st[n.ID]; n.AcceptRequired && e.AcceptedAt != "" && e.AcceptedSent {
			st, changed = VoidAcceptance(st, Acceptance{NoticeID: n.ID, At: e.AcceptedAt}), true
		} else if n.AcceptRequired && e.DeclinedAt != "" && e.DeclinedSent {
			e.DeclinedAt, e.DeclinedBy, e.DeclinedRole, e.DeclinedSent = "", "", "", false
			st, changed = st.with(n.ID, e), true
		}
	}
	return st, changed
}

// AcceptInput is one press of "Accept" with the box ticked.
type AcceptInput struct {
	Now        time.Time
	By         string // local user id (the approver's after an elevation); never leaves the till
	Role       string // as ShownInput.Role; "" after an elevation
	Locale     string // language the page was shown in
	AppVersion string
	TextSHA256 string // the English text it was given to, "" = not the window
	InSettings bool   // accepted in the Settings card, which is its own showing
}

// Accept records the acceptance. The first one stays. Refused (false, the
// state unchanged) for a notice that does not ask, and when no showing is
// stored, unless it was accepted in Settings.
func Accept(st State, n Notice, in AcceptInput) (State, bool) {
	e := st[n.ID]
	if !n.AcceptRequired || (!WasShown(e) && !in.InSettings) || e.AcceptedAt != "" {
		return st, false
	}
	e.Version = n.Version
	e.AcceptedAt, e.AcceptedBy, e.AcceptedRole, e.AcceptedLocale, e.AcceptedApp = stamp(in.Now), in.By, in.Role, in.Locale, in.AppVersion
	e.AcceptedDPA, e.AcceptedText, e.AcceptedSent = n.DPAVersion, in.TextSHA256, false
	if in.TextSHA256 != "" && e.ChoiceShownAt != "" {
		e.ChoiceSHA256 = in.TextSHA256
	}
	return st.with(n.ID, e), true
}

// Acceptance is what the till sends the cloud: never who.
type Acceptance struct {
	NoticeID, Version, DPAVersion, Locale, AppVersion, TextSHA256 string
	At                                                            string // RFC 3339, this till's clock
}

// PendingAcceptances lists the acceptances the cloud has not confirmed.
func PendingAcceptances(st State) []Acceptance {
	var out []Acceptance
	for id, e := range st {
		if e.AcceptedAt != "" && !e.AcceptedSent {
			out = append(out, Acceptance{NoticeID: id, Version: e.Version, DPAVersion: e.AcceptedDPA, Locale: e.AcceptedLocale, AppVersion: e.AcceptedApp, TextSHA256: e.AcceptedText, At: e.AcceptedAt})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NoticeID < out[j].NoticeID })
	return out
}

// MarkAccepted records that the cloud has the acceptance.
func MarkAccepted(st State, a Acceptance) State {
	e := st[a.NoticeID]
	if e.AcceptedAt == "" || e.AcceptedAt != a.At {
		return st
	}
	e.AcceptedSent = true
	return st.with(a.NoticeID, e)
}

// VoidAcceptance drops an acceptance the cloud did not take because the
// agreement has a newer version: the shop is asked again, at the next
// sign-in. The showing stays recorded.
func VoidAcceptance(st State, a Acceptance) State {
	e := st[a.NoticeID]
	if e.AcceptedAt == "" || e.AcceptedAt != a.At {
		return st
	}
	e.AcceptedAt, e.AcceptedBy, e.AcceptedRole, e.AcceptedLocale, e.AcceptedApp, e.AcceptedDPA, e.AcceptedText = "", "", "", "", "", "", ""
	e.LaterCount, e.LastPromptAt = 0, ""
	return st.with(a.NoticeID, e)
}
