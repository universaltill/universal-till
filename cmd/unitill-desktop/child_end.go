package main

import (
	"sync"
	"sync/atomic"

	"github.com/universaltill/universal-till/internal/logging"
)

// What the shell does when the till server it started ends while the window is
// open (ut-docs#8871). It used to do nothing: Close app on the Power panel
// stopped the server and left a dead window, which the next launch only
// brought to the front.
//
// Free of the `desktop` build tag, like child_wait.go, so `go test ./...`
// covers it.

// serverStopExpected is set by the shell before it stops the server on its
// own account and carries on (the Linux self re-exec, exe_reexec_linux.go).
var serverStopExpected atomic.Bool

// shellWindow reaches the native window from another goroutine. The server
// can end before the window exists (the request waits for attach) and after it
// was destroyed (the request is dropped: a freed view must never be touched).
type shellWindow struct {
	mu        sync.Mutex
	closeFn   func()
	showFn    func(html string)
	pending   func()
	destroyed bool
}

// attach wires the window. Both funcs only queue work for the UI thread.
func (w *shellWindow) attach(closeFn func(), showFn func(html string)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closeFn, w.showFn = closeFn, showFn
	if w.pending != nil {
		w.pending()
		w.pending = nil
	}
}

// detach must run before the window is destroyed.
func (w *shellWindow) detach() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.destroyed, w.pending = true, nil
}

func (w *shellWindow) closeWindow() { w.do(func() { w.closeFn() }) }

func (w *shellWindow) showPage(html string) { w.do(func() { w.showFn(html) }) }

func (w *shellWindow) do(f func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.destroyed:
	case w.closeFn == nil:
		w.pending = f
	default:
		f()
	}
}

// watchChildEnd waits for the server's end. Exit code 0 is a requested stop
// (Close app, a termination signal): the window closes and the shell ends. Any
// other end is a crash: the window stays and says so. A restart or an update
// keeps the server's process on macOS and Linux, so it never gets here; the
// installed Mac and Windows apps are stopped by their updater, shell included.
func watchChildEnd(exited <-chan error, expected func() bool, win *shellWindow, page func(reason string) string) {
	err := <-exited
	switch {
	case expected():
	case err == nil:
		logging.L().Infof("the till server was closed; closing the window")
		win.closeWindow()
	default:
		logging.L().Errorf("the till server stopped unexpectedly (%v); see till.log in the data folder", err)
		win.showPage(page(err.Error()))
	}
}
