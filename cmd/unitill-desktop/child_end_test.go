package main

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/web/locales"
)

// recWindow records what reached the native window.
type recWindow struct{ did []string }

func (r *recWindow) attachTo(w *shellWindow) {
	w.attach(func() { r.did = append(r.did, "close") }, func(html string) { r.did = append(r.did, "page "+html) })
}

func endWith(err error, expected bool) []string {
	win, rec := &shellWindow{}, &recWindow{}
	rec.attachTo(win)
	exited := make(chan error, 1)
	exited <- err
	watchChildEnd(exited, func() bool { return expected }, win, func(reason string) string { return "stopped: " + reason })
	return rec.did
}

// ut-docs#8871: Close app ends the server with exit code 0; the window used
// to stay open on a dead page.
func TestWatchChildEnd_RequestedCloseClosesTheWindow(t *testing.T) {
	if got := endWith(nil, false); !slices.Equal(got, []string{"close"}) {
		t.Fatalf("window did %q, want close", got)
	}
}

// A crash must not make the till vanish without a word.
func TestWatchChildEnd_CrashSaysSoAndKeepsTheWindow(t *testing.T) {
	if got := endWith(errors.New("signal: killed"), false); !slices.Equal(got, []string{"page stopped: signal: killed"}) {
		t.Fatalf("window did %q, want the stopped page with the reason", got)
	}
}

// The Linux shell stops the server itself before it replaces its own image
// after a package upgrade: that must neither close the window nor show a page.
func TestWatchChildEnd_ExpectedStopLeavesTheWindow(t *testing.T) {
	for _, err := range []error{nil, errors.New("wait: no child processes")} {
		if got := endWith(err, true); len(got) != 0 {
			t.Fatalf("err %v: window did %q, want nothing", err, got)
		}
	}
}

// The server can end before the window exists, and after it is gone.
func TestShellWindow_BeforeAndAfterTheWindow(t *testing.T) {
	win, rec := &shellWindow{}, &recWindow{}
	win.closeWindow()
	rec.attachTo(win)
	if !slices.Equal(rec.did, []string{"close"}) {
		t.Fatalf("early close: window did %q", rec.did)
	}

	win, rec = &shellWindow{}, &recWindow{}
	win.showPage("p")
	rec.attachTo(win)
	if !slices.Equal(rec.did, []string{"page p"}) {
		t.Fatalf("early page: window did %q", rec.did)
	}

	win, rec = &shellWindow{}, &recWindow{}
	rec.attachTo(win)
	win.detach()
	win.closeWindow()
	win.showPage("p")
	if len(rec.did) != 0 {
		t.Fatalf("a destroyed window was touched: %q", rec.did)
	}
}

func TestTillStoppedPage(t *testing.T) {
	page := tillStoppedPage(loadShellTranslator(locales.FS, "en"), "en", "/data/logs", "signal: <killed>")
	for _, want := range []string{"Universal Till has stopped", "Close this window and open Universal Till again.", "/data/logs", "signal: &lt;killed&gt;"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "could not start") || strings.Contains(page, "desktop.stopped") {
		t.Errorf("wrong or missing text:\n%s", page)
	}
}
