// Simulator-only test probe (ut-docs#7448). The whole file is one
// `#if DEBUG && targetEnvironment(simulator)` block, the same guard as
// -UTStartPath (TillWebView.startURL): no Release, TestFlight or device build
// contains it. scripts/ci/ios-start-path-guard_test.sh pins that.
#if DEBUG && targetEnvironment(simulator)
import Foundation
import WebKit

/// `simctl launch ... -UTSmokeProbe 1` makes the app write
/// `Library/Caches/ut-smoke-probe.json` about the page it shows, so
/// scripts/ci/ios-sim-smoke.sh can assert on the layout (sell screen, no
/// horizontal overflow, 375 pt on the iPhone SE). `-UTProbeClick <css selector>`
/// additionally clicks that element once, which is how the share and print
/// sheets are driven (simctl cannot tap).
enum SmokeProbe {
    static let reportName = "ut-smoke-probe.json"

    /// Fixed script. The selector arrives as a JSON-encoded argument of
    /// callAsyncJavaScript, never concatenated into the text, so no launch
    /// argument can inject script.
    private static let script = """
    var clicked = false;
    if (typeof selector === 'string' && selector.length > 0) {
      var el = document.querySelector(selector);
      if (el) { clicked = true; setTimeout(function () { el.click(); }, 0); }
    }
    return {
      path: location.pathname,
      sale_screen: !!(document.body && document.body.classList.contains('sale-screen')),
      inner_width: window.innerWidth,
      scroll_width: document.documentElement.scrollWidth,
      clicked: clicked
    };
    """

    private static var done = false

    /// Called from `webView(_:didFinish:)`; acts once, 1.5 s after the first
    /// finished load so the page's own scripts have run.
    static func pageFinished(_ webView: WKWebView) {
        guard !done, UserDefaults.standard.bool(forKey: "UTSmokeProbe") else { return }
        done = true
        let selector = UserDefaults.standard.string(forKey: "UTProbeClick") ?? ""
        DispatchQueue.main.asyncAfter(deadline: .now() + 1.5) {
            webView.callAsyncJavaScript(
                script, arguments: ["selector": selector], in: nil, in: .page
            ) { result in
                guard case .success(let value) = result,
                      let report = value as? [String: Any],
                      JSONSerialization.isValidJSONObject(report),
                      let data = try? JSONSerialization.data(withJSONObject: report) else { return }
                let caches = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask)[0]
                try? data.write(to: caches.appendingPathComponent(reportName), options: .atomic)
            }
        }
    }
}
#endif
