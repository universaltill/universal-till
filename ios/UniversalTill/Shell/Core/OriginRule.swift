// "The till's origin" for the shell bridges: scheme, host and port of the
// web view's CURRENT page, not a URL captured at setup (an in-app restart can
// move the server to a new port and reload the same web view there). Same
// comparison as ScreenshotBridge. WKSecurityOrigin reports port 0 for a
// scheme's default port, so a port-less page URL compares as 0.
import Foundation

enum OriginRule {
    static func matches(scheme: String, host: String, port: Int, page: URL?) -> Bool {
        guard let page = page else { return false }
        return scheme == page.scheme && host == page.host && port == (page.port ?? 0)
    }

    static func isTill(_ url: URL, page: URL?) -> Bool {
        guard let scheme = url.scheme, let host = url.host else { return false }
        return matches(scheme: scheme, host: host, port: url.port ?? 0, page: page)
    }
}
