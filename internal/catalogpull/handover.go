package catalogpull

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
)

// The handover (ADR-0162 amendment 2026-11-30, ut-docs#7443): when the plan
// lapses the store goes back to till-master. The till does not upload: it
// pulls the feed to its end (the cloud's last edits arrive; a field with an
// unuploaded till edit keeps the till's value, as in every pull), and the
// cloud's 409 catalog_master_till on the feed or an upload says the window is
// over. Then, in one transaction, the outbox is dropped and the till is
// master again. The links, their bases and the cursor stay, so a re-upgrade
// can send them as hints.

// maxHandoverRuns bounds the pulls of one tick.
const maxHandoverRuns = 3

// HandoverResult reports one Handover.
type HandoverResult struct {
	// Finished is true when the till is master again.
	Finished bool
	// Pull accumulates the pulls of this tick.
	Pull Result
}

// Handover pulls the feed's final rows and, once the cloud answers 409
// catalog_master_till, finishes. Any other stop or error keeps all state and
// the next tick tries again; the error is returned for the caller to log.
func Handover(ctx context.Context, db *sql.DB, fetch Fetcher, opt Options) (HandoverResult, error) {
	var hr HandoverResult
	for i := 0; i < maxHandoverRuns; i++ {
		res, err := Run(ctx, db, fetch, opt)
		hr.Pull.Pages += res.Pages
		hr.Pull.Applied += res.Applied
		hr.Pull.Refused += res.Refused
		hr.Pull.Changed = hr.Pull.Changed || res.Changed
		hr.Pull.Done = res.Done
		hr.Pull.Stopped, hr.Pull.StopStatus = res.Stopped, res.StopStatus
		if res.Stopped == "catalog_master_till" {
			if err != nil {
				return hr, err
			}
			if err := finishHandover(ctx, db); err != nil {
				return hr, err
			}
			hr.Finished = true
			return hr, nil
		}
		if err != nil {
			return hr, err
		}
		if res.Stopped != "" {
			return hr, nil
		}
	}
	return hr, nil
}

// finishHandover is the one transaction that makes this till master again.
// handover_at is stamped only for a till that was cloud-master (one that was
// only adopting gets no notice).
func finishHandover(ctx context.Context, db *sql.DB) error {
	r := newRunner(db, Options{})
	seen, _, err := r.settings.Get(ctx, KeyModeSeen)
	if err != nil {
		return fmt.Errorf("catalogpull: handover: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("catalogpull: handover: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	n, err := r.outbox.DeleteAll(ctx, tx)
	if err != nil {
		return err
	}
	kv := map[string]string{KeyModeSeen: ModeTill, KeyAdoptionGen: ""}
	for _, k := range adoptRunKeys {
		kv[k] = ""
	}
	for _, k := range refusedKeys {
		kv[k] = "" // "not copied" means nothing once the till is in charge again
	}
	if seen == ModeCloud {
		kv[KeyHandoverAt], kv[KeyHandoverDismissed] = time.Now().UTC().Format(time.RFC3339), ""
	}
	for k, v := range kv {
		if err := r.settings.SetTx(ctx, tx, k, v); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("catalogpull: handover: commit: %w", err)
	}
	logging.L().Infof("catalogpull: handover finished: this till is the catalogue master again (%d queued changes dropped)", n)
	return nil
}

// AbortAdoption is the handover rule for a till that is adopting when the
// store turns out to be till-master (contract 1.4.0 A8): a 409
// catalog_master_till from an adoption call, or a block saying till while the
// scan was running. It is the plain handover: the feed's final pull runs until
// the feed answers 409 catalog_master_till, and the outbox is dropped (never
// sent) in the transaction that finishes. When the cloud never mastered the
// store in this period that is the first answer and nothing is applied; when
// it did (a lost complete answer, then a handover) the pull brings the my.
// edits of that period. The outbox is NOT cleared before the pull (Reviewer
// F3, 2026-12-01): its marks are what makes the field-wise apply keep a
// pending till edit, and A8's "pending changes stay applied locally" and
// ADR-0162 §6 ("outbox rows still pending stay applied locally") require
// that. The state stays "adopting" until that 409, so a failed pull is
// retried by the next tick. A handover notice is stamped only for a till that
// had cached cloud, which an adopting till has not.
func AbortAdoption(ctx context.Context, db *sql.DB, fetch Fetcher, opt Options) (HandoverResult, error) {
	return Handover(ctx, db, fetch, opt)
}
