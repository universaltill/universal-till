package pages

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#574 (ADR-0040 card 4, ADR-0147): what the Report retention card
// and the status bar show about the cloud upload of archived reports.

// reportArchiveCloudStatus is the retention card's cloud view.
type reportArchiveCloudStatus struct {
	// CloudAllowed: cloud/both may be chosen now (ADR-0147 §1 gate).
	CloudAllowed bool
	// Show: the mode uploads, so the upload state below means something.
	// Every till uploads its own Z chain (ut-docs#4438).
	Show bool
	// Pending: rows not yet acknowledged by the cloud.
	Pending int
	// Refused: the cloud's last answer was 402 subscription_inactive.
	Refused bool
}

// loadReportArchiveCloudStatus reads the card's cloud view. Best-effort: a
// read error just leaves a field at its zero value (logged), like the
// card's other reads.
func loadReportArchiveCloudStatus(ctx context.Context, d *common.Deps, mode string, now time.Time) reportArchiveCloudStatus {
	st := reportArchiveCloudStatus{CloudAllowed: reportRetentionCloudAllowed(ctx, d, now)}
	if !data.UploadsReportArchives(strings.TrimSpace(mode)) {
		return st
	}
	st.Show = true
	n, err := data.NewPOSRepo(d.Db).CountUnackedReportArchives(ctx)
	if err != nil {
		logging.L().Errorf("report archive pending count: %v", err)
	}
	st.Pending = n
	st.Refused = reportArchiveUploadRefused(ctx, d)
	return st
}

// reportArchiveUploadRefused reports whether cloudsync recorded a 402 that
// no later accepted upload has cleared.
func reportArchiveUploadRefused(ctx context.Context, d *common.Deps) bool {
	v, _, _ := d.Settings.Get(ctx, data.ReportArchiveCloudRefusedAtKey)
	return strings.TrimSpace(v) != ""
}

// reportArchiveChipState decides which state the status-bar chip shows, in
// mode cloud or both only ("" = nothing), on any till since every till
// uploads its own Z chain (ut-docs#4438). First match wins: "not_main" (the
// cloud refused 403 not_main_till and this till is not joined, since a
// joined till uploads under its own till_id, ut-docs#8072), "refused" (402
// subscription_inactive), "parked" (rows the cloud holds a different copy of,
// kept on this till; parked is their count).
func reportArchiveChipState(ctx context.Context, d *common.Deps) (state string, parked int) {
	mode, _, _ := d.Settings.Get(ctx, common.KeyReportRetentionMode)
	if !data.UploadsReportArchives(strings.TrimSpace(mode)) {
		return "", 0
	}
	if v, _, _ := d.Settings.Get(ctx, data.ReportArchiveNotMainAtKey); strings.TrimSpace(v) != "" && !isJoinedTill(ctx, d) {
		return "not_main", 0
	}
	if reportArchiveUploadRefused(ctx, d) {
		return "refused", 0
	}
	n, err := data.NewPOSRepo(d.Db).CountParkedReportArchives(ctx)
	if err != nil {
		logging.L().Errorf("report archive parked count: %v", err)
		return "", 0
	}
	if n > 0 {
		return "parked", n
	}
	return "", 0
}

// registerReportArchiveChip: GET /ui/report-archive-chip, polled from the
// status bar on every page (base.html), same shape as /ui/cloud-auth-chip.
// Empty 200 unless the cloud refused the report upload (402, or 403 not the
// main till) or holds a different copy of some reports (parked, 409), or an
// official tax file is missing (tax_file_warning.go, shown first); then a
// status chip — never a modal, the till keeps every report locally —
// linking to Settings → Report retention for a viewer who may open
// Settings.
func registerReportArchiveChip(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /ui/report-archive-chip", func(w http.ResponseWriter, r *http.Request) {
		// Like the catalogue sync chip: only a viewer who may open Settings
		// sees it (a cashier can neither act on it nor follow its link).
		if !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusOK)
			return
		}
		if code := taxFileChipCode(r.Context(), d, time.Now()); code != "" {
			httpx.RenderPartial("ui/partials/report_archive_chip.html", map[string]any{"state": "tax_file", "code": code})(w, r)
			return
		}
		state, parked := reportArchiveChipState(r.Context(), d)
		if state == "" {
			w.WriteHeader(http.StatusOK)
			return
		}
		httpx.RenderPartial("ui/partials/report_archive_chip.html", map[string]any{
			"state":  state,
			"parked": parked,
		})(w, r)
	})
}
