package pages

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
)

// sales.receipts.main.v1, replica side (ut-docs#3707, ADR-0149 §5): ask the
// main till for today's receipts over the sync bearer. Bounded on every axis:
// a 2 s timeout, a body cap, ONE cached answer for 30 s (a till's caches are
// bounded) and concurrent readers share one request (the mutex is held across
// the fetch, so a second reader waits at most the timeout and then reads the
// cache). Never on the sale path (ADR-0003): only a plugin's view call reaches
// it, and any failure is an error the view reports as "unavailable".

const (
	mainReceiptsTimeout = 2 * time.Second
	mainReceiptsTTL     = 30 * time.Second
	// mainReceiptsBodyCap is above the 256 KiB the main till sends.
	mainReceiptsBodyCap = 512 << 10
)

var errMainReceiptsUnavailable = errors.New("main till receipts unavailable")

type mainReceiptsSource struct {
	client  *http.Client
	timeout time.Duration
	now     func() time.Time

	mu    sync.Mutex
	key   string // base URL + bearer of the answer held
	at    time.Time
	value data.MainReceipts
	have  bool
}

func newMainReceiptsSource(client *http.Client) *mainReceiptsSource {
	return &mainReceiptsSource{client: client, timeout: mainReceiptsTimeout, now: time.Now}
}

func init() {
	data.SetCoreViewMainReceipts(newMainReceiptsSource(lantls.NewPeerClient(mainReceiptsTimeout)).fetch)
}

func (s *mainReceiptsSource) fetch(ctx context.Context, db *sql.DB) (data.MainReceipts, error) {
	d := &common.Deps{Db: db, Settings: settings.NewStore(db)}
	base, bearer, ok := d.SyncTarget(ctx)
	if !ok {
		return data.MainReceipts{}, errMainReceiptsUnavailable
	}
	key := base + "\x00" + bearer

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.have && s.key == key && s.now().Sub(s.at) < mainReceiptsTTL {
		return s.value, nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/sync/receipts", nil)
	if err != nil {
		return data.MainReceipts{}, errMainReceiptsUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := s.client.Do(req)
	if err != nil {
		return data.MainReceipts{}, fmt.Errorf("%w: %v", errMainReceiptsUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return data.MainReceipts{}, fmt.Errorf("%w: main answered %s", errMainReceiptsUnavailable, resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, mainReceiptsBodyCap+1))
	if err != nil || len(raw) > mainReceiptsBodyCap {
		return data.MainReceipts{}, errMainReceiptsUnavailable
	}
	var out struct {
		Data data.MainReceipts `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return data.MainReceipts{}, errMainReceiptsUnavailable
	}
	s.key, s.at, s.value, s.have = key, s.now(), out.Data, true
	return out.Data, nil
}
