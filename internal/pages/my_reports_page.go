package pages

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/issuereport"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// knownIssueReportStatuses is the set of statuses this till has translations
// for: "sent" is the local-only sentinel (uploaded, no cloud status seen
// yet); the rest are the cloud's own states (ut-docs#348 contract).
var knownIssueReportStatuses = map[string]bool{
	"sent": true, "received": true,
	"ready": true, "filed": true, "discarded": true,
}

// issueReportStatusKey maps a status string to its issuereport.status.*
// translation key. Guarded: the status comes from the cloud, and httpx's T
// falls back to returning an unknown key literally — so an unrecognized
// value (a newer cloud than this till) must map to the translated "unknown"
// string, never render as a raw dotted key.
func issueReportStatusKey(status string) string {
	// "transcribing" is a status an older cloud may still report for a report
	// that held a voice note (ut-docs#7817 removed voice): show it as received.
	if status == "transcribing" {
		status = "received"
	}
	if !knownIssueReportStatuses[status] {
		status = "unknown"
	}
	return "issuereport.status." + status
}

// knownGithubIssueStates is the set of FILED-TICKET states this till has
// translations for (ut-docs#1652), mirroring ut-cloud's githubissues.State*
// constants. Guarded for the same reason issueReportStatusKey is: the value
// arrives from the cloud, and a newer cloud can name a state this build has
// no string for.
var knownGithubIssueStates = map[string]bool{
	"open": true, "closed_completed": true, "closed_not_planned": true,
}

// issueReportDisplayStatusKey picks which status a row actually shows.
//
// `status` is the report's DELIVERY lifecycle and stops at "filed" — so from
// the moment a manager's report becomes a GitHub ticket, which is exactly
// when they start caring what happened to it, that column stopped moving
// forever (ut-docs#1648, reported by the product owner on a real tablet).
// When the cloud has told us the ticket's own state, that is the more useful
// answer and wins.
//
// An unknown or empty ticket state falls back to the delivery status rather
// than rendering something wrong or blank. Empty is the ordinary case in
// three distinct situations, none of them a fault: the report was never
// filed, the cloud predates ut-docs#1651 and sends no such field, or the
// cloud's refresher hasn't reached this ticket yet.
func issueReportDisplayStatusKey(status, ticketState string) string {
	if knownGithubIssueStates[ticketState] {
		return "issuereport.ticket." + ticketState
	}
	return issueReportStatusKey(status)
}

// myReportRow is one rendered row of /my-reports.
type myReportRow struct {
	ID             string
	Note           string
	CapturedAt     string
	capturedAtTime time.Time // sort key only; unexported so templates never see it
	StatusKey      string
	HadVideo       bool
	ImageCount     int
	// Failing and FailReasonKey are set only for a still-pending bundle
	// (ut-docs#637) that has crossed issuereport.UploadFailingThreshold, or
	// failed for a reason that can't self-resolve by waiting (an
	// unregistered till). A joined device still waiting for its own cloud
	// credential (ut-docs#3291) carries a FailReasonKey without Failing.
	Failing       bool
	FailReasonKey string
}

// registerMyReportsPage serves the manager-gated "My reports" list
// (ut-docs#348): every bug report this till has captured — uploaded (from
// the local issue_reports_sent table, with the last-known cloud status) or
// still pending/failing (ut-docs#637, from the local issuereport.Pending()
// bundle directory). Reads ONLY local state — never the network — so it
// works fully offline (statuses are refreshed in the background by
// cloudsync's tick; offline just means the last-known values keep showing).
// Manager-gated like the capture panel that links here: rows carry
// managers' free-text notes.
//
// ut-docs#1690: the view model deliberately does NOT carry the record's
// GithubIssueURL through to the template. universaltill/bug-reports (where
// filed tickets live) is private by design, so any operator who follows
// that link — signed out of GitHub, or signed in as themselves — gets a
// bare 404 and, worse, learns which org/repo we file their reports into.
// The status chip (StatusKey, via issueReportDisplayStatusKey) is the
// operator's real answer; the raw ticket URL stays in internal/data and
// cloudsync only, for a possible future sanitized status page (ut-docs#1418).
func registerMyReportsPage(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /my-reports", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "reports") {
			httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
			return
		}
		const rowLimit = 100
		repo := data.NewIssueReportsRepo(d.Db)
		reports, err := repo.ListSent(r.Context(), rowLimit)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}

		// ut-docs#1632: resolved once, unconditionally — CapturedAt below
		// needs it on every row, not just the overflow-count message.
		locale := httpx.ResolveLocale(w, r)

		// ut-docs#445: ListSent's rowLimit silently drops anything beyond
		// it with no indication more exist. This count is a purely LOCAL
		// SQLite read — zero network calls, same offline-first contract as
		// the rest of this page — so a failure here is only logged, never
		// worth 500ing an otherwise-successful page load over (same
		// non-fatal handling issuereport.Pending()'s error gets below).
		var moreNotShownText string
		if totalSent, cerr := repo.CountSent(r.Context()); cerr != nil {
			logging.L().Warnf("my-reports: counting sent issue reports: %v", cerr)
		} else if totalSent > rowLimit {
			moreNotShownText = fmt.Sprintf(httpx.T(locale, "issuereport.my_reports.more_not_shown"), totalSent-rowLimit)
		}
		sentRows := make([]myReportRow, 0, len(reports))
		sentIDs := make(map[string]bool, len(reports))
		for _, rec := range reports {
			sentIDs[rec.ID] = true
			sentRows = append(sentRows, myReportRow{
				ID:             rec.ID,
				Note:           rec.Note,
				CapturedAt:     httpx.FormatDateTime(rec.CapturedAt.Local(), locale),
				capturedAtTime: rec.CapturedAt,
				StatusKey:      issueReportDisplayStatusKey(rec.Status, rec.GithubIssueState),
				HadVideo:       rec.HadVideo,
				ImageCount:     rec.ImageCount,
			})
		}

		// ut-docs#637: a bundle that has never successfully uploaded never
		// reaches issue_reports_sent, so without this it's invisible here —
		// exactly the gap that ticket describes ("sees it sit at its local
		// status... with no way to tell 'on its way' from 'this will never
		// arrive'"). Merge in still-pending bundles from local disk (this
		// read never touches the network — same offline-first contract as
		// the rest of this page), at their own computed status. A listing
		// failure is only logged: one broken read must not 500 the whole
		// page when the (usually more numerous) already-sent rows loaded
		// fine.
		pending, perr := issuereport.Pending()
		if perr != nil {
			logging.L().Warnf("my-reports: listing pending issue reports: %v", perr)
		}
		// ut-docs#3291: a joined device (it has a main till) gets its own
		// cloud credential through the main till's vouch (ADR-0116 D3), so
		// "not registered" there is normally just waiting: never "finish
		// enrolling". It stays "waiting" while the main till has vouched
		// (the redeem is in flight) or for the first few failures; past
		// that it is flagged, since the main till may be unenrolled, too
		// old or unreachable. A settings read failure falls back to the
		// old text.
		vouched := enroll.CurrentStatus().ViaMainTill
		joined := false
		if d.Settings != nil {
			if v, _, serr := d.Settings.Get(r.Context(), "sync.primary_url"); serr == nil {
				joined = strings.TrimSpace(v) != ""
			}
		}
		pendingRows := make([]myReportRow, 0, len(pending))
		for _, b := range pending {
			// A successful upload's Discard normally removes the bundle from
			// disk in the same tick that adds its issue_reports_sent row, but
			// Discard itself can fail (logged, never fatal — see
			// uploadPendingIssueReports) and leave both behind briefly. Skip
			// the pending copy rather than rendering the same report twice —
			// once with its real cloud status, once as merely "pending".
			if sentIDs[b.Meta.ID] {
				continue
			}
			row := myReportRow{
				ID:             b.Meta.ID,
				Note:           b.Meta.Note,
				CapturedAt:     httpx.FormatDateTime(b.Meta.CreatedAt.Local(), locale),
				capturedAtTime: b.Meta.CreatedAt,
				HadVideo:       b.VideoPath != "",
				ImageCount:     len(b.ImagePaths),
			}
			switch {
			case b.Meta.UploadFailReason == issuereport.UploadFailReasonNotRegistered && joined &&
				(vouched || b.Meta.UploadFailCount < issuereport.UploadFailingThreshold):
				row.StatusKey = "issuereport.status.pending"
				row.FailReasonKey = "issuereport.status.pending_reason.joined_awaiting_credential"
			case b.Meta.UploadFailReason == issuereport.UploadFailReasonNotRegistered && joined:
				row.Failing = true
				row.StatusKey = "issuereport.status.failing"
				row.FailReasonKey = "issuereport.status.failing_reason.joined_no_access"
			case b.Meta.UploadFailReason == issuereport.UploadFailReasonNotRegistered:
				// Can't self-resolve by waiting — needs the shop owner to
				// finish enrolment — so flag it from the very first failed
				// attempt rather than waiting out the threshold below.
				row.Failing = true
				row.StatusKey = "issuereport.status.failing"
				row.FailReasonKey = "issuereport.status.failing_reason.not_registered"
			case b.Meta.UploadFailReason == issuereport.UploadFailReasonRejected:
				// The cloud refused this exact report for good (ut-docs#7817,
				// e.g. an old voice-only report): it is not re-sent, so flag
				// it now rather than after the retry threshold.
				row.Failing = true
				row.StatusKey = "issuereport.status.failing"
				row.FailReasonKey = "issuereport.status.failing_reason.rejected"
			case b.Meta.UploadFailCount >= issuereport.UploadFailingThreshold:
				row.Failing = true
				row.StatusKey = "issuereport.status.failing"
				row.FailReasonKey = "issuereport.status.failing_reason.other"
			default:
				row.StatusKey = "issuereport.status.pending"
			}
			pendingRows = append(pendingRows, row)
		}
		// Newest-captured first within each group. Stable: captured_at is
		// only second-precision (parseStoredTime), so two rows can tie — an
		// unstable sort would let their relative order (ListSent's own DESC
		// ordering, for the sent ones) flip between renders for no reason.
		byCapturedDesc := func(rs []myReportRow) func(i, j int) bool {
			return func(i, j int) bool { return rs[i].capturedAtTime.After(rs[j].capturedAtTime) }
		}
		sort.SliceStable(sentRows, byCapturedDesc(sentRows))
		sort.SliceStable(pendingRows, byCapturedDesc(pendingRows))

		// ut-docs#642: the merged list can exceed rowLimit (pending bundles
		// are added on top of an already-capped sent list), so something has
		// to give to keep the page's "most recent N" promise. A naive
		// time-only truncation would drop whichever rows are oldest —
		// including an old, long-failing pending bundle, hidden from the
		// operator exactly when it matters most. Prioritize pending/failing
		// rows instead: reserve their room in the cap first (a healthy till
		// has none pending, so in practice this costs nothing), then fill
		// whatever capacity remains with the most recent sent rows.
		if len(pendingRows) > rowLimit {
			pendingRows = pendingRows[:rowLimit]
		}
		sentCapacity := rowLimit - len(pendingRows)
		if sentCapacity < 0 {
			sentCapacity = 0
		}
		if len(sentRows) > sentCapacity {
			sentRows = sentRows[:sentCapacity]
		}

		rows := make([]myReportRow, 0, len(sentRows)+len(pendingRows))
		rows = append(rows, sentRows...)
		rows = append(rows, pendingRows...)
		sort.SliceStable(rows, byCapturedDesc(rows))

		httpx.Render("ui/pages/my_reports.html", map[string]any{
			"title":            httpx.T(httpx.RequestLocale(r), "page.title.my_reports"),
			"theme":            d.ResolvedTheme(r),
			"menuItems":        d.MenuSnapshot(),
			"Rows":             rows,
			"MoreNotShownText": moreNotShownText,
		})(w, r)
	})
}
