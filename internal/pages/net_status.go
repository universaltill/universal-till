package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/netreach"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// registerNetStatus: GET /ui/net-status, polled by the status-bar script in
// base.html every 10 s (ut-docs#3095). It answers from netreach.Monitor's
// cache and never waits on the network:
//
//	{"data":{"cloud_reachable":true|false|null,
//	         "reason":"dns"|...|null, "checked_at":"RFC3339"|null,
//	         "last_sync_age_s":N|null},"error":null}
//
// null = unknown (no probe yet, or disabled: no endpoint, or a loopback
// dev/e2e endpoint). The light shows "No internet" on false, unless the till
// had a successful cloud round trip in the last few minutes
// (last_sync_age_s): then the probe is the odd one out and the light stays
// quiet. reason is the closed failure code of the last probe (tooltip and
// bug report); checked_at is when it ran. Checkout never reads this
// (ADR-0044 D1 — the sale's offline flag stays navigator.onLine).
func registerNetStatus(mux *http.ServeMux, d *common.Deps) {
	src := netStatusSource{Status: d.NetReach.Status, Failure: d.NetReach.LastFailure}
	if d.Settings != nil {
		src.LastSync = func(ctx context.Context) time.Time {
			return enroll.CurrentCardStatus(ctx, d.Settings).LastCheckin
		}
	}
	mux.HandleFunc("GET /ui/net-status", netStatusHandler(src))
}

// netStatusSkewS is the clock skew (seconds) a check-in time may lead by.
const netStatusSkewS = 120

// netStatusSource are the handler's inputs; only Status is required.
type netStatusSource struct {
	Status   func() netreach.State
	Failure  func() (reason string, checkedAt time.Time)
	LastSync func(context.Context) time.Time // last successful cloud check-in; zero = never
	Now      func() time.Time
}

func netStatusHandler(src netStatusSource) http.HandlerFunc {
	now := src.Now
	if now == nil {
		now = time.Now
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		st := src.Status()
		data := map[string]any{
			"cloud_reachable": st.Reachable(),
			"reason":          nil,
			"checked_at":      nil,
			"last_sync_age_s": nil,
		}
		if src.Failure != nil {
			reason, at := src.Failure()
			if st == netreach.Unreachable && reason != "" {
				data["reason"] = reason
			}
			if !at.IsZero() {
				data["checked_at"] = at.UTC().Format(time.RFC3339)
			}
		}
		if src.LastSync != nil {
			if last := src.LastSync(r.Context()); !last.IsZero() {
				age := int64(now().Sub(last) / time.Second)
				switch {
				case age >= -netStatusSkewS && age < 0: // small clock skew counts as just now
					data["last_sync_age_s"] = int64(0)
				case age >= 0:
					data["last_sync_age_s"] = age
				} // further in the future: not a usable timestamp, stays null
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "error": nil})
	}
}
