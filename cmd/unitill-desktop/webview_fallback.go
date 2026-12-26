//go:build desktop && !darwin

package main

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/universaltill/universal-till/internal/logging"

	webview "github.com/webview/webview_go"
)

// setupPersistentCookies configures whatever this build's WebView engine
// needs so cookies survive a shell restart (ut-docs#1233) — a no-op by
// default, overridden by webkit_linux.go's init() on Linux, the only
// platform whose engine (webview_go's GTK/WebKit2 backend) defaults to an
// in-memory-only cookie jar. Windows's WebView2 already persists cookies
// to its user data folder, which webview2_windows.go's init() pins to this
// install's data directory (ut-docs#2761); macOS's WKWebView
// (webkit_darwin.go) persists out of the box and stays this no-op.
var setupPersistentCookies = func() error { return nil }

// installWebKitRecovery hooks the shell's own recovery onto the native
// view's crash/load-failure signals (ut-docs#2991) and returns the stop
// func that must run on the UI thread before w.Destroy(). A no-op by
// default; webkit_recovery_linux.go's init() overrides it — the reported
// dead end (WebKit's built-in "internal error" page) is WebKitGTK's. On
// Linux the same install also routes external links to the default
// browser (ut-docs#372; webkit_darwin.go does that on macOS): it shares
// the view lookup and the signal lifetime, so it shares this seam.
var installWebKitRecovery = func(webview.WebView, string) (stop func()) { return func() {} }

// startSelfReexecWatch re-execs the shell once its own binary on disk was
// replaced (ut-docs#2991: an apt upgrade leaves the old shell running the
// deleted image) until ctx ends; childPid > 0 is the spawned till server to
// stop first; failed is told why when that server was stopped but no new
// shell could be started. A no-op by default; exe_reexec_linux.go's init()
// overrides it.
var startSelfReexecWatch = func(ctx context.Context, childPid int, failed func(reason string)) {}

// newWebView creates the native window — webview.New, a seam so a test can
// inject a creation failure (ut-docs#2761). webview.New returns nil when the
// system WebView cannot be created.
var newWebView = func(debug bool) webview.WebView { return webview.New(debug) }

// webViewRuntimeVersion reports the installed system WebView version for
// the failure log line, "" when unknown — overridden on Windows
// (webview2_windows.go) to read the WebView2 runtime's version.
var webViewRuntimeVersion = func() string { return "" }

// showWindow opens the webview_go window (Windows: Edge WebView2, Linux: GTK
// WebKit) and blocks until it closes. Run() returns on close, so main's
// deferred Kill stops the server. childPid (> 0 in spawn mode) only
// matters to the Linux self re-exec watch, which must stop that server
// before exec'ing (ut-docs#2991).
//
// When the system WebView is unavailable (a Windows box without the WebView2
// runtime, or one whose WebView2 fails to start — ut-docs#2761; see
// browserFallback), webview.New returns nil — fall back to the default
// browser and keep serving until the server itself exits, which is exactly
// the pre-shell behaviour. ctl is still very much non-nil here (main starts
// the control listener before it even knows whether webview.New will
// succeed, and already handed its address to the child) — ops are wired as
// explicit no-ops in this branch too, same as webkit_darwin.go's own
// reasoning, so a live toggle degrades to today's actual pre-#882 behavior
// (persist-only, silent 204) instead of a 503/500 regression (ut-docs#882
// review M1). ctl is nil only if this process's own control listener
// failed to bind (newControlServer's error case in desktop.go) — no live
// channel to wire either way.
func showWindow(url, title string, childPid int, ctl *controlServer, win *shellWindow) {
	// Must run BEFORE the window exists: ut-docs#1093 is a defect in the
	// compositing surface WebKit creates at window construction, so once
	// webview.New has returned it is already too late.
	waitForSafeStartup()
	if err := setupPersistentCookies(); err != nil {
		fmt.Fprintln(logging.Stderr(), "unitill: persistent cookie storage setup failed, language/login choices won't survive a restart:", err)
	}
	w := newWebView(false)
	if w == nil {
		// ut-docs#2761: before the vendored webview_go was fixed, this branch
		// was unreachable — New never returned nil, and a WebView2 that
		// failed to start left a window with no browser inside, so the
		// first Navigate crashed (0xc0000005) with nothing in any log.
		browserFallback(url, ctl, webViewInitFailureReason(webview.LastInitError(), webViewRuntimeVersion()), fallbackOpen, fallbackWait)
		return
	}
	defer w.Destroy()

	// WebKit crash/load-failure recovery (ut-docs#2991), installed before
	// the first Navigate so even that load is covered. Its stop is deferred
	// AFTER w.Destroy() above, so LIFO runs it first: the reload scheduler
	// is closed (no timer can Dispatch any more) and the signals are
	// disconnected before the view is freed — same ordering reasoning as
	// ctl.Close below (ut-docs#882 review m1). The same install connects
	// the external-link decide-policy handler (ut-docs#372), so the first
	// Navigate is already routed and stopRecovery disconnects it before
	// Destroy too — no decide-policy can reach Go, or Dispatch a load onto
	// the view, once the view is being freed.
	stopRecovery := sync.OnceFunc(installWebKitRecovery(w, url)) // also run by the stopped page below
	defer stopRecovery()

	// The server's end reaches the window through win (ut-docs#8871). The
	// stopped page first leaves kiosk mode: it asks to close the window, and
	// a kiosk window has no close button. It also ends the recovery, which
	// would load the dead address over it. Detached before w.Destroy (LIFO).
	win.attach(
		func() { w.Dispatch(w.Terminate) }, // Windows ends only the calling thread's loop
		func(html string) {
			w.Dispatch(func() {
				stopRecovery()
				applyWindowMode(w, "normal")
				w.SetHtml(html)
			})
		})
	defer win.detach()

	// Self re-exec once an apt upgrade replaced this binary (ut-docs#2991),
	// only while a window exists — the browser-fallback branch above has
	// no window to go stale. Cancelled when showWindow returns, so a
	// closing shell never re-execs on its way out.
	reexecCtx, cancelReexec := context.WithCancel(context.Background())
	defer cancelReexec()
	startSelfReexecWatch(reexecCtx, childPid, win.showStopped)

	// Live, no-relaunch channel (ut-docs#882), wired as early as possible —
	// right after the window exists, before the (network-bound)
	// fetchShellPrefs/reconcileAutostart calls below — so the window where
	// a live toggle would still see ops==nil (503) stays as small as
	// physically possible (review M1's narrower point). ctl.Close() is
	// deferred here too, registered AFTER defer w.Destroy() above so LIFO
	// runs it FIRST when showWindow returns: the control listener stops
	// accepting and drains any in-flight request before the window it
	// dispatches onto is destroyed, closing the use-after-free window
	// review m1 found (Dispatch onto a freed *C.struct_webview after
	// w.Destroy(), if a request landed in the narrow gap between Destroy()
	// and main's own, later-running Close()).
	//
	// exit-to-os is "apply mode normal" — un-fullscreen and re-decorate,
	// returning control to the OS desktop — and apply-mode forwards
	// whatever mode a live Settings toggle sent. Both dispatch onto
	// webview_go's own UI thread (required: this control listener's
	// handler runs on its own goroutine, not the thread GTK/WebView2 calls
	// must happen on) and report success immediately — Dispatch is
	// fire-and-forget with no completion signal, the same
	// best-effort-and-log convention #611's own review accepted for
	// OS-level apply failures (settings_page.go's own comment on the
	// window-mode handler spells out that tradeoff for this specific
	// path). On macOS applyWindowMode is still ut-docs#609's no-op stub,
	// so this wiring is inert there until #609 lands.
	if ctl != nil {
		defer ctl.Close()
		ctl.SetOps(desktopWindowOps(w, ctl))
	}

	w.SetTitle(title)
	w.SetSize(1280, 860, webview.HintNone)
	// Both applied once at launch, from whatever's persisted right now
	// (ut-docs#611) — "applies live or on next launch" is explicitly
	// acceptable per #549. A fetch failure degrades to defaultShellPrefs
	// (see fetchShellPrefs) rather than blocking the window from opening.
	//
	// Autostart is reconciled here — in this process, not unitill-pos's —
	// because this is the process that actually knows its own executable
	// path and, critically on a .deb install, is the one running as the
	// interactive desktop user (see reconcileAutostart's doc comment;
	// ut-docs#611 review, M2/M3).
	prefs := fetchShellPrefs(url)
	applyWindowMode(w, prefs.WindowMode)
	if ctl != nil {
		// ut-docs#1331: this initial apply never goes through
		// handleApplyMode, so without this call GET /diagnostics'
		// current_window_mode reads "" until the first live toggle.
		ctl.SetAppliedMode(prefs.WindowMode)
	}
	if err := reconcileAutostart(prefs.LaunchOnStartup); err != nil {
		fmt.Fprintln(logging.Stderr(), "reconcile autostart entry:", err)
	}

	// Polled window-control channel (ADR-0064, ut-docs#1039): long-poll the
	// server's live window mode and apply every change — including the
	// exit-to-os path, which is just "the live mode became normal". All
	// traffic is shell → server, so this works identically in attach mode
	// (.deb: the server is a systemd service this process never spawned —
	// the topology where ut-docs#882's env handoff could not exist) and in
	// spawn mode; showWindow is shared by both branches of main, which is
	// what makes that automatic. Gated on shellAppliesWindowMode (a real
	// apply: GTK on Linux, Win32 on Windows since ut-docs#610 — a platform
	// without one must not claim control=live and be served a kiosk mode it
	// can't leave).
	//
	// The deferred cancel-and-JOIN is registered after defer w.Destroy()
	// and defer ctl.Close() above, so LIFO runs it FIRST when showWindow
	// returns: the watcher goroutine is fully stopped — cancel aborts its
	// in-flight poll, and the join waits for the loop to exit — before the
	// window it Dispatches onto is destroyed. Same use-after-free reasoning
	// as ctl.Close's ordering (ut-docs#882 review m1).
	if shellAppliesWindowMode {
		pollCtx, cancelPoll := context.WithCancel(context.Background())
		pollDone := make(chan struct{})
		defer func() {
			cancelPoll()
			<-pollDone
		}()
		go func() {
			defer logging.RecoverAndLog("desktop.watchShellMode")
			defer close(pollDone) // runs while a panic unwinds too, so the join above never hangs
			// done() fires INSIDE the dispatched closure, after
			// applyWindowMode returned on the UI thread — so applied=
			// acknowledges a window that really changed, not a closure
			// merely queued onto a possibly-wedged GTK loop (review of
			// ut-docs#1039, finding 4). Dispatch executes closures in
			// order, so acks cannot arrive out of order either.
			watchShellMode(pollCtx, newShellPollClient(), url, prefs.WindowMode, prefs.Rev, func(mode string, done func()) {
				w.Dispatch(func() {
					applyWindowMode(w, mode)
					if ctl != nil {
						// ut-docs#1331: same reasoning as the initial-apply
						// call above — this live path never goes through
						// handleApplyMode either.
						ctl.SetAppliedMode(mode)
					}
					done()
				})
			})
		}()
	}

	w.Navigate(url)
	w.Run()
}

// setChildPid and markChildReaped are the macOS close-handler PID hooks
// (webkit_darwin.go); no-ops here — other platforms stop the server through
// main's deferred Kill.
func setChildPid(int) {}

func markChildReaped() {}

// showStartupFailure shows the static startup-failure page (ut-docs#5021)
// in a native window the size of the till's and blocks until it closes. No
// till machinery: no prefs fetch, no polling, no live control ops (ctl, when
// present, gets no-op ops like the other fallback paths and is closed here).
// When the system WebView cannot be created (no WebView2 runtime) the reason
// is logged and the page is opened in the default browser as a temp file
// instead (ut-docs#5051): not the server's URL — the server is dead, so that
// would only recreate the blank page this exists to replace.
func showStartupFailure(title, html string, ctl *controlServer) {
	if ctl != nil {
		defer ctl.Close()
		ctl.SetOps(&windowOps{
			ExitToOS:  func() error { return nil },
			ApplyMode: func(string) error { return nil },
		})
	}
	waitForSafeStartup() // same reason as showWindow: before the window exists
	w := newWebView(false)
	if w == nil {
		logging.L().Errorf("cannot show the startup-failure window, opening the page in the default browser instead: %s",
			webViewInitFailureReason(webview.LastInitError(), webViewRuntimeVersion()))
		if err := startupFailureInBrowser(os.TempDir(), html, fallbackOpen, startupFailureLinger); err != nil {
			logging.L().Errorf("cannot show the startup-failure page in the browser: %v", err)
		}
		return
	}
	defer w.Destroy()
	w.SetTitle(title)
	w.SetSize(1280, 860, webview.HintNone)
	w.SetHtml(html)
	w.Run()
}

// desktopWindowOps builds the windowOps this file wires into ctl once a
// real native window exists. Extracted from showWindow (ut-docs#1382) so
// it's callable against a real webview under a test display, independent
// of showWindow's own startup machinery (waitForSafeStartup,
// fetchShellPrefs, reconcileAutostart, …) — no behaviour change.
//
// exit-to-os now records "normal" via SetAppliedMode after applying it,
// same as the already-covered watchShellMode/initial-apply call sites
// above (ut-docs#1331): this specific path — exit-to-os via the
// disconnected/fallback HTTP channel — never went through
// handleApplyMode, so GET /diagnostics' current_window_mode stayed stale
// at whatever it was before the exit until this fix (ut-docs#1382). apply-
// mode itself still needs no such call here — handleApplyMode
// (control.go) already records the mode after ops.ApplyMode returns nil.
func desktopWindowOps(w webview.WebView, ctl *controlServer) *windowOps {
	return &windowOps{
		ExitToOS: func() error {
			w.Dispatch(func() {
				applyWindowMode(w, "normal")
				ctl.SetAppliedMode("normal")
			})
			return nil
		},
		ApplyMode: func(mode string) error {
			w.Dispatch(func() { applyWindowMode(w, mode) })
			return nil
		},
	}
}
