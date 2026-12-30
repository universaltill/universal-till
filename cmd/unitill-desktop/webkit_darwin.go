//go:build desktop && darwin

package main

/*
#cgo CFLAGS: -x objective-c -Wno-deprecated-declarations
#cgo LDFLAGS: -framework Cocoa -framework WebKit
#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#include <signal.h>
#include <stdlib.h>
#include <string.h>

// gChildPid is the spawned till server, SIGTERMed when the window closes.
// Set from Go at spawn time (UTSetChildPid) and zeroed (UTClearChildPid) as
// soon as the shell has reaped the child, so a reaped PID is never signalled.
// The close handler runs on the main thread while the reaper is a Go thread,
// hence the atomic accesses.
//
// Remaining tiny race: between wait4 returning inside cmd.Wait() and
// UTClearChildPid running, the kernel could in theory recycle the PID and
// the window could be closed in exactly that gap. The window is microseconds
// wide and PIDs are not reused immediately, which is why reaping on macOS is
// accepted.
static volatile pid_t gChildPid = 0;

void UTSetChildPid(int pid) { __atomic_store_n(&gChildPid, (pid_t)pid, __ATOMIC_SEQ_CST); }
void UTClearChildPid(void) { __atomic_store_n(&gChildPid, (pid_t)0, __ATOMIC_SEQ_CST); }

// UTPreferredLanguage returns the user's first preferred language tag
// ("tr-TR"), "" when unknown. A Finder-launched app has no LANG, so this is
// the only language hint the startup-failure page has. Caller frees.
char *UTPreferredLanguage(void) {
    @autoreleasepool {
        NSString *l = [[NSLocale preferredLanguages] firstObject];
        return strdup(l ? [l UTF8String] : "");
    }
}

// UTDelegate wires the WebView capabilities a real browser has but the bare
// webview lacks: file pickers, camera permission, popups and JS dialogs; plus
// stopping the POS server when the window closes.
@interface UTDelegate : NSObject <WKUIDelegate, WKNavigationDelegate, NSWindowDelegate, WKDownloadDelegate>
@end

@implementation UTDelegate

- (void)windowWillClose:(NSNotification *)n {
    pid_t pid = __atomic_load_n(&gChildPid, __ATOMIC_SEQ_CST);
    if (pid > 0) kill(pid, SIGTERM); // stop the POS server (0 once reaped)
    [NSApp terminate:nil];
}

// <input type="file"> — open a native file picker (import CSV, logo upload, …).
- (void)webView:(WKWebView *)webView
        runOpenPanelWithParameters:(WKOpenPanelParameters *)parameters
        initiatedByFrame:(WKFrameInfo *)frame
        completionHandler:(void (^)(NSArray<NSURL *> *URLs))completionHandler {
    NSOpenPanel *panel = [NSOpenPanel openPanel];
    panel.canChooseFiles = YES;
    panel.canChooseDirectories = NO;
    panel.allowsMultipleSelection = parameters.allowsMultipleSelection;
    [panel beginWithCompletionHandler:^(NSModalResponse r){
        completionHandler(r == NSModalResponseOK ? panel.URLs : nil);
    }];
}

// getUserMedia camera/mic permission — grant it (the AI plugin scans with the
// camera). Only sent on macOS 12+.
- (void)webView:(WKWebView *)webView
        requestMediaCapturePermissionForOrigin:(WKSecurityOrigin *)origin
        initiatedByFrame:(WKFrameInfo *)frame
        type:(WKMediaCaptureType)type
        decisionHandler:(void (^)(WKPermissionDecision))decisionHandler {
    decisionHandler(WKPermissionDecisionGrant);
}

// isExternalURL: anything not served by the local till. The POS webview must
// never navigate off the till — external pages (marketplace claim/login,
// docs, vendor sites) open in the user's default browser instead, so the
// register is never stranded on a page with no way back.
static BOOL isExternalURL(NSURL *url) {
    NSString *scheme = url.scheme.lowercaseString;
    if (![scheme isEqualToString:@"http"] && ![scheme isEqualToString:@"https"]) {
        return NO; // about:blank etc. — not ours to reroute
    }
    NSString *host = url.host.lowercaseString;
    return !([host isEqualToString:@"localhost"] || [host isEqualToString:@"127.0.0.1"] ||
             [host isEqualToString:@"::1"] || [host isEqualToString:@"[::1]"]);
}

// window.open / target=_blank — external targets go to the default browser;
// till-local ones load in the same view instead of doing nothing.
- (WKWebView *)webView:(WKWebView *)webView
        createWebViewWithConfiguration:(WKWebViewConfiguration *)configuration
        forNavigationAction:(WKNavigationAction *)navigationAction
        windowFeatures:(WKWindowFeatures *)windowFeatures {
    if (navigationAction.targetFrame == nil) {
        NSURL *url = navigationAction.request.URL;
        if (isExternalURL(url)) {
            [[NSWorkspace sharedWorkspace] openURL:url];
        } else {
            [webView loadRequest:navigationAction.request];
        }
    }
    return nil;
}

// Plain-link navigations: same rule. Any main-frame navigation that would
// leave the till opens in the default browser and the webview stays put.
- (void)webView:(WKWebView *)webView
        decidePolicyForNavigationAction:(WKNavigationAction *)navigationAction
        decisionHandler:(void (^)(WKNavigationActionPolicy))decisionHandler {
    NSURL *url = navigationAction.request.URL;
    if (navigationAction.targetFrame != nil && navigationAction.targetFrame.isMainFrame &&
        isExternalURL(url)) {
        [[NSWorkspace sharedWorkspace] openURL:url];
        decisionHandler(WKNavigationActionPolicyCancel);
        return;
    }
    if (@available(macOS 11.3, *)) {
        if (navigationAction.shouldPerformDownload) {
            decisionHandler(WKNavigationActionPolicyDownload);
            return;
        }
    }
    decisionHandler(WKNavigationActionPolicyAllow);
}

// Responses the view can't display (attachments, unknown MIME types) become
// DOWNLOADS saved to ~/Downloads — CSV exports, backups, any <a download>.
- (void)webView:(WKWebView *)webView
        decidePolicyForNavigationResponse:(WKNavigationResponse *)navigationResponse
        decisionHandler:(void (^)(WKNavigationResponsePolicy))decisionHandler {
    if (@available(macOS 11.3, *)) {
        BOOL attachment = NO;
        if ([navigationResponse.response isKindOfClass:[NSHTTPURLResponse class]]) {
            NSString *cd = [((NSHTTPURLResponse *)navigationResponse.response).allHeaderFields[@"Content-Disposition"] lowercaseString];
            attachment = cd != nil && [cd containsString:@"attachment"];
        }
        if (attachment || !navigationResponse.canShowMIMEType) {
            decisionHandler(WKNavigationResponsePolicyDownload);
            return;
        }
    }
    decisionHandler(WKNavigationResponsePolicyAllow);
}

- (void)webView:(WKWebView *)webView
        navigationAction:(WKNavigationAction *)navigationAction
        didBecomeDownload:(WKDownload *)download API_AVAILABLE(macos(11.3)) {
    download.delegate = self;
}

- (void)webView:(WKWebView *)webView
        navigationResponse:(WKNavigationResponse *)navigationResponse
        didBecomeDownload:(WKDownload *)download API_AVAILABLE(macos(11.3)) {
    download.delegate = self;
}

// Save into ~/Downloads, deduping "name (2).ext" style like a browser.
- (void)download:(WKDownload *)download
        decideDestinationUsingResponse:(NSURLResponse *)response
        suggestedFilename:(NSString *)suggestedFilename
        completionHandler:(void (^)(NSURL *destination))completionHandler API_AVAILABLE(macos(11.3)) {
    NSURL *dir = [[[NSFileManager defaultManager] URLsForDirectory:NSDownloadsDirectory
                                                         inDomains:NSUserDomainMask] firstObject];
    NSString *name = suggestedFilename.length ? suggestedFilename : @"download";
    NSURL *dest = [dir URLByAppendingPathComponent:name];
    NSString *base = [name stringByDeletingPathExtension];
    NSString *ext = [name pathExtension];
    int i = 2;
    while ([[NSFileManager defaultManager] fileExistsAtPath:dest.path] && i < 1000) {
        NSString *candidate = ext.length
            ? [NSString stringWithFormat:@"%@ (%d).%@", base, i, ext]
            : [NSString stringWithFormat:@"%@ (%d)", base, i];
        dest = [dir URLByAppendingPathComponent:candidate];
        i++;
    }
    completionHandler(dest);
}

- (void)downloadDidFinish:(WKDownload *)download API_AVAILABLE(macos(11.3)) {
    NSLog(@"unitill: download finished");
}

- (void)download:(WKDownload *)download
        didFailWithError:(NSError *)error
        resumeData:(NSData *)resumeData API_AVAILABLE(macos(11.3)) {
    NSLog(@"unitill: download failed: %@", error.localizedDescription);
}

// JS alert()/confirm() — native panels (so e.g. the update confirm works).
- (void)webView:(WKWebView *)webView
        runJavaScriptAlertPanelWithMessage:(NSString *)message
        initiatedByFrame:(WKFrameInfo *)frame
        completionHandler:(void (^)(void))completionHandler {
    NSAlert *a = [[NSAlert alloc] init];
    a.messageText = message ?: @"";
    [a runModal];
    completionHandler();
}
- (void)webView:(WKWebView *)webView
        runJavaScriptConfirmPanelWithMessage:(NSString *)message
        initiatedByFrame:(WKFrameInfo *)frame
        completionHandler:(void (^)(BOOL))completionHandler {
    NSAlert *a = [[NSAlert alloc] init];
    a.messageText = message ?: @"";
    [a addButtonWithTitle:@"OK"];
    [a addButtonWithTitle:@"Cancel"];
    completionHandler([a runModal] == NSAlertFirstButtonReturn);
}
@end

// buildMenu creates the App + Edit menus. The Edit menu is what makes
// Cmd-C/Cmd-V (copy/paste) and the standard clipboard work in WKWebView.
static void buildMenu(void) {
    NSMenu *bar = [[NSMenu alloc] init];
    [NSApp setMainMenu:bar];

    NSMenuItem *appItem = [[NSMenuItem alloc] init];
    [bar addItem:appItem];
    NSMenu *appMenu = [[NSMenu alloc] init];
    [appMenu addItemWithTitle:@"Quit Universal Till" action:@selector(terminate:) keyEquivalent:@"q"];
    [appItem setSubmenu:appMenu];

    NSMenuItem *editItem = [[NSMenuItem alloc] init];
    [bar addItem:editItem];
    NSMenu *edit = [[NSMenu alloc] initWithTitle:@"Edit"];
    [edit addItemWithTitle:@"Undo" action:@selector(undo:) keyEquivalent:@"z"];
    NSMenuItem *redo = [edit addItemWithTitle:@"Redo" action:@selector(redo:) keyEquivalent:@"z"];
    [redo setKeyEquivalentModifierMask:(NSEventModifierFlagCommand | NSEventModifierFlagShift)];
    [edit addItem:[NSMenuItem separatorItem]];
    [edit addItemWithTitle:@"Cut" action:@selector(cut:) keyEquivalent:@"x"];
    [edit addItemWithTitle:@"Copy" action:@selector(copy:) keyEquivalent:@"c"];
    [edit addItemWithTitle:@"Paste" action:@selector(paste:) keyEquivalent:@"v"];
    [edit addItemWithTitle:@"Select All" action:@selector(selectAll:) keyEquivalent:@"a"];
    [editItem setSubmenu:edit];
}

// openWindow creates the shared 1280x860 window with a WKWebView as content
// and returns the web view (nil-safe: always non-nil). Used by both RunWebView
// (the till) and RunWebViewHTML (the startup-failure page). Must be called
// inside an @autoreleasepool, before [NSApp run].
static WKWebView *gWebView = nil; // main thread only; the one window's view

static WKWebView *openWindow(const char *ctitle) {
    [NSApplication sharedApplication];
    [NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
    buildMenu();

    NSRect frame = NSMakeRect(0, 0, 1280, 860);
    NSWindow *window = [[NSWindow alloc]
        initWithContentRect:frame
        styleMask:(NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
                   NSWindowStyleMaskResizable | NSWindowStyleMaskMiniaturizable)
        backing:NSBackingStoreBuffered
        defer:NO];

    WKWebViewConfiguration *cfg = [[WKWebViewConfiguration alloc] init];
    WKWebView *webview = [[WKWebView alloc] initWithFrame:frame configuration:cfg];
    [webview setAutoresizingMask:(NSViewWidthSizable | NSViewHeightSizable)];

    UTDelegate *del = [[UTDelegate alloc] init]; // never released: lives for the app
    webview.UIDelegate = del;
    webview.navigationDelegate = del; // pins the view to the till; external links → browser
    window.delegate = del;

    [window setTitle:[NSString stringWithUTF8String:ctitle]];
    [window setContentView:webview];
    [window center];
    [window makeKeyAndOrderFront:nil];
    gWebView = webview;
    return webview;
}

// UTCloseApp ends the app after the till server was closed (ut-docs#8871).
void UTCloseApp(void) {
    dispatch_async(dispatch_get_main_queue(), ^{ [NSApp terminate:nil]; });
}

// UTShowHTML replaces the page after the till server crashed.
void UTShowHTML(const char *chtml) {
    NSString *html = [[NSString alloc] initWithUTF8String:chtml]; // lives for the app
    dispatch_async(dispatch_get_main_queue(), ^{
        [gWebView stopLoading];
        [gWebView loadHTMLString:html baseURL:nil];
    });
}

void RunWebView(const char *curl, const char *ctitle) {
    @autoreleasepool {
        WKWebView *webview = openWindow(ctitle);
        NSURL *url = [NSURL URLWithString:[NSString stringWithUTF8String:curl]];
        [webview loadRequest:[NSURLRequest requestWithURL:url]];

        [NSApp activateIgnoringOtherApps:YES];
        [NSApp run];
    }
}

// RunWebViewHTML shows a static, self-contained HTML document (the
// startup-failure page) in the same window and blocks until it closes. The
// delegate's windowWillClose also terminates the app; gChildPid is 0 by then
// (the child is already reaped), so no kill is sent.
void RunWebViewHTML(const char *chtml, const char *ctitle) {
    @autoreleasepool {
        WKWebView *webview = openWindow(ctitle);
        [webview loadHTMLString:[NSString stringWithUTF8String:chtml] baseURL:nil];

        [NSApp activateIgnoringOtherApps:YES];
        [NSApp run];
    }
}
*/
import "C"

import "unsafe"

// setChildPid records the spawned till server for the close handler to
// SIGTERM; markChildReaped clears it right after cmd.Wait() returned so a
// recycled PID is never signalled (ut-docs#5021). See gChildPid above for
// the remaining microsecond race.
func setChildPid(pid int) { C.UTSetChildPid(C.int(pid)) }

func markChildReaped() { C.UTClearChildPid() }

// platformPreferredLang is the user's first macOS preferred language
// ("tr-TR"), used for the startup-failure page because a GUI-launched app
// has no LANG.
func platformPreferredLang() string {
	c := C.UTPreferredLanguage()
	defer C.free(unsafe.Pointer(c))
	return C.GoString(c)
}

// showWindow opens the native WKWebView window and blocks until it closes.
// The POS server is stopped by the close handler through gChildPid (set by
// setChildPid at spawn time); childPid is unused here.
//
// ctl: the control channel runs on macOS too (it's plain Go, no cgo), but
// wiring it into the actual Cocoa window is ut-docs#609's own scope (this
// card, #882, covers the listener + Linux/Windows wiring only) — RunWebView
// below is a blocking C call with no Go-side handle to dispatch onto safely
// in the meantime. Ops are wired here as explicit no-ops (never nil) rather
// than left unset: unset would 503 a live Settings toggle with "window not
// ready" and regress today's actual behavior, which is silent
// persist-and-apply-at-next-launch (matches NoopWindowController — the same
// degradation this platform already had before this card).
func showWindow(url, title string, childPid int, ctl *controlServer, win *shellWindow) {
	// Both only queue a block for the main thread, which runs once the app
	// loop does; the process ends with the window, so there is no detach.
	win.attach(
		func() { C.UTCloseApp() },
		func(html string) {
			c := C.CString(html)
			defer C.free(unsafe.Pointer(c)) // UTShowHTML copies it first
			C.UTShowHTML(c)
		})
	if ctl != nil {
		defer ctl.Close()
		ctl.SetOps(&windowOps{
			ExitToOS:  func() error { return nil },
			ApplyMode: func(string) error { return nil },
		})
	}
	cURL := C.CString(url)
	cTitle := C.CString(title)
	defer C.free(unsafe.Pointer(cURL))
	defer C.free(unsafe.Pointer(cTitle))
	C.RunWebView(cURL, cTitle)
}

// showStartupFailure shows the static startup-failure page (ut-docs#5021) in
// the same native window and blocks until it closes. No till machinery: no
// prefs fetch, no polling. ctl, if any, gets no-op ops like showWindow and is
// closed here.
func showStartupFailure(title, html string, ctl *controlServer) {
	if ctl != nil {
		defer ctl.Close()
		ctl.SetOps(&windowOps{
			ExitToOS:  func() error { return nil },
			ApplyMode: func(string) error { return nil },
		})
	}
	cHTML := C.CString(html)
	cTitle := C.CString(title)
	defer C.free(unsafe.Pointer(cHTML))
	defer C.free(unsafe.Pointer(cTitle))
	C.RunWebViewHTML(cHTML, cTitle)
}
