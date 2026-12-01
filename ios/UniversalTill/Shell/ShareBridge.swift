import UIKit
import WebKit

/// Hands a file the till page already holds to the iOS share sheet
/// (ut-docs#7446). The page calls
/// `window.webkit.messageHandlers.utShare.postMessage({name, data: <base64>})`
/// and the promise resolves `true` once the sheet is presented, `false` on any
/// refusal or failure. Blob exports need this: WKWebView cannot download a
/// `blob:` URL, and the page revokes it in the same tick as the click.
///
/// Only the till's own main frame may ask. The operator picks the
/// destination in the sheet; nothing leaves the app without that tap. The
/// file goes to the app's tmp directory (never backed up) and is removed when
/// the sheet closes. The web view is held weakly: the user content controller
/// retains this handler, and the web view retains the controller.
final class ShareBridge: NSObject, WKScriptMessageHandlerWithReply {
    static let name = "utShare"

    weak var webView: WKWebView?
    private let store: ShareTempStore
    /// True from accepting a request until its sheet is up or it failed, so a
    /// second request during the encode/write is refused.
    private var busy = false

    init(store: ShareTempStore) { self.store = store }

    func userContentController(_ userContentController: WKUserContentController,
                               didReceive message: WKScriptMessage,
                               replyHandler: @escaping (Any?, String?) -> Void) {
        let origin = message.frameInfo.securityOrigin
        guard message.frameInfo.isMainFrame,
              let webView = webView,
              OriginRule.matches(scheme: origin.protocol, host: origin.host, port: origin.port, page: webView.url),
              !busy, !SheetPresenter.isUp else {
            replyHandler(false, nil)
            return
        }
        busy = true
        let body = message.body
        let store = self.store
        // Decode and write a large export off the main thread.
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            var file: URL?
            if let payload = SharePayload.decode(body) {
                file = try? store.write(payload)
            }
            DispatchQueue.main.async {
                self?.busy = false
                guard let file = file else { return replyHandler(false, nil) }
                guard let webView = self?.webView,
                      SheetPresenter.share(file: file, from: webView, done: { store.remove(file) }) else {
                    store.remove(file)
                    return replyHandler(false, nil)
                }
                replyHandler(true, nil)
            }
        }
    }
}
