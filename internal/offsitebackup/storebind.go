package offsitebackup

import (
	"context"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/logging"
)

// ForgetOtherStore clears this till's off-site backup state when it belongs to
// a different shop than the one the till is paired with now (ut-docs#7211 B).
// The rows (the cloud-copy choice, copy_held, escrow_blocked, link_copy, the
// pending upload, the last-run lines) are the previous shop's answers: left in
// place, the new shop would show them as its own and the till would send a
// wrapped key to the cloud on a choice this shop never made (ADR-0199 D17).
//
// A marker row records the store the rows belong to. No marker (first use, or
// an upgrade) adopts the live store without clearing; an unpaired till (no live
// store id) is left alone. It reports whether it cleared anything. The key file
// is not touched here (enroll.OnStoreLeft deletes it) and nothing is deleted
// in the cloud.
//
// Known limits: a till that moved shop before this shipped has no marker, so it
// adopts its current store with the old rows (a manager fixes that by choosing
// again). A round already in flight when the till re-pairs may write its own
// result once; the next round, under the new store id, corrects it.
func (u *Uploader) ForgetOtherStore(ctx context.Context) bool {
	sid := strings.TrimSpace(u.storeID())
	if sid == "" {
		return false
	}
	// Not u.mu: Round holds that for a whole upload.
	u.storeMu.Lock()
	defer u.storeMu.Unlock()
	rec, _, err := u.Settings.Get(ctx, data.OffsiteStoreIDKey)
	if err != nil {
		return false // a failed read must not adopt the new store: the next call decides
	}
	rec = strings.TrimSpace(rec)
	if rec == sid {
		return false
	}
	if rec == "" {
		_ = u.Settings.Set(ctx, data.OffsiteStoreIDKey, sid)
		return false
	}
	if dir, err := db.BackupDir(u.DBPath); err == nil {
		u.dropPending(ctx, dir)
	}
	for _, k := range data.OffsiteBackupKeys {
		_ = u.Settings.Delete(ctx, k)
	}
	_ = u.Settings.Set(ctx, data.OffsiteStoreIDKey, sid)
	logging.L().Infof("offsitebackup: till now belongs to another shop; cleared the previous shop's backup state")
	logging.ResolveProblems(ProblemOffsiteFailed)
	return true
}
