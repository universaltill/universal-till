// When the print bridge may open the system print sheet (ut-docs#7453):
// never while a sheet is already up, never without a page path, and never on
// the self-order customer pages (exact path or subtree, the same shape as
// Android's MainActivity and the server's auth exemption). iOS has no pin
// state to read, so the axis is the page.
import Foundation

enum PrintRule {
    static func canPrint(pagePath: String?, sheetUp: Bool) -> Bool {
        guard !sheetUp, let path = pagePath else { return false }
        return !(path == "/self-order" || path.hasPrefix("/self-order/"))
    }
}
