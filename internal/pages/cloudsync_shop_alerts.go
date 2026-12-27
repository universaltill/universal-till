package pages

import (
	"context"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// maxReportedAlerts bounds each list; held_back_total counts every row.
const maxReportedAlerts = 100

type heldBackReportRow struct {
	TillName  string `json:"till_name"`
	ReceiptNo string `json:"receipt_no"`
	Reason    string `json:"reason"` // the end of its sync.quarantine_reason key, or "other"
	At        string `json:"at"`
}

type noticeReportRow struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	State    string `json:"state"` // unread, read or closed
	At       string `json:"at"`
}

type shopAlertsReport struct {
	HeldBackTotal int                 `json:"held_back_total"`
	HeldBack      []heldBackReportRow `json:"held_back"`
	Notices       []noticeReportRow   `json:"notices"`
}

// remoteShopAlertsReport is the check-in report of `shop_alerts`
// (ut-docs#3389): the sales /sync-quarantine lists and the till's own notices.
// Codes only: a held-back sale, and an error text, stay on the till. A notice
// from the cloud is left out: my. has it already.
func remoteShopAlertsReport(ctx context.Context, d *common.Deps) any {
	fail := func(err error) any {
		logging.L().Warnf("cloudsync: alerts report: %v", err)
		return nil
	}
	repo := data.NewPOSRepo(d.Db)
	total, err := repo.CountJournalQuarantine(ctx)
	if err != nil {
		return fail(err)
	}
	entries, err := repo.ListJournalQuarantine(ctx, maxReportedAlerts)
	if err != nil {
		return fail(err)
	}
	names := map[string]string{}
	if len(entries) > 0 {
		tills, err := data.NewTillsRepo(d.Db).ListTills(ctx)
		if err != nil {
			return fail(err)
		}
		for _, t := range tills {
			names[t.ID] = t.Name
		}
	}
	out := shopAlertsReport{HeldBackTotal: total, HeldBack: []heldBackReportRow{}, Notices: []noticeReportRow{}}
	for _, e := range entries {
		reason := strings.TrimPrefix(quarantineReasonKeys[e.Reason], "sync.quarantine_reason.")
		if reason == "" {
			reason = "other"
		}
		out.HeldBack = append(out.HeldBack, heldBackReportRow{TillName: names[e.TillID], ReceiptNo: e.ReceiptNo, Reason: reason, At: e.QuarantinedAt})
	}
	if !notify.CenterOn() || d.Notify == nil {
		return out
	}
	everyone := notify.Viewer{Allowed: notify.Permissions()}
	for _, tab := range []notify.Tab{notify.Inbox, notify.Archive} {
		rows, err := d.Notify.List(ctx, everyone, tab)
		if err != nil {
			return fail(err)
		}
		for _, r := range rows {
			if r.Source == notify.SourceCloudNotice || r.Source == notify.SourceCloudOffer || len(out.Notices) == maxReportedAlerts {
				continue
			}
			state := "read"
			switch {
			case r.DismissedAt != nil || r.AckedAt != nil:
				state = "closed"
			case r.Unread():
				state = "unread"
			}
			out.Notices = append(out.Notices, noticeReportRow{Kind: r.Kind, Severity: string(r.Severity), State: state, At: r.CreatedAt.UTC().Format(time.RFC3339)})
		}
	}
	return out
}
