package selfupdate

import "sync"

// Live progress of the one apply that can run at a time (ut-docs#7799).
// The apply writes it for every caller (manual, nightly, fleet follow); the
// status endpoint reads it. The record is reset only by progressBegin, so a
// failure stays readable until the next apply or process exit.

// Phase is the step an apply is in.
type Phase string

const (
	PhaseIdle        Phase = "idle"
	PhaseChecking    Phase = "checking"
	PhaseDownloading Phase = "downloading"
	PhaseVerifying   Phase = "verifying"
	PhaseInstalling  Phase = "installing"
	PhaseRestarting  Phase = "restarting"
	PhaseFailed      Phase = "failed"
)

// Progress is a copy of the record. BytesTotal 0 means unknown.
type Progress struct {
	Step                  Phase
	BytesDone, BytesTotal int64
	Attempt               int
	Retrying              bool
	Err                   error
}

var prog struct {
	mu     sync.Mutex
	active bool
	p      Progress
}

// progressHook is a test seam, nil in production: called with a copy after
// each change, outside the mutex.
var progressHook func(Progress)

// CurrentProgress returns a copy of the record; Step is PhaseIdle before any apply.
func CurrentProgress() Progress {
	prog.mu.Lock()
	p := prog.p
	prog.mu.Unlock()
	if p.Step == "" {
		p.Step = PhaseIdle
	}
	return p
}

// progressUpdate applies f while an apply is active and reports the change.
func progressUpdate(f func(p *Progress)) {
	prog.mu.Lock()
	if !prog.active {
		prog.mu.Unlock()
		return
	}
	f(&prog.p)
	p, hook := prog.p, progressHook
	prog.mu.Unlock()
	if hook != nil {
		hook(p)
	}
}

// progressBegin starts a fresh record for an apply that holds applyMu.
func progressBegin() {
	prog.mu.Lock()
	prog.active = true
	prog.p = Progress{Step: PhaseChecking}
	p, hook := prog.p, progressHook
	prog.mu.Unlock()
	if hook != nil {
		hook(p)
	}
}

func progressStep(s Phase) {
	progressUpdate(func(p *Progress) { p.Step, p.Attempt, p.Retrying = s, 0, false })
}

func progressAttempt(n int, retrying bool) {
	progressUpdate(func(p *Progress) { p.Attempt, p.Retrying = n, retrying })
}

// progressBytes sets the amount received; total < 0 keeps the current total.
func progressBytes(done, total int64) {
	progressUpdate(func(p *Progress) {
		p.BytesDone = done
		if total >= 0 {
			p.BytesTotal = total
		}
	})
}

// progressEnd closes the apply: nil leaves "restarting" (every path returns
// nil only after scheduling the restart or hand-off), an error "failed".
func progressEnd(err error) {
	progressUpdate(func(p *Progress) {
		p.Attempt, p.Retrying = 0, false
		if err == nil {
			p.Step = PhaseRestarting
		} else {
			p.Step, p.Err = PhaseFailed, err
		}
	})
	prog.mu.Lock()
	prog.active = false
	prog.mu.Unlock()
}
