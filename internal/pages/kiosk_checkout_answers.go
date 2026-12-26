package pages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/pos"
)

// Kiosk checkout answers (ut-docs#8740, ADR-0277). A browser resends a POST by
// itself when its connection drops. The kiosk page mints one request id per
// checkout (X-UT-Tender-Request, like the cashier screen); the till runs each
// id once, and a copy gets the answer of the first request: it waits for it
// while the payment runs, and is shown the paid order, or the refusal, after.
//
// Kept here and not on the basket engine: a table guest's engine is removed
// with its session when the order completes, and a late copy would then meet
// the walk-up basket. The id is 128 random bits known only to the page that
// sent it, so an answer never reaches another customer.
const (
	kioskAnswerRetention = 30 * time.Minute // as the cashier's request ids
	kioskAnswerCap       = 256
	// A given-up id only guards against a checkout that is still on its way;
	// the deadline below refuses that one anyway, so ten minutes is ample.
	// Each address keeps its newest few, so one address cannot fill the table.
	kioskSpentRetention = 10 * time.Minute
	kioskSpentPerSource = 8
	// kioskStartWindow: a checkout must START within this time of the tap
	// (X-UT-Tender-Deadline). The page waits 330 s in all: up to 300 s on
	// the card machine plus 30 s to save the sale. A checkout that reaches
	// the till later than this would run on after the page stopped waiting,
	// or, after the kiosk reset, on the next customer's basket.
	kioskStartWindow = 30 * time.Second
	// kioskClockSlack: the page computes the deadline in the till's clock
	// from the till time it was given at page load; this absorbs that load.
	kioskClockSlack = 5 * time.Second
)

// kioskCheckoutBeforeStart (tests only) runs just before the till decides
// whether a checkout may still start, with the request's own context.
var kioskCheckoutBeforeStart func(context.Context)

// kioskBasketToken names the basket the customer was shown, for the picker's
// form: it changes when the basket is reset for the next customer (or its
// payment attempt is rotated after a failure, when the window is drawn again).
// Derived from the attempt id, never the id itself, which keys card requests.
func kioskBasketToken(eng *pos.Service) string {
	sum := sha256.Sum256([]byte("kiosk-basket\x00" + eng.TenderAttemptID()))
	return hex.EncodeToString(sum[:16])
}

// kioskWhyNotStart returns why a checkout must not start now, "" if it may.
// Checked again right before the payment or order starts. A request without a
// request id comes from a page older than this check: only its connection is
// checked.
func kioskWhyNotStart(r *http.Request, eng *pos.Service, reqID string, now time.Time) string {
	if r.Context().Err() != nil {
		return "its connection closed"
	}
	if reqID == "" {
		return ""
	}
	ms, err := strconv.ParseInt(r.Header.Get("X-UT-Tender-Deadline"), 10, 64)
	if err != nil {
		return "it has no deadline"
	}
	deadline := time.UnixMilli(ms)
	if now.After(deadline) {
		return fmt.Sprintf("it arrived %s after its deadline", now.Sub(deadline).Round(time.Millisecond))
	}
	if deadline.Sub(now) > kioskStartWindow+kioskClockSlack {
		return "its deadline is too far ahead"
	}
	if r.Form.Get("basket") != kioskBasketToken(eng) {
		return "it was made for another basket"
	}
	return ""
}

type kioskAnswers struct {
	mu   sync.Mutex
	byID map[string]*kioskAnswer
}

// kioskAnswer is one checkout's answer; its fields are readable once done is
// closed. status 0: the request ended without an answer, or never ran (spent).
type kioskAnswer struct {
	at     time.Time
	spent  bool
	source string // spent only: the address that gave it up
	done   chan struct{}
	status int
	header http.Header
	body   bytes.Buffer
}

func newKioskAnswers() *kioskAnswers { return &kioskAnswers{byID: map[string]*kioskAnswer{}} }

// begin registers id, or returns the answer already registered for it
// (isCopy).
func (k *kioskAnswers) begin(id string, now time.Time) (a *kioskAnswer, isCopy bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if a := k.byID[id]; a != nil {
		return a, true
	}
	k.pruneLocked(now)
	a = &kioskAnswer{at: now, done: make(chan struct{})}
	k.byID[id] = a
	return a, false
}

// spend marks an id the page gave up before the till had it, so a checkout
// that arrives late never runs on whatever basket is there by then. An id the
// till has keeps its answer. false: there is no room to remember it (the page
// asks again).
func (k *kioskAnswers) spend(id, source string, now time.Time) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.byID[id] != nil {
		return true
	}
	k.pruneLocked(now)
	n, oldestID := 0, ""
	for i, a := range k.byID {
		if a.spent && a.source == source {
			n++
			if oldestID == "" || a.at.Before(k.byID[oldestID].at) {
				oldestID = i
			}
		}
	}
	if n >= kioskSpentPerSource {
		delete(k.byID, oldestID)
	}
	if len(k.byID) >= kioskAnswerCap {
		return false
	}
	a := &kioskAnswer{at: now, spent: true, source: source, done: make(chan struct{})}
	close(a.done)
	k.byID[id] = a
	return true
}

// pruneLocked makes room for one more id: it drops what is past its retention
// and, at the cap, the oldest answer. Never a running checkout; a spent id
// leaves by its own retention or its address's cap (spend).
func (k *kioskAnswers) pruneLocked(now time.Time) {
	oldestID := ""
	for i, a := range k.byID {
		select {
		case <-a.done:
		default:
			continue
		}
		if now.Sub(a.at) > kioskAnswerRetention || (a.spent && now.Sub(a.at) > kioskSpentRetention) {
			delete(k.byID, i)
		} else if a.spent {
			continue
		} else if oldestID == "" || a.at.Before(k.byID[oldestID].at) {
			oldestID = i
		}
	}
	if len(k.byID) >= kioskAnswerCap && oldestID != "" {
		delete(k.byID, oldestID)
	}
}

func (k *kioskAnswers) known(id string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.byID[id] != nil
}

// replay writes the first request's answer to its copy, waiting for it while
// the payment runs. The wait ends with the copy's own client.
func (a *kioskAnswer) replay(w http.ResponseWriter, r *http.Request) {
	select {
	case <-a.done:
	case <-r.Context().Done():
		return
	}
	if a.status == 0 {
		refuseKioskCheckout(w, http.StatusConflict)
		return
	}
	for key, v := range a.header {
		w.Header()[key] = append([]string(nil), v...)
	}
	w.WriteHeader(a.status)
	_, _ = w.Write(a.body.Bytes())
}

// record returns w, also keeping what is written to it in a.
func (a *kioskAnswer) record(w http.ResponseWriter) http.ResponseWriter {
	return &kioskAnswerWriter{ResponseWriter: w, a: a}
}

type kioskAnswerWriter struct {
	http.ResponseWriter
	a *kioskAnswer
}

func (w *kioskAnswerWriter) WriteHeader(status int) {
	if w.a.status == 0 {
		w.a.status, w.a.header = status, w.Header().Clone()
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *kioskAnswerWriter) Write(b []byte) (int, error) {
	if w.a.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	w.a.body.Write(b)
	return w.ResponseWriter.Write(b)
}

func (w *kioskAnswerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
