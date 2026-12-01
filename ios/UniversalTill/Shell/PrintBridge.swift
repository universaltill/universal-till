import UIKit
import WebKit

/// Opens the iOS print sheet for the page currently shown (ut-docs#7453).
/// `window.webkit.messageHandlers.utPrint.postMessage('print')` resolves
/// `true` when the sheet is presented, `false` otherwise. WKWebView ignores
/// `window.print()`, so receipts, invoices and voucher slips had no print
/// path on iOS.
///
/// The message carries no argument that is read: nothing from the page
/// reaches a URL, a file or the job name. Only the till's own main frame may
/// ask, and never on the self-order customer pages (PrintRule). The web view
/// is held weakly (see ScreenshotBridge).
final class PrintBridge: NSObject, WKScriptMessageHandlerWithReply {
    static let name = "utPrint"

    weak var webView: WKWebView?

    func userContentController(_ userContentController: WKUserContentController,
                               didReceive message: WKScriptMessage,
                               replyHandler: @escaping (Any?, String?) -> Void) {
        let origin = message.frameInfo.securityOrigin
        guard message.frameInfo.isMainFrame,
              let webView = webView,
              OriginRule.matches(scheme: origin.protocol, host: origin.host, port: origin.port, page: webView.url),
              PrintRule.canPrint(pagePath: webView.url?.path, sheetUp: SheetPresenter.isUp) else {
            replyHandler(false, nil)
            return
        }
        replyHandler(SheetPresenter.print(from: webView), nil)
    }
}
