import UIKit
import WebKit

/// Link exports (Audit, Invoices, Vouchers: an `a[download]` or a plain
/// attachment response) become a WKDownload into the app's tmp directory and
/// then the share sheet (ut-docs#7446). Without it the web view navigates to
/// the raw CSV and the operator is stranded on it.
final class DownloadCoordinator: NSObject, WKDownloadDelegate {
    weak var webView: WKWebView?
    private let store: ShareTempStore
    private var destinations: [ObjectIdentifier: URL] = [:]

    init(store: ShareTempStore) { self.store = store }

    func download(_ download: WKDownload,
                  decideDestinationUsing response: URLResponse,
                  suggestedFilename: String,
                  completionHandler: @escaping (URL?) -> Void) {
        guard let url = try? store.newDestination(named: DownloadRule.safeFilename(suggestedFilename)) else {
            completionHandler(nil)
            return
        }
        destinations[ObjectIdentifier(download)] = url
        completionHandler(url)
    }

    func downloadDidFinish(_ download: WKDownload) {
        guard let file = destinations.removeValue(forKey: ObjectIdentifier(download)) else { return }
        guard let webView = webView,
              SheetPresenter.share(file: file, from: webView, done: { [store] in store.remove(file) }) else {
            store.remove(file)
            reportFailure()
            return
        }
    }

    func download(_ download: WKDownload, didFailWithError error: Error, resumeData: Data?) {
        if let file = destinations.removeValue(forKey: ObjectIdentifier(download)) { store.remove(file) }
        reportFailure()
    }

    /// A failed link export must not be silent: one fixed, argument-free script
    /// in the main frame; the page shows its own (translated) notice.
    private func reportFailure() {
        webView?.evaluateJavaScript("window.UT && UT.shareFailed && UT.shareFailed()", completionHandler: nil)
    }
}
