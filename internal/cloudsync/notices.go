package cloudsync

// ADR-0176 (ut-docs#5366): the till's half of notices pulled on the check-in.
// Everything here runs on Start's goroutine, never on the sale path; the
// cloud's answer is re-validated (cloudnotice.Validate) and mirrored into the
// bounded notifications table (source cloud_notice). Flag off (notices.enabled, default off) = no
// notices object in the request, no extra GET parameter, no extra request.

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/clock"
	"github.com/universaltill/universal-till/internal/cloudnotice"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/memavail"
	"github.com/universaltill/universal-till/internal/notify"
)

const (
	// noticeMaxAcks per request (ADR-0176 §4).
	noticeMaxAcks = 50
	// noticeMemFloor: below this MemAvailable the pull is skipped and `have`
	// kept (ADR-0176 §12). Same figure as the sell-screen cache's floor.
	noticeMemFloor = 64 << 20
)

// noticeMemAvailable reads MemAvailable in bytes; tests replace it.
var noticeMemAvailable = memavail.Available

// noticeNow is the client's clock (internal/clock: pinned by the docs-shots run
// so the manual's screenshots are byte-stable); tests pin it.
var noticeNow = clock.Now

type noticeClient struct {
	repo     *data.NotificationRepo
	settings *data.SettingsRepo
	lang     func() string
}

func newNoticeClient(db *sql.DB, settings *data.SettingsRepo, hooks Hooks) *noticeClient {
	if db == nil || settings == nil {
		return nil
	}
	return &noticeClient{repo: data.NewNotificationRepo(db), settings: settings, lang: hooks.NoticeLang}
}

func (n *noticeClient) get(ctx context.Context, k string) string {
	v, _, _ := n.settings.Get(ctx, k)
	return v
}

// enabled: this till pulls its own notices: the feature is on and the till is
// not a satellite, which shows the main till's rows instead (ut-docs#7579).
func (n *noticeClient) enabled(ctx context.Context) bool {
	if !n.featureOn(ctx) {
		return false
	}
	return !data.RelaysCloudNotices(n.get(ctx, "sync.primary_url"), n.get(ctx, "sync.till_role"))
}

// featureOn: the flag is on, the channel allows it and memory is not below the floor.
func (n *noticeClient) featureOn(ctx context.Context) bool {
	if n == nil || !cloudnotice.Truthy(n.get(ctx, cloudnotice.SettingEnabled)) {
		return false
	}
	// Store channels (play, appstore): a notice's free-text price/purchase
	// pitch cannot be filtered on the till, so the inbox stays off whatever
	// the flag says (ADR-0194 §3, ut-docs#6622).
	if !buildinfo.CurrentChannel().AccountLinkOutAllowed() {
		return false
	}
	if avail, ok := noticeMemAvailable(); ok && avail < noticeMemFloor {
		return false
	}
	return true
}

func (n *noticeClient) wireLang() string {
	l := ""
	if n.lang != nil {
		l = n.lang()
	}
	return cloudnotice.WireLang(l)
}

// rev is the opaque revision stored from the last pull ("" when the language
// changed since: ADR-0176 §4 resets `have` and so the revision).
func (n *noticeClient) rev(ctx context.Context) string {
	if n.get(ctx, cloudnotice.SettingLang) != n.wireLang() {
		return ""
	}
	return n.get(ctx, cloudnotice.SettingRev)
}

func (n *noticeClient) acksWaiting(ctx context.Context) bool {
	acks, err := n.repo.PendingAcks(ctx, 1)
	return err == nil && len(acks) > 0
}

// attach adds the notices object to the request when the feature is on, and
// registers the response handler.
func (n *noticeClient) attach(ctx context.Context, req *syncRequest) {
	if !n.enabled(ctx) {
		return
	}
	// Leaving the satellite role (promote, unpair, additional): the held rows
	// were relayed, so drop them and their never-sent acks and pull fresh
	// (ut-docs#7579). Retried next tick on error.
	if n.get(ctx, cloudnotice.SettingRelayed) == "1" {
		if err := n.repo.ResetCloud(ctx); err != nil {
			logging.L().Warnf("cloudsync: dropping relayed notices: %v", err)
			return
		}
		if err := n.settings.SetMany(ctx, map[string]string{cloudnotice.SettingRelayed: "", cloudnotice.SettingRev: "", cloudnotice.SettingLang: ""}); err != nil {
			logging.L().Warnf("cloudsync: clearing the relay flag: %v", err)
			return
		}
		notify.Touch()
	}
	now := noticeNow()
	if _, err := n.repo.PurgeExpired(ctx, now); err != nil {
		logging.L().Warnf("cloudsync: notices purge: %v", err)
	}
	lang := n.wireLang()
	have, rev := "", ""
	if n.get(ctx, cloudnotice.SettingLang) == lang {
		pairs, err := n.repo.Pairs(ctx)
		if err != nil {
			logging.L().Warnf("cloudsync: notices have: %v", err)
			return
		}
		have, rev = cloudnotice.Have(pairs), n.get(ctx, cloudnotice.SettingRev)
	}
	acks, err := n.repo.PendingAcks(ctx, noticeMaxAcks)
	if err != nil {
		logging.L().Warnf("cloudsync: notices acks: %v", err)
		acks = nil
	}
	obj := map[string]any{"lang": lang, "have": have, "rev": rev}
	if len(acks) > 0 {
		obj["acks"] = acks
	}
	req.notices = obj
	ackIDs := make([]string, len(acks))
	for i, a := range acks {
		ackIDs[i] = a.ID
	}
	// collected is when the acks were read; reported_at is stamped with it
	// (not the response time) so a mark made while the POST is in flight is
	// newer than the report and goes up next tick instead of being lost.
	collected := now
	req.onNotices = func(raw json.RawMessage) { n.apply(ctx, raw, lang, ackIDs, collected) }
}

// apply handles the response's notices block. Best-effort: it logs and never
// fails the tick. A block that does not parse changes nothing.
func (n *noticeClient) apply(ctx context.Context, raw json.RawMessage, lang string, ackIDs []string, collected time.Time) {
	var blk struct {
		Unchanged bool              `json:"unchanged"`
		Rev       string            `json:"rev"`
		More      bool              `json:"more"`
		Items     []json.RawMessage `json:"items"`
	}
	// Bounded: ADR-0176 §4 says a response is at most 80 KiB.
	if len(raw) > 128<<10 || json.Unmarshal(raw, &blk) != nil {
		logging.L().Warnf("cloudsync: ignoring malformed notices block")
		return
	}
	now := noticeNow()
	// The cloud has the acks now (the block exists, so it knows notices).
	if len(ackIDs) > 0 {
		if err := n.repo.MarkReported(ctx, ackIDs, collected); err != nil {
			logging.L().Warnf("cloudsync: notices acks not marked: %v", err)
		}
	}
	if blk.Unchanged {
		n.remember(ctx, blk.Rev, lang)
		return
	}
	keep := cleanNoticeItems(blk.Items, blk.More, lang, now, "cloud", false)
	if err := n.repo.Mirror(ctx, keep, now); err != nil {
		logging.L().Warnf("cloudsync: notices not stored (will retry next pull): %v", err)
		return
	}
	notify.Touch() // the bell's generation token: a pull may have changed the set
	n.remember(ctx, blk.Rev, lang)
}

// cleanNoticeItems turns a wire item list (the cloud's, or the main till's
// relay) into the rows to mirror: each item is bounded and decoded alone,
// re-validated, capped at cloudnotice.MaxItems severity-first and text-picked
// in lang. src ("cloud" | "main till") only words the logs, which carry ids
// and counts, never text.
func cleanNoticeItems(raws []json.RawMessage, more bool, lang string, now time.Time, src string, relayed bool) []data.CloudNotice {
	// Each item is bounded on its own (§4: ≤ 4 KiB serialised) and decoded
	// alone, so one oversized or malformed item costs only itself.
	items := make([]cloudnotice.Item, 0, len(raws))
	for _, rawItem := range raws {
		if len(rawItem) > cloudnotice.MaxItemBytes {
			logging.L().Warnf("cloudsync: dropped an oversized notice item (%d bytes)", len(rawItem))
			continue
		}
		var it cloudnotice.Item
		if err := json.Unmarshal(rawItem, &it); err != nil {
			logging.L().Warnf("cloudsync: dropped a malformed notice item: %v", err)
			continue
		}
		items = append(items, it)
	}
	// The wire contract has no paging: with `more` the cloud itself held
	// back live items (it lists critical first, cap 20). The till cannot
	// fetch the rest, so it says so in the log (counts only) and, when a
	// response overruns the cap, truncates severity-first so a critical is
	// never the one dropped.
	if more || len(items) > cloudnotice.MaxItems {
		logging.L().Warnf("cloudsync: %s listed more notices than the cap (%d received, more=%v): keeping the %d most severe", src, len(items), more, cloudnotice.MaxItems)
	}
	if len(items) > cloudnotice.MaxItems {
		cloudnotice.SortForCap(items)
		items = items[:cloudnotice.MaxItems]
	}
	var keep []data.CloudNotice
	for _, it := range items {
		cleanFn := cloudnotice.Clean
		if relayed {
			cleanFn = cloudnotice.CleanRelayed // ut-docs#7579: one text, not necessarily en-gb
		}
		clean, err := cleanFn(it, now)
		if err != nil {
			logging.L().Warnf("cloudsync: dropped notice %s: %v", cloudnotice.Describe(it), err)
			continue
		}
		if it.Link != nil && clean.Link == nil {
			logging.L().Warnf("cloudsync: dropped the link of notice %s (not a safe link); the notice is kept", cloudnotice.Describe(it))
		}
		it = clean // the cleaned item (a bad link already stripped) is what is stored
		picked, tx, ok := cloudnotice.PickText(it.Texts, lang)
		if !ok {
			continue
		}
		link := ""
		if it.Link != nil {
			if b, err := json.Marshal(it.Link); err == nil {
				link = string(b)
			}
		}
		keep = append(keep, data.CloudNotice{
			ID: it.ID, Rev: it.Rev, SenderKind: it.Sender.Kind, SenderName: it.Sender.Name,
			Severity: it.Severity, Lang: picked, Title: tx.Title, Body: tx.Body, LinkJSON: link,
			StartsAt: it.StartsAt, ExpiresAt: it.ExpiresAt, CreatedAt: it.CreatedAt,
		})
	}
	return keep
}

func (n *noticeClient) remember(ctx context.Context, rev, lang string) {
	if err := n.settings.SetMany(ctx, map[string]string{cloudnotice.SettingRev: rev, cloudnotice.SettingLang: lang}); err != nil {
		logging.L().Warnf("cloudsync: notices cursor not saved: %v", err)
	}
}
