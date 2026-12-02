import UIKit
import WebKit

/// Presents the system share and print sheets over the till's web view
/// (ut-docs#7446, #7453). One sheet at a time, shared by both bridges: a
/// request while one is up is refused. Main thread only.
enum SheetPresenter {
    private(set) static var isUp = false

    /// The centre of the web view: on iPad the sheet is a popover anchored
    /// here with no arrow (the page chooses no rectangle, and a blob export
    /// is asynchronous, so the tapped button may have scrolled away).
    private static func centre(of webView: WKWebView) -> CGRect {
        CGRect(x: webView.bounds.midX, y: webView.bounds.midY, width: 0, height: 0)
    }

    private static func topController(of webView: WKWebView) -> UIViewController? {
        var top = webView.window?.rootViewController
        while let next = top?.presentedViewController { top = next }
        return top
    }

    /// Shows the share sheet for `file`. Returns false (and never calls
    /// `done`) when it could not be presented; otherwise `done` runs once
    /// when the sheet closes, whatever the operator chose.
    static func share(file: URL, from webView: WKWebView, done: @escaping () -> Void) -> Bool {
        guard !isUp, let host = topController(of: webView) else { return false }
        let sheet = UIActivityViewController(activityItems: [file], applicationActivities: nil)
        if let popover = sheet.popoverPresentationController {
            popover.sourceView = webView
            popover.sourceRect = centre(of: webView)
            popover.permittedArrowDirections = []
        }
        sheet.completionWithItemsHandler = { _, _, _, _ in
            isUp = false
            done()
        }
        isUp = true
        host.present(sheet, animated: true)
        return true
    }

    /// Shows the system print sheet for the page currently in the web view.
    /// The job name is a constant: nothing from the page reaches it.
    static func print(from webView: WKWebView) -> Bool {
        guard !isUp, UIPrintInteractionController.isPrintingAvailable else { return false }
        let controller = UIPrintInteractionController.shared
        let info = UIPrintInfo.printInfo()
        info.outputType = .general
        info.jobName = "Universal Till"
        controller.printInfo = info
        controller.printFormatter = webView.viewPrintFormatter()
        let finished: UIPrintInteractionController.CompletionHandler = { _, _, _ in isUp = false }
        isUp = true
        let shown: Bool
        if UIDevice.current.userInterfaceIdiom == .pad {
            shown = controller.present(from: centre(of: webView), in: webView, animated: true,
                                       completionHandler: finished)
        } else {
            shown = controller.present(animated: true, completionHandler: finished)
        }
        if !shown { isUp = false }
        return shown
    }
}
