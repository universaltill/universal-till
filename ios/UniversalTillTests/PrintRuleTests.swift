import XCTest

/// Print is refused on the self-order customer pages (exact path or subtree,
/// as Android's MainActivity and the server's auth exemption) and while a
/// sheet is already up.
final class PrintRuleTests: XCTestCase {
    func testAStaffPageMayPrint() {
        XCTAssertTrue(PrintRule.canPrint(pagePath: "/receipt/1", sheetUp: false))
    }

    func testSelfOrderIsRefused() {
        XCTAssertFalse(PrintRule.canPrint(pagePath: "/self-order", sheetUp: false))
        XCTAssertFalse(PrintRule.canPrint(pagePath: "/self-order/x", sheetUp: false))
        XCTAssertFalse(PrintRule.canPrint(pagePath: "/self-order/", sheetUp: false))
    }

    func testASiblingPrefixIsNotSelfOrder() {
        XCTAssertTrue(PrintRule.canPrint(pagePath: "/self-orders", sheetUp: false))
    }

    func testNilPathIsRefused() {
        XCTAssertFalse(PrintRule.canPrint(pagePath: nil, sheetUp: false))
    }

    func testASheetAlreadyUpIsRefused() {
        XCTAssertFalse(PrintRule.canPrint(pagePath: "/receipt/1", sheetUp: true))
    }
}
