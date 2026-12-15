package cloudsync

// ut-docs#7579 (ADR-0193 and ADR-0176 amendments of 2026-12-06): a satellite
// till shows the main till's cloud notice rows, relayed over the LAN, instead
// of pulling its own. Only content travels; every mark stays on its till.

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/universaltill/universal-till/internal/cloudnotice"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/notify"
)

// RelayResponse is GET /api/sync/notices' data object.
type RelayResponse struct {
	Version   string             `json:"version"`
	Unchanged bool               `json:"unchanged"`
	Items     []cloudnotice.Item `json:"items"`
}

// NoticeRelaySet builds the main till's answer. The version is never "" so an
// empty set is still a version. Items are cloudnotice.Item in the cloud wire
// shape, which has no mark field: read/dismissed/acked/toasted/reported state
// cannot leave the till by construction.
func NoticeRelaySet(ctx context.Context, db *sql.DB, now time.Time) (RelayResponse, error) {
	rows, err := data.NewNotificationRepo(db).RelaySet(ctx, now, cloudnotice.MaxItems)
	if err != nil {
		return RelayResponse{}, err
	}
	items := make([]cloudnotice.Item, 0, len(rows))
	for _, r := range rows {
		items = append(items, cloudnotice.Item{
			ID: r.ID, Rev: r.Rev,
			Sender:   cloudnotice.Sender{Kind: r.SenderKind, Name: r.SenderName},
			Severity: r.Severity,
			Texts:    map[string]cloudnotice.Text{r.Lang: {Title: r.Title, Body: r.Body}},
			Link:     cloudnotice.ParseLink(r.LinkJSON),
			StartsAt: r.StartsAt, ExpiresAt: r.ExpiresAt, CreatedAt: r.CreatedAt,
		})
	}
	return RelayResponse{Version: relayVersion(rows), Items: items}, nil
}

// relayVersion hashes id, rev and language of each row: a language change on
// the main under the same id and rev is a new version (M1). The main and the
// satellite compute it the same way, from the rows each actually holds.
func relayVersion(rows []data.CloudNotice) string {
	pairs := make([]cloudnotice.Pair, 0, len(rows))
	for _, r := range rows {
		pairs = append(pairs, cloudnotice.Pair{ID: r.ID + ":" + r.Lang, Rev: r.Rev})
	}
	return "n1:" + cloudnotice.Have(pairs)
}

func relayClient(db *sql.DB) *noticeClient {
	return newNoticeClient(db, data.NewSettingsRepo(db), Hooks{})
}

// RelayWanted: this till is a satellite and its own notice gates (flag, store
// channel, memory floor) are on.
func RelayWanted(ctx context.Context, db *sql.DB) bool {
	n := relayClient(db)
	if n == nil || !n.featureOn(ctx) {
		return false
	}
	return data.RelaysCloudNotices(n.get(ctx, "sync.primary_url"), n.get(ctx, "sync.till_role"))
}

// RelayHave is the version to send: computed from the rows this satellite
// actually holds, never from a stored cursor, so a till whose rows were erased
// (notices turned off and on) or came from its own pull never matches the main
// by accident and is always sent the full set. "" unless notices.relayed is "1".
func RelayHave(ctx context.Context, db *sql.DB, now time.Time) string {
	n := relayClient(db)
	if n == nil || n.get(ctx, cloudnotice.SettingRelayed) != "1" {
		return ""
	}
	rows, err := n.repo.RelaySet(ctx, now, cloudnotice.MaxItems)
	if err != nil {
		return ""
	}
	return relayVersion(rows)
}

// ApplyNoticeRelay mirrors a relayed set. The relayed flag is set first so a
// later promote resets the rows even if Mirror half-fails. Items are
// re-validated like cloud items except that the en-gb text is not required
// (the main relays the one language it picked; PickText with "" falls back to
// the row's only language) and Mirror enforces the 100-row / 256 KiB bound.
func ApplyNoticeRelay(ctx context.Context, db *sql.DB, raws []json.RawMessage, now time.Time) error {
	n := relayClient(db)
	if n == nil {
		return sql.ErrConnDone
	}
	if err := n.settings.Set(ctx, cloudnotice.SettingRelayed, "1"); err != nil {
		return err
	}
	keep := cleanNoticeItems(raws, false, "", now, "main till", true)
	if err := n.repo.Mirror(ctx, keep, now); err != nil {
		return err
	}
	notify.Touch()
	return nil
}

// PurgeRelayed deletes expired rows when this till is a satellite or still
// holds relayed rows, whether or not the notice feature is on (the display
// hides expired rows, but they are deleted at expiry). It runs even when the
// main till is unreachable.
func PurgeRelayed(ctx context.Context, db *sql.DB, now time.Time) {
	n := relayClient(db)
	if n == nil {
		return
	}
	if !data.RelaysCloudNotices(n.get(ctx, "sync.primary_url"), n.get(ctx, "sync.till_role")) &&
		n.get(ctx, cloudnotice.SettingRelayed) != "1" {
		return
	}
	if n, err := data.NewNotificationRepo(db).PurgeExpired(ctx, now); err != nil {
		logging.L().Warnf("cloudsync: relayed notices purge: %v", err)
	} else if n > 0 {
		notify.Touch()
	}
}
