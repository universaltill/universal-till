package pages

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/issuereport"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// issueReportMaxBytes caps the combined multipart upload (optional screen
// recording + screenshots + note). A 60s screen recording at modest bitrate
// comfortably fits well under this; generous enough that a manager isn't
// fighting the tool, small enough to bound one till's local disk use per
// report.
const issueReportMaxBytes = 32 << 20

// isAvailableLocale reports whether locale is one of the shipped translation
// locales (httpx.AvailableLocales) — the same set the UI's own language
// switcher offers. Empty is never "available" here (it already means
// "unknown/auto-detect" to every downstream consumer of this value), and an
// unwired translator (e.g. a test that never called httpx.InitI18n) makes
// everything unavailable rather than trusting an unchecked value through.
func isAvailableLocale(locale string) bool {
	if locale == "" {
		return false
	}
	for _, l := range httpx.AvailableLocales() {
		if l == locale {
			return true
		}
	}
	return false
}

// readCappedOrReject reads at most limit bytes and errors if the source had
// more: io.LimitReader alone would silently truncate an oversized recording
// into a corrupted, unplayable file while the till still reports "Saved" —
// reading one byte past the cap turns that silent corruption into a clear
// 400 instead.
func readCappedOrReject(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("exceeds %d byte limit", limit)
	}
	return data, nil
}

// issueReportingAction is the one permission action the /report-issue page,
// its chip and its API gate on. The /menu tile's uislot.CoreMenu VisibleIf
// must name the same action (ut-docs#3135;
// TestReportIssueTile_GateMatchesPageAction pins it).
const issueReportingAction = "issue_reporting"

// registerIssueReportPage serves the manager-gated "report an issue" panel
// (ADR-0022, spec 012; voice removed by ut-docs#7817): capture a typed
// description + optional screen recording and screenshots, save locally
// regardless of connectivity, queue for cloud upload. Not reachable from the self-order kiosk surface — staff-operated
// tills and back-office only.
func registerIssueReportPage(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("/report-issue", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, issueReportingAction) {
			httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
			return
		}
		httpx.Render("ui/pages/report_issue.html", map[string]any{
			"title":     httpx.T(httpx.RequestLocale(r), "page.title.report_an_issue"),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			// The capture UI lives in the shared bug-report panel now
			// (ut-docs#346); this route stays as the /menu tile's target and
			// simply lands with the panel already expanded — stamped
			// server-side so it doesn't depend on client JS having run.
			"openBugReportPanel": true,
		})(w, r)
	})

	// 🐞 chip in the nav (ut-docs#346). nav.html has no per-request data of
	// its own, so — same pattern as /ui/session-chip and /ui/sync-chip — the
	// nav carries an htmx placeholder that loads this after render. Empty
	// 200 when the operator isn't allowed to report issues, so nothing
	// appears in the nav at all.
	mux.HandleFunc("GET /ui/bugreport-chip", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, issueReportingAction) {
			w.WriteHeader(http.StatusOK)
			return
		}
		httpx.RenderPartial("ui/partials/bugreport_chip.html", nil)(w, r)
	})

	// Required contact-email field of the panel (ut-docs#7815, #7914), prefilled
	// from the shop's own email. The panel loads it once, on first open
	// (hx-trigger="ut-bugreport-open once"), so it costs no request per page
	// view. Local SQLite read: works offline. Same gate as the chip: empty
	// 200 when the operator may not report issues. A read error is an empty
	// field, never a 500 -- the operator types the address.
	mux.HandleFunc("GET /ui/bugreport-contact", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, issueReportingAction) {
			w.WriteHeader(http.StatusOK)
			return
		}
		email := ""
		if d.Settings != nil {
			if v, _, err := d.Settings.Get(r.Context(), shopdetails.KeyEmail); err == nil {
				email = v
			}
		}
		httpx.RenderPartial("ui/partials/bugreport_contact.html", map[string]any{"Email": email})(w, r)
	})

	mux.HandleFunc("POST /api/issue-reports", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, issueReportingAction) {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		// http.MaxBytesReader must run before ParseMultipartForm: once a
		// file part exceeds ParseMultipartForm's own in-memory budget it
		// spills the entire remainder to a temp file with no size check of
		// its own — without this, a request larger than intended gets
		// written to the till's disk before the readCappedOrReject checks
		// below ever run.
		r.Body = http.MaxBytesReader(w, r.Body, issueReportMaxBytes)
		if err := r.ParseMultipartForm(issueReportMaxBytes); err != nil {
			common.LocalizedError(w, r, http.StatusBadRequest, "common.error.invalid_upload")
			return
		}
		note := strings.TrimSpace(r.Form.Get("note"))

		// Voice notes are gone (ut-docs#7817). A stale client may still send
		// an "audio" part: it is ignored, never read or stored.
		if note == "" {
			http.Error(w, "a typed description is required", http.StatusBadRequest)
			return
		}

		// Required contact email (ut-docs#7815, #7914): the same validation
		// as the Shop details email, so one rule. Checked after the note so
		// a missing note keeps its own 400. Blank or invalid is a localized
		// 400 with nothing saved; the header lets the panel show the message
		// under the field rather than in the status line. Only this HTTP
		// route requires it: issuereport.SaveReport stays lenient for the
		// crash/diagnostic paths that have no operator to ask.
		rawEmail := strings.TrimSpace(r.Form.Get("contact_email"))
		if rawEmail == "" {
			w.Header().Set("X-UT-Field", "contact_email")
			common.LocalizedError(w, r, http.StatusBadRequest, "issuereport.contact_email_required")
			return
		}
		contactEmail, _, err := shopdetails.Normalize(shopdetails.Details{Email: rawEmail})
		if err != nil {
			w.Header().Set("X-UT-Field", "contact_email")
			common.LocalizedError(w, r, http.StatusBadRequest, "issuereport.contact_email_check")
			return
		}

		var video []byte
		if videoFile, _, err := r.FormFile("video"); err == nil {
			defer videoFile.Close()
			video, err = readCappedOrReject(videoFile, issueReportMaxBytes)
			if err != nil {
				http.Error(w, "screen recording too large", http.StatusBadRequest)
				return
			}
		}

		// Screenshots (ut-docs#347) are a repeatable field — unlike the
		// single-file audio/video fields above, so they come from
		// r.MultipartForm.File directly rather than r.FormFile, which only
		// ever returns the first match. Same cap-or-reject treatment as
		// audio/video: a truncated/oversized screenshot must be a 400, not a
		// silently corrupt saved file, and any failure here must not leave a
		// partial bundle behind — so nothing is saved yet at this point.
		var images [][]byte
		if r.MultipartForm != nil {
			for _, fh := range r.MultipartForm.File["image"] {
				f, err := fh.Open()
				if err != nil {
					http.Error(w, "screenshot unreadable", http.StatusBadRequest)
					return
				}
				img, err := readCappedOrReject(f, issueReportMaxBytes)
				f.Close()
				if err != nil {
					http.Error(w, "screenshot too large", http.StatusBadRequest)
					return
				}
				images = append(images, img)
			}
		}

		// Capture the operator's UI locale (ut-docs#397) exactly the way
		// every page render resolves it. Clamped to the shipped locale set:
		// ResolveLocale trusts a raw `?lang=` or cookie value for template
		// rendering (an unrecognized value there just misses translations,
		// harmless), but this value goes on to the cloud — a hand-edited or
		// stale value shouldn't reach it unchecked, so fall back to "" for
		// anything not in the switcher's own list.
		locale := httpx.ResolveLocale(w, r)
		if !isAvailableLocale(locale) {
			locale = ""
		}

		// Sent by the panel only when a person ticked the box beside the text
		// (ut-docs#8757, #8773). It is the client's statement: the till cannot
		// prove a tick, so this only refuses what it did not show. A missing
		// field (a cached old panel) means the reporter was not told, and so
		// does a version this build does not show in the language this report
		// is saved with. The version stored is the server's own, for that
		// language, never the text the client sent.
		partnerNotice := ""
		if n := httpx.PartnerNoticeFor(locale); locale != "" && n != nil && r.FormValue("partner_notice") == n.Version {
			partnerNotice = n.Version
		}

		id, err := issuereport.SaveReport(issuereport.SaveInput{
			Note: note, Locale: locale, Video: video, Images: images,
			ContactEmail:  contactEmail.Email,
			PartnerNotice: partnerNotice,
			// A missing field (a cached old panel) means include (ut-docs#7792).
			IncludeActivity: r.FormValue("include_activity") != "0",
		})
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "issuereport.save_error", "issuereport", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]string{"id": id}, "error": nil,
		})
	})
}
