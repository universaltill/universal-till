package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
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
		if _, ok := syncTill(w, r, tills); !ok {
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
		if !posRepo.OrderNoLocationActive(r.Context()) {
			// Not every till reports the capability yet: each till keeps its block.
			reply(w, http.StatusConflict, nil, "not_active")
			return
		}
		no, err := posRepo.IssueLocationDisplayNo(r.Context(), nil, strings.TrimSpace(req.SaleID), strings.TrimSpace(req.RegisterID))
		if err != nil {
			logging.L().Errorf("order number: issue: %v", err)
			reply(w, http.StatusInternalServerError, nil, "issue_failed")
			return
		}
		reply(w, http.StatusOK, map[string]any{"display_no": no}, "")
	})
	client := lantls.NewPeerClient(2 * time.Second)
	pos.RemoteOrderNo = func(ctx context.Context, saleID, registerID string) (data.OrderNoMode, string) {
		return remoteOrderNoAsk(ctx, d, client, saleID, registerID)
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
func remoteOrderNoAsk(ctx context.Context, d *common.Deps, client *http.Client, saleID, registerID string) (data.OrderNoMode, string) {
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
	body, _ := json.Marshal(map[string]string{"sale_id": saleID, "register_id": registerID})
	cctx, cancel := context.WithTimeout(ctx, orderNoTimeout(ctx, d))
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, strings.TrimSuffix(primary, "/")+"/api/sync/order-no", strings.NewReader(string(body)))
	if err != nil {
		return offline()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := client.Do(req)
	if err != nil {
		return offline()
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
			} `json:"data"`
		}
		if json.NewDecoder(http.MaxBytesReader(nil, resp.Body, orderNoMaxBody)).Decode(&out) != nil || strings.TrimSpace(out.Data.DisplayNo) == "" {
			return offline()
		}
		remember("1")
		return data.OrderNoRemote, strings.TrimSpace(out.Data.DisplayNo)
	case http.StatusConflict, http.StatusNotFound, http.StatusForbidden:
		// 409 not_active, or an older main that has no such route: own block.
		if resp.StatusCode == http.StatusConflict && answerIsTillReplaced(resp) {
			return offline()
		}
		remember("0")
		return data.OrderNoLegacy, ""
	}
	return offline()
}
