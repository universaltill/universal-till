package pages

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7598, ADR-0239: a main till restored from a backup advertises a new
// journal epoch with a cut; an additional till that sees it sends again what
// it pushed since the cut. Behind data.JournalEpochEnabledKey (default off).

// MainRestoredResendingProblemKey keys the Problem a replica raises while it
// re-sends sales after a main-till restore.
const MainRestoredResendingProblemKey = "sync.main_restored_resending"

var journalEpochRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// mainJournalEpochAdvert is the epoch and cut the main till advertises:
// ("", "") unless the flag is "1". A settings error also gives ("", "") and a
// WARN: the request never fails because of it.
func mainJournalEpochAdvert(ctx context.Context, d *common.Deps) (epoch, cut string) {
	if on, _, _ := d.Settings.Get(ctx, data.JournalEpochEnabledKey); strings.TrimSpace(on) != "1" {
		return "", ""
	}
	epoch, err := d.Settings.GetOrCreate(ctx, data.JournalEpochKey, uuid.NewString())
	if err != nil {
		logging.L().Warnf("sync: journal epoch not advertised: %v", err)
		return "", ""
	}
	cut, _, _ = d.Settings.Get(ctx, data.JournalEpochCutKey)
	return strings.TrimSpace(epoch), strings.TrimSpace(cut)
}

// putJournalEpoch adds journal_epoch / journal_epoch_cut to a response data
// map, each only when non-empty.
func putJournalEpoch(m map[string]any, epoch, cut string) {
	if epoch != "" {
		m["journal_epoch"] = epoch
	}
	if cut != "" {
		m["journal_epoch_cut"] = cut
	}
}

// journalEpochRequeueSince decides what a replica does with an advertised
// epoch. act is false when epoch is the one it has seen. Otherwise it stores
// the epoch (act), and re-queues since the cut minus a day's clock skew, but
// only with a cut: none (a new, fresh or promoted main till) stores only, and
// a first sighting (nothing seen yet) acts on a cut only when it is recent.
func journalEpochRequeueSince(seen, epoch, cut string, now time.Time) (since *time.Time, act bool) {
	if epoch == seen {
		return nil, false
	}
	if cut == "" {
		return nil, true
	}
	c, err := time.Parse(time.RFC3339, cut)
	if err != nil {
		return nil, true
	}
	if seen == "" && now.Sub(c) > data.JournalEpochFirstSightingWindow {
		return nil, true
	}
	s := c.Add(-data.JournalEpochRequeueSkew)
	return &s, true
}

// applyMainJournalEpoch is the replica side, called after a link probe and a
// sales push that carried an epoch. Invalid input gets one WARN and nothing
// else; a failure is retried at the next contact.
func applyMainJournalEpoch(ctx context.Context, d *common.Deps, repo *data.POSRepo, epoch, cut string) {
	if epoch == "" {
		return
	}
	if !journalEpochRe.MatchString(epoch) {
		logging.L().Warnf("sync: ignoring a malformed journal epoch from the main till")
		return
	}
	if cut != "" {
		if _, err := time.Parse(time.RFC3339, cut); err != nil {
			logging.L().Warnf("sync: ignoring a malformed journal epoch cut from the main till")
			return
		}
	}
	seen, _, _ := d.Settings.Get(ctx, data.SeenJournalEpochKey)
	seen = strings.TrimSpace(seen)
	now := time.Now().UTC()
	since, act := journalEpochRequeueSince(seen, epoch, cut, now)
	if !act {
		return
	}
	res, err := repo.ApplyMainJournalEpoch(ctx, seen, epoch, since)
	switch {
	case errors.Is(err, data.ErrNotReplica):
		return
	case err != nil:
		logging.L().Warnf("sync: journal epoch not applied (will retry): %v", err)
		return
	case !res.Applied:
		return
	}
	if res.Requeued > 0 && since != nil {
		logging.L().WarnProblemf(MainRestoredResendingProblemKey,
			"sync: main_restored_resending — the main till was restored from a backup; this till sends again %d sale(s) it had sent since %s, and its drawer opens and cleared baskets from then on. The main till skips those it already has and counts the rest in its next day-close as recorded late.",
			res.Requeued, since.UTC().Format(time.RFC3339))
		salesPushRekick(d, time.Second)
		return
	}
	logging.L().Infof("sync: main till journal epoch %s noted (%d sale(s) queued again)", epoch, res.Requeued)
}

// probeMainTill is the link client's probe: ask the main till's ping, follow
// its version, and act on an advertised journal epoch.
func probeMainTill(ctx context.Context, d *common.Deps, posRepo *data.POSRepo, client *http.Client, t fleetlink.Target) (int, error) {
	p, err := probeLinkLevel(ctx, client, t)
	if err != nil {
		return p.Link, err
	}
	// The main till's version is what this till follows (ut-docs#2738);
	// kept per-till (sync.*) so a polling replica has a target too.
	if p.Version != "" {
		if cur, _, _ := d.Settings.Get(ctx, keyMainVersion); cur != p.Version {
			err := linkSetIfReplica(ctx, d, "follow the main till's version", map[string]string{keyMainVersion: p.Version})
			if errors.Is(err, data.ErrNotReplica) {
				// Promoted since the ping went out: not a link failure. Level 0
				// puts fleetlink in polling mode for this attempt; the next one
				// finds no target and goes idle.
				return 0, nil
			}
		}
	}
	applyMainJournalEpoch(ctx, d, posRepo, p.JournalEpoch, p.JournalEpochCut)
	return p.Link, nil
}
