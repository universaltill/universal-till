package cardreaders

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// ListQuerier runs `payment.<method>.readers` {"op":"list"} and returns the
// raw answer. Injected (pages owns the plugin bus; slices 2/3 supply the
// credential).
type ListQuerier func(ctx context.Context, method string) (json.RawMessage, error)

// AutoAdder is the registry side; *data.CardReaderRepo satisfies it.
type AutoAdder interface {
	AddDiscovered(ctx context.Context, in data.DiscoveredReader) (data.DiscoveredResult, error)
}

// AutoAddInput is one auto-add attempt.
type AutoAddInput struct {
	Method       string
	PluginID     string
	TestShop     bool   // caller: the cached test-shop flag (error = false); never read on the sale path
	FallbackName string // caller's translated default name, used when the label is empty
}

// AutoAddReason says why a row was or was not added.
type AutoAddReason string

const (
	ReasonAdded          AutoAddReason = "added"
	ReasonLiveShop       AutoAddReason = "live_shop"
	ReasonSeveral        AutoAddReason = "several"
	ReasonNone           AutoAddReason = "none"
	ReasonHasReaders     AutoAddReason = "has_readers"
	ReasonAlreadyPresent AutoAddReason = "already_present"
	ReasonLimit          AutoAddReason = "limit"
	ReasonUnavailable    AutoAddReason = "unavailable"  // querier error, timeout, panic
	ReasonStoreFailed    AutoAddReason = "store_failed" // repo error; logged
)

// AutoAddResult is what AutoAdd did. ID, Name, Kind and Ref are set only when
// Added (the slice-3 audit needs them). Found is the parsed list.
type AutoAddResult struct {
	Added               bool
	Reason              AutoAddReason
	ID, Name, Kind, Ref string
	Found               []Listed
}

// autoAddMu serialises the store call in-process; the unique index stays the
// cross-process backstop.
var autoAddMu sync.Mutex

// storeTimeout bounds the registry write, separate from the list Deadline.
const storeTimeout = 5 * time.Second

var errListPanic = errors.New("cardreaders: list query panicked")

type listReply struct {
	raw json.RawMessage
	err error
}

// AutoAdd runs the list query (bounded by Deadline) and, for a test shop with
// exactly one online (ready|busy) reader and no active reader on the method,
// adds it with source=auto. It never returns an error: every failure is a
// Reason, so the settings page always renders (offline-first).
func AutoAdd(parent context.Context, in AutoAddInput, q ListQuerier, store AutoAdder) AutoAddResult {
	ctx, cancel := context.WithTimeout(parent, Deadline)
	defer cancel()
	ch := make(chan listReply, 1) // buffered: the sender never blocks
	go func() {
		defer logging.RecoverAndLog("cardreaders.autoadd.list")
		// Runs before RecoverAndLog (LIFO): a panicking querier still gets
		// AutoAdd an immediate "unavailable" instead of the full Deadline.
		replied := false
		defer func() {
			if !replied {
				ch <- listReply{err: errListPanic}
			}
		}()
		raw, err := q(ctx, in.Method)
		replied = true
		ch <- listReply{raw, err}
	}()
	var rep listReply
	select {
	case rep = <-ch:
	case <-ctx.Done():
		return AutoAddResult{Reason: ReasonUnavailable}
	}
	if rep.err != nil {
		return AutoAddResult{Reason: ReasonUnavailable}
	}
	found, truncated := ParseListAnswerTrunc(rep.raw)
	res := AutoAddResult{Found: found}
	if !in.TestShop {
		res.Reason = ReasonLiveShop
		return res
	}
	var online []Listed
	for _, l := range found {
		if l.State == Ready || l.State == Busy {
			online = append(online, l)
		}
	}
	switch {
	case truncated:
		// a partial list cannot prove "exactly one online reader"
		res.Reason = ReasonSeveral
		return res
	case len(online) == 0:
		res.Reason = ReasonNone
		return res
	case len(online) > 1:
		res.Reason = ReasonSeveral
		return res
	}
	l := online[0]
	name := l.Label
	if name == "" {
		name = in.FallbackName
	}
	// the list query's ctx is spent (up to Deadline): the store gets its own
	// bound, derived from the caller's parent.
	sctx, scancel := context.WithTimeout(parent, storeTimeout)
	defer scancel()
	autoAddMu.Lock()
	out, err := store.AddDiscovered(sctx, data.DiscoveredReader{
		MethodKey: in.Method, PluginID: in.PluginID, ReaderRef: l.Ref, Name: name, OnlyIfMethodEmpty: true,
	})
	autoAddMu.Unlock()
	if err != nil {
		logging.L().Warnf("card readers: auto-add failed (reader ...%s): %v", tail4(l.Ref), err)
		res.Reason = ReasonStoreFailed
		return res
	}
	switch out.Outcome {
	case data.DiscoveredAdded:
		res.Added, res.Reason = true, ReasonAdded
		res.ID, res.Name, res.Kind, res.Ref = out.Reader.ID, out.Reader.Name, out.Reader.Kind, out.Reader.ReaderRef
	case data.DiscoveredAlreadyPresent:
		res.Reason = ReasonAlreadyPresent
	case data.DiscoveredMethodHasReaders:
		res.Reason = ReasonHasReaders
	case data.DiscoveredLimit:
		res.Reason = ReasonLimit
	default:
		res.Reason = ReasonStoreFailed
	}
	return res
}

func tail4(s string) string {
	if len(s) > 4 {
		return s[len(s)-4:]
	}
	return s
}
