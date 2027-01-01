package pages

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/androidupdate/installgate"
	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/selfupdate"
)

// "Stop, update later" in the update popup: ends an update while nothing is
// installed yet, so a slow download never keeps a shop from selling.

var errUpdateStopped = errors.New("stopped at the till: update later")

// updateStopWait is how long a stop waits for the download to let go, so the
// next press does not meet "an update is already running".
const updateStopWait = 5 * time.Second

// updateStopper knows the one update that runs and whether it may still be
// stopped. The install asks its idle rule before it changes a file; from the
// first yes on, held is set and nothing can stop it any more. Both sides decide
// under the same lock, so it is either stopped or installed, never half.
type updateStopper struct {
	sync.Mutex
	stop    context.CancelCauseFunc // nil: nothing to stop
	done    chan struct{}           // closed when that update ended
	held    bool                    // the install began
	stopped bool                    // the last update ended by a stop
}

var updateStop updateStopper

// stoppable is one update that "Stop, update later" can end. Install with its
// ctx and idle; call begin when it really starts and end when it returned.
type stoppable struct {
	s      *updateStopper
	ctx    context.Context
	cancel context.CancelCauseFunc
	idle   func() bool
	done   chan struct{}
	mine   bool // the install began (under s's lock)
}

func (s *updateStopper) guard(ctx context.Context, idle func() bool) *stoppable {
	u := &stoppable{s: s, done: make(chan struct{})}
	u.ctx, u.cancel = context.WithCancelCause(ctx)
	u.idle = func() bool {
		s.Lock()
		defer s.Unlock()
		if u.mine { // asked again, before the restart
			return idle == nil || idle()
		}
		if u.ctx.Err() != nil || (idle != nil && !idle()) {
			return false
		}
		u.mine = true
		if s.done == u.done {
			s.held = true
		}
		return true
	}
	return u
}

// begin makes u the update that Stop ends. Not before it is sure to run: a
// start refused as "already running" must leave the running one its Stop.
func (u *stoppable) begin() {
	u.s.Lock()
	defer u.s.Unlock()
	u.s.stop, u.s.done, u.s.held, u.s.stopped = u.cancel, u.done, u.mine, false
}

// beginIfFree is begin for an install that finds out itself whether another
// one runs.
func (u *stoppable) beginIfFree() {
	u.s.Lock()
	free := u.s.stop == nil
	u.s.Unlock()
	if free {
		u.begin()
	}
}

// end leaves ctx alone: what was installed asks its idle rule again before the
// restart. It ends with the app's own context.
func (u *stoppable) end() {
	u.s.Lock()
	defer u.s.Unlock()
	if u.s.done == u.done && u.s.stop != nil {
		u.s.stop = nil
		close(u.done)
	}
}

func (u *stoppable) wasStopped() bool { return errors.Is(context.Cause(u.ctx), errUpdateStopped) }

// otherBegins: an install nobody can stop here (the night's) begins. From now on
// the status tells how that one goes, not that an earlier one was stopped. Not
// for a background download or a look for a new version: they write no progress,
// so the status would tell the stopped try as a failure.
func (s *updateStopper) otherBegins() {
	s.Lock()
	defer s.Unlock()
	if s.stop == nil {
		s.stopped = false
	}
}

func (s *updateStopper) canStop() bool {
	s.Lock()
	defer s.Unlock()
	return s.stop != nil && !s.held && !s.stopped
}

func (s *updateStopper) wasStopped() bool {
	s.Lock()
	defer s.Unlock()
	return s.stopped
}

// stopNow ends the update. false: there is none, or it installs already.
func (s *updateStopper) stopNow() bool {
	s.Lock()
	if s.stop == nil || s.held {
		s.Unlock()
		return false
	}
	s.stopped = true
	done := s.done
	s.stop(errUpdateStopped)
	s.Unlock()
	select {
	case <-done:
	case <-time.After(updateStopWait):
	}
	return true
}

// updateDownloading: nothing but the download has happened so far.
func updateDownloading(p selfupdate.Phase) bool {
	return p == selfupdate.PhaseChecking || p == selfupdate.PhaseDownloading
}

// androidHold: an Android download that was stopped. The shell has no way to end
// a download, and Android 12 and later may install without asking. So the file
// may finish, but the shell's last question is answered no until somebody
// presses "Update now" again. The night update has its own rule.
type androidHold struct {
	sync.Mutex
	on bool
}

func (h *androidHold) set(on bool) { h.Lock(); h.on = on; h.Unlock() }
func (h *androidHold) get() bool   { h.Lock(); defer h.Unlock(); return h.on }

var androidUpdateHold androidHold

// androidShellGate is androidInstallGate for an install somebody pressed for.
// Claim sets "going down" and then looks at the hold; a stop sets the hold and
// then looks at "going down": one of them always sees the other.
func androidShellGate(d *common.Deps) *installgate.Gate {
	g := androidInstallGate(d)
	claim, release := g.Claim, g.Release
	g.Claim = func() bool {
		if androidUpdateHold.get() || !claim() {
			return false
		}
		if androidUpdateHold.get() {
			endTillRestart()
			return false
		}
		noteAndroidUpdate(d, true)
		return true
	}
	g.Release = func() {
		noteAndroidUpdate(d, false)
		release()
	}
	return g
}

// stopUpdateHere ends whatever update runs on this till. false: too late.
func stopUpdateHere() bool {
	if selfupdate.InstallBridgeAvailable(autoUpdateGOOS) {
		androidUpdateHold.set(true)
		if tillRestarting() {
			androidUpdateHold.set(false)
			return false
		}
		return true
	}
	if !updateStop.stopNow() {
		return false
	}
	powerUpdateStop(errUpdateStopped)
	return true
}

func respondUpdateStop(w http.ResponseWriter, r *http.Request) {
	if !stopUpdateHere() {
		respondUpdateApplyError(w, r, http.StatusConflict, "settings.update.error.busy", "update_stop", nil)
		return
	}
	httpx.ResolveLocale(w, r)
	writeTillRestartJSON(w, http.StatusOK, map[string]any{"stopped": true}, nil)
}

// updateBoxPerson: a signed-in person, not a customer's kiosk or a board. The
// popup is for them; what they may start is the start route's own rule.
func updateBoxPerson(r *http.Request) bool {
	user, ok := auth.FromContext(r.Context())
	if !ok {
		return auth.Disabled(os.Getenv("UT_AUTH"))
	}
	return user.ID != "" && user.Role != "kiosk" && user.Role != "board"
}

func registerUpdateStop(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/update/stop", func(w http.ResponseWriter, r *http.Request) {
		if refuseInAppUpdate(w, r) {
			return
		}
		if !updateBoxPerson(r) {
			http.Error(w, "sign in first", http.StatusForbidden)
			return
		}
		respondUpdateStop(w, r)
	})
}

// setupUpdateStopHandler is POST /api/setup/update-stop: the same during first
// setup. resume=1 is the wizard's next press on Android, which has no start
// route there.
func setupUpdateStopHandler(svc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if refuseInAppUpdate(w, r) {
			return
		}
		if firstBoot, err := svc.NeedsFirstBoot(r.Context()); err != nil || !firstBoot {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if r.FormValue("resume") == "1" {
			androidUpdateHold.set(false)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		respondUpdateStop(w, r)
	}
}

// replicaAheadOf reports whether taking version would put this additional till
// ahead of its main till (ADR-0114 section 5). A main or single till: never.
func replicaAheadOf(ctx context.Context, d *common.Deps, version string) bool {
	if d == nil || d.Settings == nil {
		return false
	}
	if v, _, _ := d.Settings.Get(ctx, "sync.primary_url"); v == "" {
		return false
	}
	return normVersion(followTarget(ctx, d)) != normVersion(version)
}
