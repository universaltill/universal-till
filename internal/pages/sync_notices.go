package pages

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/universaltill/universal-till/internal/clock"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// relayMaxBody caps the main till's relay answer (= notify.MaxBytes; 20 items
// of at most 4 KiB plus the envelope is about 85 KiB). The main till is
// external input (ut-docs#7579, R5).
// relayRefusedKey keys the refused-answer WARN.
const relayRefusedKey = "notice-relay-refused"

const relayMaxBody = 256 << 10

// syncPullNotices is a satellite's step on the LAN pull tick: fetch the main
// till's cloud notice rows and mirror them (ut-docs#7579). Best-effort and on
// the background pull goroutine, never the sale path: any failure logs and
// keeps the previous set, retried next tick.
func syncPullNotices(ctx context.Context, d *common.Deps, client *http.Client, primary, bearer string) {
	defer func() {
		if r := recover(); r != nil {
			logging.L().Errorf("notice relay: recovered from panic (will retry next tick): %v", r)
		}
	}()
	if !cloudsync.RelayWanted(ctx, d.Db) {
		return
	}
	have := cloudsync.RelayHave(ctx, d.Db, clock.Now())
	u := strings.TrimSuffix(primary, "/") + "/api/sync/notices?have=" + url.QueryEscape(have)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := client.Do(req)
	if err != nil {
		return // the admin poll just answered; transient, next tick retries
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// 404 from a main that predates the relay; 403 right after a role
		// change; 409 from a main that is itself a replica.
		// Keyed WARN once per outage, INFO while it stays open (like plugin sync).
		if resp.StatusCode != http.StatusNotFound {
			warnPluginSyncOnce(relayRefusedKey, "notice relay: main till answered %s; keeping the held set", resp.Status)
		}
		return
	}
	logging.ResolveProblems(relayRefusedKey)
	body, err := io.ReadAll(io.LimitReader(resp.Body, relayMaxBody+1))
	if err != nil {
		return
	}
	if len(body) > relayMaxBody {
		logging.L().Warnf("notice relay: answer over 256 KiB discarded")
		return
	}
	var out struct {
		Data struct {
			Version   string            `json:"version"`
			Unchanged bool              `json:"unchanged"`
			Items     []json.RawMessage `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		logging.L().Warnf("notice relay: unreadable answer ignored: %v", err)
		return
	}
	if out.Data.Unchanged {
		return
	}
	// The main never sends an empty version, so {"data":null} or {"data":{}}
	// is not a set: never mirror an empty one from it.
	if out.Data.Version == "" {
		logging.L().Warnf("notice relay: answer without a version ignored")
		return
	}
	if err := cloudsync.ApplyNoticeRelay(ctx, d.Db, out.Data.Items, clock.Now()); err != nil {
		logging.L().Warnf("notice relay: not stored (will retry next tick): %v", err)
		return
	}
}
