package unsignedsales

import (
	"context"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// Settings keys. Till-local (data.PerTillSettingPrefixes).
const (
	KeyMode        = "fiscal.unsigned_send.mode"
	KeyDestination = "fiscal.unsigned_send.destination"
	// KeyConfirmedHost holds the destination host the manager confirmed when
	// enabling; a destination change clears the need to re-confirm only if the
	// host is the same.
	KeyConfirmedHost = "fiscal.unsigned_send.confirmed_host"

	ModeOff    = "off"
	ModeManual = "manual"
	ModeAuto   = "auto"
)

// Retry bounds. Offline-first: the worker is its own goroutine and never sits
// in a sale's path.
const (
	MaxAttempts   = 8
	BatchSize     = 200
	BaseBackoff   = time.Minute
	MaxBackoff    = time.Hour
	TickEvery     = time.Minute
	maxBatchesRun = 10
)

// Backoff is the wait after the given number of failed attempts (1 => 1 min,
// doubling, capped at one hour).
func Backoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	d := BaseBackoff
	for i := 1; i < attempts; i++ {
		d *= 2
		if d >= MaxBackoff {
			return MaxBackoff
		}
	}
	return d
}

// Setup is what the sender reads each run.
type Setup struct {
	Mode        string
	Destination string
}

// Result is what one run did.
type Result struct {
	Queued  int
	Sent    int // sales delivered
	Batches int
	Failed  bool
	ErrCode string
	Skipped string // "disabled" | "mode_off" | "no_destination" | "not_auto" | ""
}

// Sender queues unsigned sales and delivers them through a sink.
type Sender struct {
	Repo    *data.POSRepo
	Enabled func() bool
	Load    func(ctx context.Context) (Setup, error)
	NewSink func(dest string) (UnsignedSalesSink, error)
	Now     func() time.Time

	mu sync.Mutex // one run at a time
}

func (s *Sender) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Run does one pass. manual=true is the "Send now" button (needs mode manual or
// auto); manual=false is the background tick (needs mode auto). With the
// feature switch off, mode off, or no destination, it does nothing at all.
func (s *Sender) Run(ctx context.Context, manual bool) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Enabled == nil || !s.Enabled() {
		return Result{Skipped: "disabled"}, nil
	}
	cfg, err := s.Load(ctx)
	if err != nil {
		return Result{}, err
	}
	switch {
	case cfg.Mode != ModeManual && cfg.Mode != ModeAuto:
		return Result{Skipped: "mode_off"}, nil
	case cfg.Destination == "":
		return Result{Skipped: "no_destination"}, nil
	case !manual && cfg.Mode != ModeAuto:
		return Result{Skipped: "not_auto"}, nil
	}
	sink, err := s.NewSink(cfg.Destination)
	if err != nil {
		return Result{Failed: true, ErrCode: Code(err)}, nil
	}
	var res Result
	if manual {
		if err := s.Repo.ResetUnsignedRetry(ctx, MaxAttempts); err != nil {
			return res, err
		}
	}
	if res.Queued, err = s.Repo.QueueUnsignedSales(ctx, s.now()); err != nil {
		return res, err
	}
	for i := 0; i < maxBatchesRun; i++ {
		if ctx.Err() != nil {
			return res, nil
		}
		b, err := s.Repo.ClaimUnsignedBatch(ctx, s.now(), BatchSize, MaxAttempts)
		if err != nil {
			return res, err
		}
		if b == nil {
			return res, nil
		}
		sendCtx, cancel := context.WithTimeout(ctx, SendTimeout)
		serr := sink.Send(sendCtx, Batch{ID: b.ID, Payload: BuildPayload(b.ID, b.Sales, s.now())})
		cancel()
		if serr != nil {
			code := Code(serr)
			next := s.now().Add(Backoff(b.Attempts + 1))
			res.Failed, res.ErrCode = true, code
			// Recorded even when ctx ended (a shutdown mid-send is still an attempt).
			if err := s.Repo.MarkUnsignedBatchFailed(context.WithoutCancel(ctx), b.ID, code, next); err != nil {
				return res, err
			}
			return res, nil
		}
		if err := s.Repo.MarkUnsignedBatchSent(ctx, b.ID, s.now()); err != nil {
			return res, err
		}
		res.Batches++
		res.Sent += len(b.Sales)
	}
	return res, nil
}

// Loop runs the background tick until ctx ends. The caller starts it in its own
// goroutine; a sale never waits on it.
func (s *Sender) Loop(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, _ = s.Run(ctx, false)
		}
	}
}
