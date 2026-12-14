package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// ADR-0259: the order number is one sequence per shop location, issued by the
// main till. An additional till asks here once per sale, with the sale id as
// the idempotency token, BEFORE the sale's transaction opens. The receipt
// number is not touched.

const (
	// orderNoCapsHeader carries a till's capabilities on its ping.
	orderNoCapsHeader = "X-UT-Capabilities"
	// orderNoTimeoutKey is the per-till setting (milliseconds) after which an
	// additional till stops waiting for the main till. Default 1500.
	orderNoTimeoutKey = "sync.order_no_timeout_ms"
	// orderNoActiveKey remembers, per till, that the main till last said the
	// shared sequence is in force ("1") or not ("0"). Offline, only "1"
	// switches this till to its letter numbers.
	orderNoActiveKey = "sync.order_no_location"
	// orderNoMaxBody bounds the request.
	orderNoMaxBody = 4 << 10
)

// orderNoTimeout is the wait for the main till's answer.
func orderNoTimeout(ctx context.Context, d *common.Deps) time.Duration {
	if d.Settings != nil {
		if v, _, _ := d.Settings.Get(ctx, orderNoTimeoutKey); strings.TrimSpace(v) != "" {
			if ms, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && ms >= 200 && ms <= 10000 {
				return time.Duration(ms) * time.Millisecond
			}
		}
	}
	return 1500 * time.Millisecond
}

// orderNoRedialEvery bounds how often a skipped ask pokes the link client.
const orderNoRedialEvery = 5 * time.Second

// orderNoAskGate is an additional till's in-process memo of whether the main
// till is known down, so a sale does not pay the ask's timeout again and again
// (ADR-0259 D4/D5). Known down is decided locally, with no network call.
type orderNoAskGate struct {
	mu         sync.Mutex
	failed     bool                       // last ask failed by transport/timeout/5xx/bad body
	contactAt  time.Time                  // d.MainContact() snapshot taken at that failure
	lastRedial time.Time                  // when a skipped ask last poked the link
	now        func() time.Time           // test seam
	gone       func(context.Context) bool // test seam: the link chip says the main till is gone
	redial     func()                     // test seam: re-probe the link now
}

func newOrderNoAskGate(d *common.Deps) *orderNoAskGate {
	return &orderNoAskGate{
		now:  time.Now,
		gone: func(ctx context.Context) bool { return replicaLinkView(ctx, d).mainTillGone() },
		redial: func() {
			if d.LinkClient != nil {
				d.LinkClient.Redial()
			}
		},
	}
}

// knownDown: the chip says gone, or the last ask failed and no contact with
// the main till has happened since (any later contact clears it).
func (g *orderNoAskGate) knownDown(ctx context.Context, d *common.Deps) bool {
	if g.gone(ctx) {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.failed && d.MainContact().Equal(g.contactAt)
}

// skip pokes a rate-limited re-probe for an ask that is not sent.
func (g *orderNoAskGate) skip() {
	g.mu.Lock()
	now := g.now()
	poke := now.Sub(g.lastRedial) >= orderNoRedialEvery
	if poke {
		g.lastRedial = now
	}
	g.mu.Unlock()
	if poke {
		g.redial()
	}
}

// record notes how the last ask ended: failed=true for no answer from the
// main till (transport, timeout, 5xx, bad body), false once it answered.
func (g *orderNoAskGate) record(d *common.Deps, failed bool) {
	g.mu.Lock()
	g.failed = failed
	g.contactAt = d.MainContact()
	g.mu.Unlock()
}

// registerSyncOrderNo mounts the main-till issuer and wires pos.RemoteOrderNo.
func registerSyncOrderNo(mux *http.ServeMux, d *common.Deps) {
	tills := data.NewTillsRepo(d.Db)
	posRepo := data.NewPOSRepo(d.Db)
	reply := func(w http.ResponseWriter, status int, payload any, errCode string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": payload, "error": nilIfEmpty(errCode)})
	}
	mux.HandleFunc("POST /api/sync/order-no", func(w http.ResponseWriter, r *http.Request) {
		caller, ok := syncTill(w, r, tills)
		if !ok {
			reply(w, http.StatusUnauthorized, nil, "unauthorized")
			return
		}
		if refuseIfReplaced(w, r, d) {
			return
		}
		replica, err := data.NewSettingsRepo(d.Db).IsReplica(r.Context())
		if err != nil {
			common.LocalizedError(w, r, http.StatusInternalServerError, "sync.error.apply_failed")
			return
		}
		if replica {
			reply(w, http.StatusForbidden, nil, "not_main")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, orderNoMaxBody)
		var req struct {
			SaleID     string `json:"sale_id"`
			RegisterID string `json:"register_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.SaleID) == "" || len(req.SaleID) > 64 {
			reply(w, http.StatusBadRequest, nil, "bad_request")
			return
		}
		no, inForce, err := posRepo.IssueLocationDisplayNoIfInForce(r.Context(), strings.TrimSpace(req.SaleID), strings.TrimSpace(req.RegisterID))
		if err != nil {
			logging.L().Errorf("order number: issue: %v", err)
			reply(w, http.StatusInternalServerError, nil, "issue_failed")
			return
		}
		if !inForce {
			// The shared sequence is not in force (it starts at a day close,
			// when every till reports the capability): each till keeps its block.
			reply(w, http.StatusConflict, nil, "not_active")
			return
		}
		payload := map[string]any{"display_no": no}
		// ut-docs#8210: a till whose receipt prefix has no number gets one for
		// its offline letter. A failure never costs the shared number.
		if n, gerr := tills.GrantOrderNoTillNo(r.Context(), caller.ID); gerr != nil {
			logging.L().Errorf("order number: grant till no: %v", gerr)
		} else if n > 0 {
			payload["till_no"] = n
		}
		reply(w, http.StatusOK, payload, "")
	})
	client := lantls.NewPeerClient(2 * time.Second)
	gate := newOrderNoAskGate(d)
	pos.RemoteOrderNo = func(ctx context.Context, saleID, registerID string) (data.OrderNoMode, string) {
		return remoteOrderNoAsk(ctx, d, client, gate, saleID, registerID)
	}
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// remoteOrderNoAsk asks the main till for saleID's number. It returns the
// mode the sale's order number is to be issued in. The call is bounded by the
// order-number timeout; a failure never blocks the sale (ADR-0003).
func remoteOrderNoAsk(ctx context.Context, d *common.Deps, client *http.Client, gate *orderNoAskGate, saleID, registerID string) (data.OrderNoMode, string) {
	primary := d.SyncPrimaryURL(ctx)
	if primary == "" || d.Settings == nil {
		return data.OrderNoLegacy, ""
	}
	bearer, _, _ := d.Settings.Get(ctx, "sync.bearer")
	bearer = strings.TrimSpace(bearer)
	if bearer == "" {
		return data.OrderNoLegacy, ""
	}
	known, _, _ := d.Settings.Get(ctx, orderNoActiveKey)
	offline := func() (data.OrderNoMode, string) {
		if strings.TrimSpace(known) == "1" {
			return data.OrderNoOffline, ""
		}
		return data.OrderNoLegacy, ""
	}
	if gate.knownDown(ctx, d) {
		// No request, no wait: the next sale after any contact asks again.
		gate.skip()
		return offline()
	}
	body, _ := json.Marshal(map[string]string{"sale_id": saleID, "register_id": registerID})
	cctx, cancel := context.WithTimeout(ctx, orderNoTimeout(ctx, d))
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, strings.TrimSuffix(primary, "/")+"/api/sync/order-no", strings.NewReader(string(body)))
	if err != nil {
		return offline()
	}
	// failedAsk is every end of the ask where the main till did not answer.
	failedAsk := func() (data.OrderNoMode, string) {
		gate.record(d, true)
		return offline()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := client.Do(req)
	if err != nil {
		return failedAsk()
	}
	defer resp.Body.Close()
	remember := func(v string) {
		if strings.TrimSpace(known) != v {
			_ = d.Settings.Set(ctx, orderNoActiveKey, v)
		}
	}
	switch resp.StatusCode {
	case http.StatusOK:
		var out struct {
			Data struct {
				DisplayNo string `json:"display_no"`
				TillNo    int    `json:"till_no"`
			} `json:"data"`
		}
		if json.NewDecoder(http.MaxBytesReader(nil, resp.Body, orderNoMaxBody)).Decode(&out) != nil || strings.TrimSpace(out.Data.DisplayNo) == "" {
			return failedAsk()
		}
		d.MarkMainContact(time.Now())
		gate.record(d, false)
		remember("1")
		if n := out.Data.TillNo; n >= 2 && n <= 9999 {
			if stored, _, _ := d.Settings.Get(ctx, data.OrderNoTillNoKey); strings.TrimSpace(stored) != strconv.Itoa(n) {
				_ = d.Settings.Set(ctx, data.OrderNoTillNoKey, strconv.Itoa(n))
			}
		}
		return data.OrderNoRemote, strings.TrimSpace(out.Data.DisplayNo)
	case http.StatusConflict, http.StatusNotFound, http.StatusForbidden:
		// 409 not_active, or an older main that has no such route: own block.
		if resp.StatusCode == http.StatusConflict && answerIsTillReplaced(resp) {
			return offline()
		}
		gate.record(d, false)
		remember("0")
		return data.OrderNoLegacy, ""
	}
	return failedAsk()
}
