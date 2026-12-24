package pages

import (
	"bytes"
	"net/http"
	"sync"
	"time"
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
)

type kioskAnswers struct {
	mu   sync.Mutex
	byID map[string]*kioskAnswer
}

// kioskAnswer is one checkout's answer; its fields are readable once done is
// closed. status 0: the request ended without an answer, or never ran (spent).
type kioskAnswer struct {
	at     time.Time
	spent  bool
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
// till has keeps its answer. false: there is no room to remember it.
func (k *kioskAnswers) spend(id string, now time.Time) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.byID[id] != nil {
		return true
	}
	k.pruneLocked(now)
	if len(k.byID) >= kioskAnswerCap {
		return false
	}
	a := &kioskAnswer{at: now, spent: true, done: make(chan struct{})}
	close(a.done)
	k.byID[id] = a
	return true
}

// pruneLocked makes room for one more id: it drops what is past the retention
// and, at the cap, the oldest answer. Never a running checkout or a spent id.
func (k *kioskAnswers) pruneLocked(now time.Time) {
	oldestID := ""
	for i, a := range k.byID {
		select {
		case <-a.done:
		default:
			continue
		}
		if now.Sub(a.at) > kioskAnswerRetention {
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
