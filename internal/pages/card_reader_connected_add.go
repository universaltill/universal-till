package pages

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// A machine paired from its plugin's own card becomes a reader with no extra
// step (owner, 2026-12-23: a first sale after pairing was declined because
// nobody knew "Find readers" came next).
//
// Scope, so ADR-0260 s5 ("a live shop picks its reader") still holds for every
// provider it was written for: only a provider whose machine is paired through
// the cloud (the payment entry's connect.custody "relay"), only while it is
// connected (the source setting the plugin's entry declares says "app"), only
// while this till has no reader for that method, and only when the provider
// lists exactly one machine. The pairing itself, PIN-approved and typed on that
// one machine, is the manager's choice of it. Several machines: the manager
// picks with Find readers, as before. A reader the manager removed is never
// brought back. Nothing here names a provider.

// connectedAddRetry is how long a method is left alone after a look that added
// nothing, so a page open or a card refresh never calls the provider in a loop.
const connectedAddRetry = time.Minute

var connectedAddTried = struct {
	mu sync.Mutex
	at map[string]time.Time
}{at: map[string]time.Time{}}

// resetConnectedAutoAdd forgets the retry marks (a new connection; tests).
func resetConnectedAutoAdd() {
	connectedAddTried.mu.Lock()
	defer connectedAddTried.mu.Unlock()
	connectedAddTried.at = map[string]time.Time{}
}

func connectedAddDue(method string) bool {
	connectedAddTried.mu.Lock()
	defer connectedAddTried.mu.Unlock()
	if t, ok := connectedAddTried.at[method]; ok && time.Since(t) < connectedAddRetry {
		return false
	}
	connectedAddTried.at[method] = time.Now()
	return true
}

// autoAddConnectedReaders adds the one machine of each connected, cloud-paired
// provider that has no reader on this till yet (pluginID "" = every plugin).
// Manager only (the caller's own gate: "settings"), never on the reader app or
// a till that may not hold the connection. Best effort: it never fails the
// page. It reports whether a reader was added.
func autoAddConnectedReaders(r *http.Request, d *common.Deps, pluginID string) bool {
	if d == nil || d.Db == nil || buildinfo.OnReaderApp() || !canPerform(d, r, "settings") || !providersSlotAvailable(r.Context(), d) {
		return false
	}
	ctx := r.Context()
	plug := data.NewPluginRepo(d.Db)
	entries, err := plug.ListPaymentEntries(ctx)
	if err != nil {
		return false
	}
	repo := data.NewCardReaderRepo(d.Db)
	added := false
	for _, e := range entries {
		if (pluginID != "" && e.PluginID != pluginID) || !relayCustodyEntry(e.ConfigJSON) || readConnectSource(ctx, d, e) != "app" {
			continue
		}
		if ok, err := plug.HasActiveHook(ctx, e.PluginID, readersHook(e.EntryKey)); err != nil || !ok {
			continue
		}
		if have, err := repo.ListActiveByMethod(ctx, e.EntryKey); err != nil || len(have) > 0 {
			continue
		}
		if !connectedAddDue(e.EntryKey) {
			continue
		}
		c, ok := addTheOneConnectedReader(ctx, d, e)
		if !ok {
			continue
		}
		added = true
		cardreaders.SharedCache().Reset()
		readerAudit(d, r, c.ID, "card_reader_added", map[string]any{"method": c.MethodKey, "name": c.Name, "kind": c.Kind, "source": data.CardReaderSourceAuto, "paired": true})
	}
	return added
}

// addTheOneConnectedReader lists e's machines and adds the only one.
func addTheOneConnectedReader(ctx context.Context, d *common.Deps, e data.PaymentEntryRow) (*data.CardReader, bool) {
	res := findReaders(ctx, d, e.EntryKey, false)
	if !res.Ran || res.Answer.Error != "" || len(res.Answer.Readers) != 1 {
		return nil, false
	}
	pick := res.Answer.Readers[0]
	// Removed by the manager before: their decision stands.
	if ex, err := data.NewCardReaderRepo(d.Db).GetByRef(ctx, e.EntryKey, pick.ID); err == nil && ex.RemovedAt != "" {
		return nil, false
	} else if err != nil && !errors.Is(err, data.ErrCardReaderNotFound) {
		return nil, false
	}
	mode := res.Mode
	if mode == "" {
		mode = readerModeOf(pick)
	}
	c, isNew, err := addFoundReader(ctx, d, e.EntryKey, e.PluginID, mode, pick)
	if err != nil {
		logging.L().Warnf("card readers: add of the paired machine failed: %v", err)
		return nil, false
	}
	return c, isNew
}
