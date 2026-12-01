import XCTest

/// "The till's origin" for the shell bridges: scheme, host and port of the
/// web view's current page (same comparison as ScreenshotBridge).
final class OriginRuleTests: XCTestCase {
    let page = URL(string: "http://127.0.0.1:8080/settings")

    func testSameSchemeHostAndPortMatch() {
        XCTAssertTrue(OriginRule.matches(scheme: "http", host: "127.0.0.1", port: 8080, page: page))
    }

    func testOtherHostDoesNotMatch() {
        XCTAssertFalse(OriginRule.matches(scheme: "http", host: "evil.example", port: 8080, page: page))
    }

    func testOtherPortDoesNotMatch() {
        XCTAssertFalse(OriginRule.matches(scheme: "http", host: "127.0.0.1", port: 8081, page: page))
    }

    func testSchemeMismatchDoesNotMatch() {
        XCTAssertFalse(OriginRule.matches(scheme: "https", host: "127.0.0.1", port: 8080, page: page))
    }

    func testNilPageNeverMatches() {
        XCTAssertFalse(OriginRule.matches(scheme: "http", host: "127.0.0.1", port: 8080, page: nil))
    }

    func testPortlessPageMatchesPortZero() {
        // WKSecurityOrigin reports port 0 for the scheme's default port.
        let bare = URL(string: "http://till.local/x")
        XCTAssertTrue(OriginRule.matches(scheme: "http", host: "till.local", port: 0, page: bare))
    }

    func testIsTillComparesAUrlAgainstThePage() {
        XCTAssertTrue(OriginRule.isTill(URL(string: "http://127.0.0.1:8080/audit/export.csv")!, page: page))
        XCTAssertFalse(OriginRule.isTill(URL(string: "http://127.0.0.1:9090/audit/export.csv")!, page: page))
        XCTAssertFalse(OriginRule.isTill(URL(string: "https://example.com/a.csv")!, page: page))
        XCTAssertFalse(OriginRule.isTill(URL(string: "http://127.0.0.1:8080/a.csv")!, page: nil))
    }
}
