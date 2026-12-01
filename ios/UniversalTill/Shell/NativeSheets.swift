import UIKit
import WebKit

/// The one type TillWebView talks to for the native share and print sheets
/// (ut-docs#7446, #7453). `makeIfEnabled` returns nil unless the build's
/// UT_NATIVE_SHEETS switch is on, and TillWebView does nothing for a nil, so
/// with the switch off no handler exists and every navigation decision is
/// WebKit's own, exactly as before.
final class NativeSheets: NSObject {
    private let store = ShareTempStore()
    private let share: ShareBridge
    private let print = PrintBridge()
    private let downloads: DownloadCoordinator
    private weak var webView: WKWebView?

    static func makeIfEnabled(info: [String: Any]? = Bundle.main.infoDictionary) -> NativeSheets? {
        NativeSheetsFeature.isEnabled(info: info) ? NativeSheets() : nil
    }

    private override init() {
        share = ShareBridge(store: store)
        downloads = DownloadCoordinator(store: store)
        super.init()
    }

    /// Registers utShare and utPrint in the page content world (the page's own
    /// scripts call them). Before the web view is created.
    func install(on controller: WKUserContentController) {
        controller.addScriptMessageHandler(share, contentWorld: .page, name: ShareBridge.name)
        controller.addScriptMessageHandler(print, contentWorld: .page, name: PrintBridge.name)
    }

    /// Gives the bridges the web view (weakly) and clears what an earlier run
    /// left in tmp.
    func attach(_ webView: WKWebView) {
        self.webView = webView
        share.webView = webView
        print.webView = webView
        downloads.webView = webView
        store.purgeAll()
    }

    /// A tap on a same-origin `a[download]` link in the main frame.
    func policy(for action: WKNavigationAction) -> WKNavigationActionPolicy? {
        guard action.shouldPerformDownload,
              let url = action.request.url,
              OriginRule.isTill(url, page: webView?.url),
              action.sourceFrame.isMainFrame,
              action.targetFrame?.isMainFrame ?? true else { return nil }
        return .download
    }

    /// A same-origin main-frame response with `Content-Disposition: attachment`.
    func policy(for response: WKNavigationResponse) -> WKNavigationResponsePolicy {
        guard response.isForMainFrame,
              let http = response.response as? HTTPURLResponse,
              let url = http.url,
              OriginRule.isTill(url, page: webView?.url),
              DownloadRule.isAttachment(contentDisposition: http.value(forHTTPHeaderField: "Content-Disposition"))
        else { return .allow }
        return .download
    }

    func adopt(_ download: WKDownload) {
        download.delegate = downloads
    }
}
