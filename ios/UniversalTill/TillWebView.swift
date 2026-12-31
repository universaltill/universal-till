import SwiftUI
import WebKit

/// The till's UI: a WKWebView on the in-process server's loopback origin.
/// Navigation is confined to that origin; any other http(s)/mailto/tel link
/// is handed to the system (Safari, Mail…), like Android's
/// openInSystemBrowser (ut-docs#1647).
struct TillWebView: UIViewRepresentable {
    let baseURL: URL
    let reloadToken: Int
    @Binding var loadFailed: Bool
    @Binding var linkFailed: Bool
    @Binding var pageColor: UIColor

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    static let lockZoomScript = """
    (function () {
      var m = document.querySelector('meta[name=viewport]');
      if (!m) { m = document.createElement('meta'); m.name = 'viewport'; document.head.appendChild(m); }
      m.content = 'width=device-width, initial-scale=1, maximum-scale=1, user-scalable=no';
    })();
    """

    func makeUIView(context: Context) -> WKWebView {
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .default() // keep the login cookie across launches
        config.allowsInlineMediaPlayback = true // camera barcode viewfinder
        // The app is a till, not a web page: no pinch-zoom and no zoom-in
        // when a field takes focus (ut-docs#3350). WKWebView honours the
        // viewport's scale limits (ignoresViewportScaleLimits stays false);
        // Safari users keep pinch, since only the app sets this.
        config.userContentController.addUserScript(WKUserScript(
            source: Self.lockZoomScript, injectionTime: .atDocumentEnd, forMainFrameOnly: true))
        // Bug-report screenshots (ut-docs#3355): the page world, because the
        // panel's own script calls it.
        // Native share/print sheets (ut-docs#7446, #7453): nil unless this
        // build's UT_NATIVE_SHEETS switch is on; nil changes nothing below.
        let sheets = NativeSheets.makeIfEnabled()
        sheets?.install(on: config.userContentController)
        let screenshots = ScreenshotBridge()
        config.userContentController.addScriptMessageHandler(
            screenshots, contentWorld: .page, name: ScreenshotBridge.name)
        let webView = WKWebView(frame: .zero, configuration: config)
        screenshots.webView = webView
        sheets?.attach(webView)
        context.coordinator.sheets = sheets
        webView.navigationDelegate = context.coordinator
        webView.uiDelegate = context.coordinator
        webView.allowsBackForwardNavigationGestures = false
        #if DEBUG
        if #available(iOS 16.4, *) {
            webView.isInspectable = true
        }
        #endif
        // The strips outside the web view (status bar, home indicator) take
        // the page's own background; WebKit derives it from html/body and
        // reports each change (a theme switch, another page).
        context.coordinator.pageColorWatch = webView.observe(\.underPageBackgroundColor, options: [.new]) { [weak coordinator = context.coordinator] view, _ in
            DispatchQueue.main.async {
                guard let coordinator, let color = view.underPageBackgroundColor,
                      coordinator.parent.pageColor != color else { return }
                coordinator.parent.pageColor = color
            }
        }
        context.coordinator.loadedToken = reloadToken
        webView.load(URLRequest(url: Self.startURL(baseURL)))
        return webView
    }

    /// Store-screenshot capture (ut-docs#6404): `simctl launch ... -UTStartPath
    /// /categories` opens that page instead of the start page, because simctl
    /// cannot tap. Compiled only into Debug builds for the simulator: no
    /// Release, TestFlight or device build can take a start path.
    static func startURL(_ base: URL) -> URL {
        #if DEBUG && targetEnvironment(simulator)
        if let path = UserDefaults.standard.string(forKey: "UTStartPath"),
           path.hasPrefix("/"), !path.hasPrefix("//"),
           let url = URL(string: path, relativeTo: base)?.absoluteURL,
           url.scheme == base.scheme, url.host == base.host, url.port == base.port {
            return url
        }
        #endif
        return base
    }

    func updateUIView(_ webView: WKWebView, context: Context) {
        context.coordinator.parent = self
        // A (re)start of the server: load its start page again.
        if context.coordinator.loadedToken != reloadToken {
            context.coordinator.loadedToken = reloadToken
            webView.load(URLRequest(url: baseURL))
        }
    }

    final class Coordinator: NSObject, WKNavigationDelegate, WKUIDelegate {
        var parent: TillWebView
        var loadedToken = -1
        var sheets: NativeSheets?
        var pageColorWatch: NSKeyValueObservation?

        init(_ parent: TillWebView) { self.parent = parent }

        private func isTillOrigin(_ url: URL) -> Bool {
            url.scheme == parent.baseURL.scheme &&
                url.host == parent.baseURL.host &&
                url.port == parent.baseURL.port
        }

        private func openExternally(_ url: URL) {
            guard let scheme = url.scheme?.lowercased(),
                  ["http", "https", "mailto", "tel"].contains(scheme) else { return }
            UIApplication.shared.open(url) { [weak self] ok in
                if !ok { self?.parent.linkFailed = true }
            }
        }

        func webView(_ webView: WKWebView,
                     decidePolicyFor action: WKNavigationAction,
                     decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
            guard let url = action.request.url else { return decisionHandler(.cancel) }
            // ut-docs#7446: answering .download here is accepted by WebKit
            // (log: policyAction=Download) but no WKDownload is ever created on
            // iOS 27 (no DownloadProxy, so didBecome never fires). Start the
            // download ourselves instead; the session cookie is shared.
            if sheets?.policy(for: action) == .download {
                decisionHandler(.cancel)
                webView.startDownload(using: action.request) { [weak self] download in
                    self?.sheets?.adopt(download)
                }
                return
            }
            if isTillOrigin(url) || url.scheme == "about" {
                return decisionHandler(.allow)
            }
            // blob:/data: only inside a sub-frame, never replacing the till
            // page itself.
            let isMainFrame = action.targetFrame?.isMainFrame ?? true
            if (url.scheme == "blob" || url.scheme == "data") && !isMainFrame {
                return decisionHandler(.allow)
            }
            // Only a user's own tap leaves the app; a page can't bounce the
            // operator out on its own.
            if action.navigationType == .linkActivated, isMainFrame {
                openExternally(url)
            }
            decisionHandler(.cancel)
        }

        // Attachment responses become a native download and the share sheet
        // (ut-docs#7446); without NativeSheets every response gets WebKit's
        // default decision, as before (policy(for:) is only consulted when
        // the sheets exist).
        func webView(_ webView: WKWebView,
                     decidePolicyFor navigationResponse: WKNavigationResponse,
                     decisionHandler: @escaping (WKNavigationResponsePolicy) -> Void) {
            // Same WebKit gap as above for .download on a response: start it
            // ourselves (a link export is a GET; error 102 is already ignored).
            if sheets?.policy(for: navigationResponse) == .download,
               let url = navigationResponse.response.url {
                decisionHandler(.cancel)
                webView.startDownload(using: URLRequest(url: url)) { [weak self] download in
                    self?.sheets?.adopt(download)
                }
                return
            }
            // Exactly WebKit's own answer when no response delegate exists
            // (NavigationState: canShowMIMEType ? use : ignore), so with the
            // switch off a non-displayable response (a backup's
            // application/octet-stream) is still quietly ignored, never an
            // error bar.
            decisionHandler(navigationResponse.canShowMIMEType ? .allow : .cancel)
        }

        // target="_blank" links: same origin stays in this view, anything
        // else goes to the system. Script can't reach this without a user
        // tap only because javaScriptCanOpenWindowsAutomatically stays at
        // its default (false) — keep it that way.
        func webView(_ webView: WKWebView,
                     createWebViewWith configuration: WKWebViewConfiguration,
                     for action: WKNavigationAction,
                     windowFeatures: WKWindowFeatures) -> WKWebView? {
            if let url = action.request.url {
                if isTillOrigin(url) {
                    webView.load(action.request)
                } else {
                    openExternally(url)
                }
            }
            return nil
        }

        // Camera for barcode scanning: only the till's own page may ask.
        @available(iOS 15.0, *)
        func webView(_ webView: WKWebView,
                     requestMediaCapturePermissionFor origin: WKSecurityOrigin,
                     initiatedByFrame frame: WKFrameInfo,
                     type: WKMediaCaptureType,
                     decisionHandler: @escaping (WKPermissionDecision) -> Void) {
            let same = origin.protocol == parent.baseURL.scheme &&
                origin.host == parent.baseURL.host &&
                origin.port == (parent.baseURL.port ?? 0)
            // Camera only: nothing in the till records sound, and without a
            // microphone text in Info.plist iOS ends the app on that request.
            decisionHandler(same && type == .camera ? .grant : .deny)
        }

        // Simulator-only smoke probe (ut-docs#7448): compiled out of every
        // other build.
        func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
            #if DEBUG && targetEnvironment(simulator)
            SmokeProbe.pageFinished(webView)
            #endif
        }

        // Clearing the error bar here, not in updateUIView: writing view
        // state during a SwiftUI update is undefined behaviour.
        func webView(_ webView: WKWebView, didCommit navigation: WKNavigation!) {
            parent.loadFailed = false
        }

        func webView(_ webView: WKWebView,
                     didFailProvisionalNavigation navigation: WKNavigation!,
                     withError error: Error) {
            mainFrameFailed(error)
        }

        func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
            mainFrameFailed(error)
        }

        private func mainFrameFailed(_ error: Error) {
            let e = error as NSError
            // A cancelled load (a newer navigation replaced it, or we
            // refused it above) is not a failure the operator must see.
            if e.domain == NSURLErrorDomain && e.code == NSURLErrorCancelled { return }
            if e.domain == "WebKitErrorDomain" && e.code == 102 { return } // frame load interrupted by policy
            parent.loadFailed = true
        }

        // iOS kills a backgrounded WebView's content process under memory
        // pressure; bring the page back rather than leave a blank screen.
        func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
            webView.load(URLRequest(url: parent.baseURL))
        }
    }
}
