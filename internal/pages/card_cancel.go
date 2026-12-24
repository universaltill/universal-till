package pages

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// The cashier's Cancel on the waiting-for-card screen of a plugin card reader
// (the card reader picker's Confirm). The tender request is still open and
// waits for the plugin's authorize answer; Cancel only REQUESTS a cancel from
// the plugin that is running that authorize (payment.<key>.cancel, a second
// plugin call: the runtime allows several). It never decides the sale: the
// open tender request still gets the plugin's own verdict, which is a
// definitive "cancelled" (nothing was charged), a normal approval when the
// customer had already paid, or outcome_unknown. Core never guesses a decline.

// A plugin prints decline_code declineCodeCancelled (tap_gate.go) when the
// provider confirmed the request ended cancelled and nothing was charged;
// tenderDeclineKey shows pos.toast.payment_cancelled for it.

// cancelCallTimeout bounds the cancel dispatch: the cashier is waiting and the
// authorize call it targets is itself bounded.
const cancelCallTimeout = 8 * time.Second

// activeCardAuth is one plugin authorize that is in flight right now.
type activeCardAuth struct {
	Method      string
	ReaderRef   string
	Currency    string
	Amount, Tip int64 // minor units, as sent to the plugin
}

var cardAuthActive = struct {
	sync.Mutex
	m map[string]activeCardAuth // by authorize request id
}{m: map[string]activeCardAuth{}}

// noteAuthorizeActive records an authorize dispatch for the time it runs. The
// returned func removes it (call it once the dispatch returns).
func noteAuthorizeActive(requestID string, a activeCardAuth) func() {
	if requestID == "" {
		return func() {}
	}
	cardAuthActive.Lock()
	cardAuthActive.m[requestID] = a
	cardAuthActive.Unlock()
	return func() {
		cardAuthActive.Lock()
		delete(cardAuthActive.m, requestID)
		cardAuthActive.Unlock()
	}
}

func activeCardAuths() map[string]activeCardAuth {
	cardAuthActive.Lock()
	defer cardAuthActive.Unlock()
	out := make(map[string]activeCardAuth, len(cardAuthActive.m))
	for k, v := range cardAuthActive.m {
		out[k] = v
	}
	return out
}

// requestCardCancel asks the plugin of every authorize in flight to cancel it
// and returns how many plugins took the request. Nothing in flight, or a
// plugin without a cancel hook, counts as zero.
func requestCardCancel(ctx context.Context, d *common.Deps) int {
	active := activeCardAuths()
	if len(active) == 0 {
		return 0
	}
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		log.Printf("card cancel: payment entries lookup failed: %v", err)
		return 0
	}
	bus := plugins.SharedBus(d.Db)
	taken := 0
	for requestID, a := range active {
		for _, e := range entries {
			if e.EntryKey != a.Method || e.TriggerEvent == "" {
				continue
			}
			event := strings.TrimSuffix(e.TriggerEvent, ".requested") + ".cancel"
			if !bus.HasSubscribers(event) {
				break // this plugin has no cancel hook: the cashier is told so
			}
			payload := map[string]any{"authorize_request_id": requestID, "method": a.Method}
			if a.ReaderRef != "" {
				payload["reader_id"] = a.ReaderRef
			}
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelCallTimeout)
			_, perr := bus.PublishAuthorize(cctx, event, payload)
			cancel()
			if perr != nil {
				log.Printf("card cancel: %s for method %q failed: %v", event, a.Method, perr)
				break
			}
			taken++
			break
		}
	}
	return taken
}

func registerCardCancel(mux *http.ServeMux, d *common.Deps) {
	// Any signed-in role may cancel a payment it can see waiting. The answer
	// only says whether a plugin took the request; the verdict comes back on the
	// still-open tender request.
	mux.HandleFunc("POST /pay/card/cancel", func(w http.ResponseWriter, r *http.Request) {
		if !tapSignedIn(w, r) {
			return
		}
		n := requestCardCancel(r.Context(), d)
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"requested": n > 0}, "error": nil})
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b)
	})

	// Where the waiting payment is (ut-docs#6577), polled by the waiting panel.
	mux.HandleFunc("GET /pay/card/progress", func(w http.ResponseWriter, r *http.Request) {
		if !tapSignedIn(w, r) {
			return
		}
		poll, progress := cardProgress(r.Context(), d)
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"poll": poll, "progress": progress}, "error": nil})
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b)
	})
}
